package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPlaces(t *testing.T) {
	node := func(name, extra string) nodeInfo {
		var n nodeInfo
		base := `{"Name":"` + name + `","Online":true,"power":{"ac":true,"battery":-1},
			"launchers":[{"kind":"orchestrator","model":"m","orchestrator":true},{"kind":"pi","model":"m"}],
			"models":[{"name":"s","up":true,"models":[{"id":"m"}]}],"room":[{"model":"m","slots":3,"used":0,"free":3}]}`
		for _, j := range []string{base, extra} {
			if err := json.Unmarshal([]byte(j), &n); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	here := ""
	for _, p := range allPlaces([]nodeInfo{
		node("Free", `{}`),
		node("Working", `{"load":{"accepting":true,"gpus":[{"util":98}],"servers":[{"name":"s","busy":1}]}}`),
		node("Gaming", `{"load":{"accepting":true,"gpus":[{"util":98}],"servers":[{"name":"s","busy":0}]}}`),
		node("Battery", `{"power":{"ac":false,"battery":80}}`),
		node("Paused", `{"load":{"accepting":false}}`),
		node("Off", `{"Online":false}`),
	}) {
		here += p.Host + "/" + p.Kind + "/" + p.Server + " "
	}
	if here != "Free/pi/s Working/pi/s " {
		t.Errorf("places: %s", here)
	}
}

func order(ps []place, k knowledge, list []string, n int) string {
	var s []string
	for _, p := range nextPlaces(ps, k, list, n) {
		s = append(s, p.Host)
	}
	return strings.Join(s, " ")
}

// Main = the primary computer (8 places, its orchestrator uses one), Fast = a faster computer with the same model and
// 3 places, Small = a weaker model.
func TestNextPlaces(t *testing.T) {
	ps := []place{
		{Host: "Main", Server: "s", Model: "big-35b-a3b", Used: 1, Slots: 8, Home: true},
		{Host: "Small", Server: "s", Model: "small-20b", Slots: 1},
		{Host: "Fast", Server: "s", Model: "big-35b-a3b", Slots: 3},
	}
	k := knowledge{Limits: map[string]limit{}, Speeds: map[string]speed{
		"Main|s|big-35b-a3b": {Curve: map[int]float64{1: 150, 2: 140, 4: 110, 8: 70}},
		"Fast|s|big-35b-a3b": {Curve: map[int]float64{1: 290, 2: 150, 3: 100}},
		"Small|s|small-20b":  {Curve: map[int]float64{1: 500}},
		"New|s|huge-120b":    {Curve: map[int]float64{1: 60, 4: 40}},
		"Twin|s|big-35b-a3b": {Curve: map[int]float64{1: 400, 4: 350}},
	}}
	// the fastest place each time; the weak model after the strong ones however fast it is; Main's last place at the very end
	if got := order(ps, k, nil, 20); got != "Fast Fast Main Main Main Fast Main Main Main Small Main" {
		t.Errorf("order: %s", got)
	}
	// a new computer with the same model takes its share at once, a stronger model goes first
	if got := order(append(ps, place{Host: "Twin", Server: "s", Model: "big-35b-a3b", Slots: 4}), k, nil, 6); got != "Twin Twin Twin Twin Fast Fast" {
		t.Errorf("with a twin: %s", got)
	}
	if got := order(append(ps, place{Host: "New", Server: "s", Model: "huge-120b", Slots: 2}), k, nil, 3); got != "New New Fast" {
		t.Errorf("with a stronger one: %s", got)
	}
	// the user's own order wins
	if got := order(ps, k, []string{"small-20b"}, 2); got != "Small Fast" {
		t.Errorf("own order: %s", got)
	}
	// not measured yet: still used, after the measured ones of the same strength
	if got := order(append(ps, place{Host: "Unknown", Server: "s", Model: "big-35b-a3b", Slots: 1}), k, nil, 11); got != "Fast Fast Main Main Main Fast Main Main Main Unknown Small" {
		t.Errorf("unmeasured: %s", got)
	}
	// one broke down on Fast with two at work: one at a time there, until the limit ends
	k.Limits["Fast|s|big-35b-a3b"] = limit{Max: 1, Until: time.Now().Add(time.Hour).UnixMilli()}
	if got := order(ps, k, nil, 4); got != "Fast Main Main Main" {
		t.Errorf("after a breakdown: %s", got)
	}
	k.Limits["Fast|s|big-35b-a3b"] = limit{Max: 1, Until: 1}
	if got := order(ps, k, nil, 2); got != "Fast Fast" {
		t.Errorf("limit over: %s", got)
	}
}

func TestStrengthAndFolder(t *testing.T) {
	for m, want := range map[string]float64{"qwen4-35b-a3b": 35, "gpt-oss-20b": 20, "x-1.5B-instruct": 1.5, "no-size": 0, "mix-8x7b": 0} {
		if got := strength(m, nil, knowledge{}); got != want {
			t.Errorf("strength(%s) = %v, want %v", m, got, want)
		}
	}
	s := speed{Curve: map[int]float64{1: 100, 3: 60}}
	if s.each(2) != 80 || s.each(6) != 30 || (speed{}).each(1) != 0 {
		t.Errorf("each: %v %v", s.each(2), s.each(6))
	}
	for in, want := range map[string]string{`C:\\Users\\x|C:\\AI\\work`: `C:\\AI\\work|C:\\AI\\work`, `C:\\Users\\x`: `|C:\\Users\\x\\goblin-work`, `/home/x`: `|/home/x/goblin-work`} {
		c, f := workFolder(strings.Split(strings.ReplaceAll(in, `\\`, `\`), "|"))
		if got := c + "|" + f; got != strings.ReplaceAll(want, `\\`, `\`) {
			t.Errorf("workFolder(%s) = %s", in, got)
		}
	}
	if slug("Worker: Fix the Total() bug!") != "fix-the-total-bug" {
		t.Error(slug("Worker: Fix the Total() bug!"))
	}
}

func TestQualityAndChange(t *testing.T) {
	ps := []place{
		{Host: "A", Server: "s", Model: "old-70b", Slots: 1},
		{Host: "B", Server: "s", Model: "new-9b", Slots: 1},
		{Host: "C", Server: "s", Model: "untested-400b", Slots: 1},
	}
	k := knowledge{Quality: map[string]quality{
		"A|s|old-70b": {Version: quizVersion, Right: 12, Asked: 24},
		"B|s|new-9b":  {Version: quizVersion, Right: 22, Asked: 24},
	}}
	if got := order(ps, k, nil, 3); got != "B A C" {
		t.Errorf("a small model that does better goes first, an untested one last: %s", got)
	}
	// the real case of 2026-12-13: a slow 20b that had two lucky answers more must not go before the 35b
	real := []place{{Host: "Slow", Server: "s", Model: "x-20b", Slots: 1}, {Host: "Fast", Server: "s", Model: "y-35b", Slots: 2}}
	lucky := knowledge{Quality: map[string]quality{
		"Slow|s|x-20b": {Version: quizVersion, Right: 10, Asked: 12},
		"Fast|s|y-35b": {Version: quizVersion, Right: 18, Asked: 24},
	}}
	if got := order(real, lucky, nil, 3); got != "Fast Fast Slow" {
		t.Errorf("scores that are close must not decide: %s", got)
	}
	a := map[string]string{"kind": "llama.cpp", "ctx": "1000", "slots": "2"}
	if changed(a, map[string]string{"kind": "llama.cpp", "ctx": "", "slots": "2"}) || !changed(a, map[string]string{"kind": "openai", "ctx": "1000"}) || changed(nil, a) {
		t.Error("changed")
	}
	now := time.Now().UnixMilli()
	k = knowledge{Speeds: map[string]speed{"A|s|old-70b": {At: now, Sig: a}}, Quality: k.Quality}
	ps[0].Sig = map[string]string{"kind": "other"}
	if got := stale(ps[:1], k); len(got) != 1 {
		t.Error("another program behind the same name is not measured again")
	}
	ps[0].Sig = a
	if got := stale(ps[:1], k); len(got) != 0 {
		t.Error("measured again although nothing changed")
	}
}

func TestQuiz(t *testing.T) {
	a, b := quiz(), quiz()
	if len(a) != 12 {
		t.Fatalf("%d questions", len(a))
	}
	for i := range a {
		if a[i].text != b[i].text {
			t.Error("not the same questions for every model")
		}
		if a[i].ok("") || a[i].ok("0") {
			t.Errorf("question %d takes an empty answer", i+1)
		}
	}
	if got := finalAnswer("ANSWER: 1\nwait\n**ANSWER:** 4, 5 6.**"); !exactly("4 5 6")(got) {
		t.Errorf("finalAnswer: %q", got)
	}
	if !exactly("30 85 -5 3")("Ana 30, Ben 85, Cho \u22125, 3 refused") || exactly("3 4")("3 4 5") {
		t.Error("numbers")
	}
}

func TestNoExcuses(t *testing.T) {
	if tooBig([]string{"Review six files", "Check it"}, []int{3, 1}) == "" || tooBig([]string{"a", "b"}, []int{2, 0}) != "" {
		t.Error("tooBig")
	}
	d := t.TempDir()
	if travels(d) != "" || travels(d+"/none") != "" {
		t.Error("nothing to send")
	}
	os.WriteFile(d+"/a.py", []byte("x"), 0o600)
	if !strings.HasPrefix(travels(d), "--send "+d) {
		t.Error("files can go along")
	}
	os.Mkdir(d+"/.git", 0o700)
	if travels(d) != "--repo "+d {
		t.Error("a project goes as a project")
	}
}
