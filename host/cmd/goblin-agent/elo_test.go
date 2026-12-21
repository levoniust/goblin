package main

import (
	"strings"
	"testing"
)

func eloFixture() ranking {
	tasks := func(tps float64, mins ...float64) (float64, []eloTask) { // minutes 0 = not passed
		var ts []eloTask
		for i, n := range []string{"t1", "t2", "t3", "t4", "t5"} {
			p := 1
			if mins[i] == 0 {
				p = 0
			}
			ts = append(ts, eloTask{Task: n, Passed: p, Tries: 1, Minutes: max(mins[i], 45*float64(1-p))})
		}
		return tps, ts
	}
	e := func(id, kind, pc, model, prog string, rating, tps float64, ts []eloTask) eloEntry {
		return eloEntry{ID: id, Kind: kind, PC: pc, ModelID: model, ProgramID: prog, Rating: rating, TPS: tps, Tasks: ts}
	}
	t1, a := tasks(100, 1, 2, 3, 3, 0)
	t2, b := tasks(200, 1, 2, 3, 3, 0)
	t3, c := tasks(5, 10, 0, 0, 0, 0)
	return ranking{
		Tasks: []eloTask{{Task: "t1", Rating: 400}, {Task: "t2", Rating: 600}, {Task: "t3", Rating: 900}, {Task: "t4", Rating: 800}, {Task: "t5", Rating: 1400}},
		Models: []eloEntry{
			e("cloud", "comparison", "Cloud", "smart", "opencode", 2000, t1, a),
			e("smart-old", "old", "Main", "smart", "opencode", 300, t1, a),
			e("smart", "", "Main", "smart", "opencode", 1400, t1, a),
			e("quick", "", "Fast", "quick", "pi", 1000, t2, b),
			e("weak", "", "Small", "weak", "pi", 500, t3, c),
		},
	}
}

func TestEloPlacement(t *testing.T) {
	ps := []place{
		{Host: "Main", Kind: "opencode", Server: "s", Model: "smart", Used: 1, Slots: 4, Home: true},
		{Host: "Fast", Kind: "pi", Server: "s", Model: "quick", Slots: 2},
		{Host: "Small", Kind: "pi", Server: "s", Model: "weak", Slots: 1},
	}
	k := knowledge{Limits: map[string]limit{}, Speeds: map[string]speed{
		"Main|s|smart": {Curve: map[int]float64{1: 100, 4: 80}},
		"Fast|s|quick": {Curve: map[int]float64{1: 250, 2: 230}},
		"Small|s|weak": {Curve: map[int]float64{1: 5000}}, // quick beyond reason: its low chance must still count
	}, Quality: map[string]quality{
		"Main|s|smart": {Version: quizVersion, Right: 24, Asked: 24},
		"Small|s|weak": {Version: quizVersion, Right: 10, Asked: 24},
		"New|s|fresh":  {Version: quizVersion, Right: 23, Asked: 24},
	}}
	at := func(level string, ps []place, n int) string {
		k.elo = viewOf(eloFixture(), true, level)
		k.elo.quiz = quizShares(k)
		return order(ps, k, nil, n)
	}
	// a hard puzzle goes to the smarter one although it is slower, medium tasks are
	// shared from the faster one on, the weak one comes after them (the primary computer's last place stays free as before)
	if got := at("very-hard", ps, 6); got != "Main Main Fast Fast Small Main" {
		t.Errorf("very hard: %s", got)
	}
	if got := at("medium", ps, 6); got != "Fast Main Fast Main Small Main" {
		t.Errorf("medium: %s", got)
	}
	// a new computer takes part at once: its quiz says how good it is, long before the Elo test is through
	more := append(ps[:3:3], place{Host: "New", Kind: "pi", Server: "s", Model: "fresh", Slots: 1})
	if r, tested := k.elo.rating(more[3]); r != 1400 || tested {
		t.Errorf("fresh: %v %v", r, tested)
	}
	k.Speeds["New|s|fresh"] = speed{Curve: map[int]float64{1: 300}}
	if got := at("hard", more, 1); got != "New" {
		t.Errorf("new computer: %s", got)
	}
	// the user's own order still wins, and without a ranking the old rule holds
	if got := order(ps, k, []string{"weak"}, 1); got != "Small" {
		t.Errorf("own order: %s", got)
	}
	k.elo = viewOf(ranking{}, false, "hard")
	if k.elo.ok || order(ps, k, nil, 1) == "" {
		t.Error("without a ranking")
	}
}

func TestEloDetails(t *testing.T) {
	v := viewOf(eloFixture(), true, "")
	if v.level != "medium" || v.target != 800 {
		t.Errorf("medium: %s %v", v.level, v.target)
	}
	if v := viewOf(eloFixture(), true, "easy"); v.target != 400 {
		t.Errorf("easy: %v", v.target)
	}
	// old settings and cloud comparisons say nothing about a place; the same model elsewhere does
	if r, ok := v.rating(place{Host: "Elsewhere", Kind: "pi", Model: "SMART"}); r != 1400 || !ok {
		t.Errorf("elsewhere: %v %v", r, ok)
	}
	if c := v.chance(place{Model: "smart"}); c < 0.96 || c > 0.98 {
		t.Errorf("chance: %v", c)
	}
	// one that only passed the easiest task is not taken for quick on the others: same task, same measure
	if w := v.work(place{Host: "Small", Kind: "pi", Model: "weak"}); w < 8000 {
		t.Errorf("work: %v", w)
	}
	for in, want := range map[string]string{"Very hard": "very-hard", "veryhard": "very-hard", "EASY": "easy", "": "", "big": ""} {
		if levelOf(in) != want {
			t.Errorf("levelOf(%q) = %q", in, levelOf(in))
		}
	}
	if s := v.explain(place{Host: "Fast", Kind: "pi", Model: "quick", Used: 1}, nil, 200); !strings.Contains(s, "Elo 1000, 76% chance") {
		t.Error(s)
	}
	for k, want := range map[string]bool{"orchestrator": true, "overlord": true, "opencode": false, "": false} {
		t.Setenv("GOBLIN_KIND", k)
		if isOverlord() != want || gated() != want {
			t.Errorf("GOBLIN_KIND=%s", k)
		}
	}
}
