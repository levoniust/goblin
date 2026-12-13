package main

import (
	"strings"
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
)

func names(cs []candidate) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Host+":"+c.Model)
	}
	return strings.Join(out, " ")
}

// 2026-12-12: the list of reviewers named models that were gone, so the orchestrator used a manual one.
func TestReviewersFromLiveNetwork(t *testing.T) {
	all := []candidate{
		cand("Desktop", "a", "big", func(c *candidate) { c.Preferred, c.Slots = true, 8 }),
		cand("Desktop", "a", "roleplay", func(c *candidate) { c.Manual = true }),
		cand("Gamer", "b", "big", nil),
		cand("Laptop", "c", "small", nil),
		cand("Old", "d", "gone", func(c *candidate) { c.Up = false }),
	}
	prefer := []string{"flint", "omni"} // both gone
	if got := names(reviewers(all, "big", prefer)); got != "Laptop:small Desktop:big Gamer:big" {
		t.Fatalf("other model first, then its own: %s", got)
	}
	if got := names(reviewers(all, "small", prefer)); got != "Desktop:big Gamer:big Laptop:small" {
		t.Fatalf("house model first: %s", got)
	}
	if got := names(reviewers(all, "", []string{"small"})); !strings.HasPrefix(got, "Laptop:small") {
		t.Fatalf("preference: %s", got)
	}
	if !sameModel("Desktop/big", "big") || sameModel("big", "") {
		t.Fatal("sameModel")
	}
}

func TestManualOnlyWhenPinned(t *testing.T) {
	all := []candidate{cand("Desktop", "a", "rp", func(c *candidate) { c.Manual, c.Inputs = true, []string{"text"} })}
	for _, m := range []string{"rp", "auto"} {
		if cs, _ := route(all, m, "", true); len(cs) != 0 {
			t.Fatalf("%s picked a manual model", m)
		}
	}
	if cs, _ := route(all, "rp", "Desktop", false); len(cs) != 1 {
		t.Fatal("pinned manual model refused")
	}
	if cs, _, why := routeGateway(all, "gone", "", nil); len(cs) != 0 || why != "" {
		t.Fatal("gateway fell back to a manual model")
	}
}

func TestGatewayMovesOnWhenModelGone(t *testing.T) {
	text := []string{"text"}
	all := []candidate{
		cand("Desktop", "a", "new", func(c *candidate) { c.Inputs = text }),
		cand("Gamer", "b", "old", func(c *candidate) { c.Inputs, c.Up = text, false }),
	}
	for _, x := range [][2]string{{"deleted", ""}, {"old", "Gamer"}, {"deleted", "Gamer"}} {
		if cs, _, why := routeGateway(all, x[0], x[1], nil); len(cs) == 0 || cs[0].Model != "new" || why == "" {
			t.Fatalf("%v: %s %q", x, names(cs), why)
		}
	}
	all[1].Startable = true // a request starts it: no swap
	if cs, _, why := routeGateway(all, "old", "Gamer", nil); len(cs) != 1 || cs[0].Model != "old" || why != "" {
		t.Fatalf("startable: %s %q", names(cs), why)
	}
	if cs, _, why := routeGateway(all, "new", "Desktop", []string{"image"}); len(cs) != 0 || why != "" {
		t.Fatalf("pinned, can't take images: %s %q", names(cs), why)
	}
	if err := noRoute("deleted", nil, all...).Error(); !strings.Contains(err, "available now: new, old") {
		t.Fatal(err)
	}
}

func TestFitting(t *testing.T) {
	all := []candidate{cand("A", "a", "m", func(c *candidate) { c.Ctx = 1000 }), cand("B", "b", "m", func(c *candidate) { c.Ctx = 100000 })}
	if got := names(fitting(all, 40000)); got != "B:m" {
		t.Fatal(got)
	}
	if len(fitting(all, 4000000)) != 2 || len(fitting(all, 400)) != 2 {
		t.Fatal("none or all fit: keep all")
	}
}

func TestRoomsFollowTheServer(t *testing.T) {
	ls := []core.Launcher{{Kind: "code", Model: "big"}, {Kind: "orch", Model: "big"}, {Kind: "pi", Command: "pi --model local/small"}, {Kind: "claude", Command: "claude"}}
	ms := []modelServer{
		{Name: "nas", Up: true, AliasOf: "8080", Models: []serverModel{{ID: "big", Slots: 8}}},
		{Name: "8080", Up: true, Models: []serverModel{{ID: "big", Slots: 8}}},
		{Name: "8081", Up: true, Models: []serverModel{{ID: "small"}, {ID: "unused"}}},
	}
	cs := []chat{{Kind: "orch", Status: "working"}, {Kind: "code", Status: "done", By: "x/%1"}, {Kind: "code", Status: "idle"}, {Kind: "claude", Status: "working"}}
	rs := rooms(ms, nil, ls, cs)
	if len(rs) != 2 || rs[0] != (room{"big", 8, 2, 6}) || rs[1] != (room{"small", 0, 0, 1}) {
		t.Fatalf("%+v", rs)
	}
	ms[1].Models[0].Slots = 2 // the same box restarted with fewer slots
	if rs := rooms(ms, nil, ls, cs); rs[0].Free != 0 {
		t.Fatalf("%+v", rs)
	}
}

func TestMissingModel(t *testing.T) {
	ms := []modelServer{{Name: "8080", Up: true, Models: []serverModel{{ID: "new"}}}, {Name: "8081", Models: []serverModel{{ID: "idle"}}}}
	if why := missing(core.Launcher{Command: "pi --model local/old"}, ms); !strings.Contains(why, "old is not on this computer") || !strings.Contains(why, "there is: new") {
		t.Fatal(why)
	}
	if why := missing(core.Launcher{Model: "idle"}, ms); !strings.Contains(why, "stopped") {
		t.Fatal(why)
	}
	if why := missing(core.Launcher{Model: "rp"}, append(ms, modelServer{Name: "rp", Up: true, Manual: true, Models: []serverModel{{ID: "rp"}}})); !strings.Contains(why, "manual") {
		t.Fatal(why)
	}
	if why := missing(core.Launcher{Model: "laptop"}, []modelServer{{Name: "r", Startable: true}}); why != "" {
		t.Fatal("a server that has not been started yet is not a missing model: " + why)
	}
	ms[1].Startable = true
	for _, l := range []core.Launcher{{Model: "idle"}, {Model: "NEW"}, {Kind: "shell"}, {Command: "claude"}} {
		if why := missing(l, ms); why != "" {
			t.Fatal(why)
		}
	}
}
