package server

import (
	"strings"
	"testing"
	"time"
)

func TestProgressBySize(t *testing.T) {
	for _, c := range []struct {
		steps []Step
		want  int
	}{
		{nil, 0},
		{[]Step{{State: "done"}, {State: "todo"}}, 50},                                             // no sizes: equal
		{[]Step{{State: "done", Size: 1}, {State: "todo", Size: 3}}, 25},                           // big counts more
		{[]Step{{State: "done", Size: 1}, {State: "failed", Size: 1}}, 50},                         // failed is not done
		{[]Step{{State: "done", Size: 1}, {State: "skipped", Size: 3}}, 100},                       // skipped is out
		{[]Step{{State: "skipped"}}, 100},                                                          // all skipped
		{[]Step{{State: "working", Size: 2, Part: 1, Parts: 2}, {State: "todo"}}, 25},              // pieces
		{[]Step{{State: "done", Size: 1}, {State: "done", Size: 1}, {State: "todo", Size: 1}}, 66}, // never rounded up
	} {
		if p, _ := progress(c.steps); p != c.want {
			t.Errorf("%+v: %d, want %d", c.steps, p, c.want)
		}
	}
}

func TestBoardViewOfAJob(t *testing.T) {
	s := boardServer(t, "%1")
	if c, m := post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","name":"x","state":"working"}}`); c != 200 || m["ok"] != false {
		t.Fatalf("a helper must not start a board: %d %v", c, m)
	}
	post(t, s, "@1", `{"op":"plan","goal":"Fix it","steps":["Find","Fix","Test"],"sizes":[1,3,2]}`)
	post(t, s, "@1", `{"op":"step","n":1,"state":"done"}`)
	post(t, s, "@1", `{"op":"step","n":2,"state":"working"}`)
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","name":"Worker: fix the bug","state":"working"}}`)
	b := board(t, s, "@1")
	v := b.View
	if v == nil || v.State != "working" || v.Now != "Fix" || len(v.Left) != 1 || v.Left[0] != "Test" || v.Latest != "A helper started on PC: fix the bug" || b.Percent != 16 || v.EtaMin != 0 {
		t.Fatalf("%+v %+v", b, v)
	}
	// pieces: shown once each
	post(t, s, "@1", `{"op":"step","n":2,"state":"working","part":1,"parts":3}`)
	n := len(board(t, s, "@1").Updates)
	post(t, s, "@1", `{"op":"step","n":2,"state":"working","part":1,"parts":3}`)
	if b = board(t, s, "@1"); len(b.Updates) != n || b.Percent != 33 || b.View.Now != "Fix (1 of 3 finished)" {
		t.Fatalf("%d %+v", b.Percent, b.View)
	}
	// trouble, then it works again
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","state":"trouble"}}`)
	if b = board(t, s, "@1"); b.View.State != "problem" {
		t.Fatalf("%+v", b.View)
	}
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","state":"done"}}`)
	n = len(board(t, s, "@1").Updates)
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","state":"stopped"}}`)  // tidying up
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@55","state":"stopped"}}`) // not one of ours
	if b = board(t, s, "@1"); len(b.Updates) != n || len(b.Helpers) != 1 || b.Helpers[0].State != "stopped" || b.Helpers[0].Name != "fix the bug" {
		t.Fatalf("%+v", b.Helpers)
	}
	// the same chat id again later is a new helper
	post(t, s, "@1", `{"op":"helper","helper":{"host":"PC","chat":"@9","name":"second","state":"working"}}`)
	if b = board(t, s, "@1"); len(b.Helpers) != 2 {
		t.Fatalf("%+v", b.Helpers)
	}
	_, _ = post(t, s, "@1", `{"op":"ask","text":"Go?"}`)
	if b = board(t, s, "@1"); b.View.State != "needs_you" {
		t.Fatalf("%+v", b.View)
	}
	post(t, s, "@1", `{"op":"step","n":2,"state":"failed"}`)
	post(t, s, "@1", `{"op":"close","result":{"done":"found it","not_done":"the fix"}}`)
	b = board(t, s, "@1")
	if b.View.State != "ended" || !strings.Contains(b.View.Now, "not everything") || b.Result.NotDone != "the fix" || b.Percent != 16 {
		t.Fatalf("%+v %+v", b, b.View)
	}
}

func TestBoardEta(t *testing.T) {
	now := time.Now().UnixMilli()
	min := int64(60000)
	x := &Board{Started: now - 30*min, Steps: []Step{{State: "done"}, {State: "done"}, {State: "working"}, {State: "todo"}}}
	if lo, hi := x.eta(now); lo != 25 || hi != 50 { // 30 min for half: 21..48, rounded up to 5
		t.Fatalf("%d-%d", lo, hi)
	}
	x.Questions = []Question{{State: "answered", TS: now - 25*min, Answered: now - 5*min}, {State: "answered", TS: now - 20*min, Answered: now - 6*min}}
	if lo, hi := x.eta(now); lo != 7 || hi != 20 { // only 10 min were work
		t.Fatalf("without waiting: %d-%d", lo, hi)
	}
	x.Steps[1].State = "todo"
	if lo, _ := x.eta(now); lo != 0 {
		t.Fatal("too early for a guess")
	}
}

func TestBoardPausedStoppedRetired(t *testing.T) {
	x := &Board{Steps: []Step{{Title: "a", State: "working"}}}
	if v := x.view(true, "done", 0); v.State != "paused" {
		t.Fatalf("%+v", v)
	}
	x.Helpers = []Helper{{State: "working"}}
	if v := x.view(true, "done", 0); v.State != "working" || x.quietLine("done") != "Still working on: a. 1 helper busy" {
		t.Fatalf("%+v %s", v, x.quietLine("done"))
	}
	if v := x.view(false, "", 0); v.State != "stopped" {
		t.Fatalf("%+v", v)
	}
	s := boardServer(t, "%2")
	post(t, s, "@2", `{"op":"plan","goal":"old job","steps":["a"]}`)
	s.boards.retire()
	if p, _ := s.boardPane("%2"); s.boards.byPn[p] != nil {
		t.Fatal("a new chat shows the old job")
	}
	if again := newBoardStore(s.home); len(again.byPn) != 1 {
		t.Fatalf("%d boards kept", len(again.byPn))
	}
}

func TestViewBetweenSteps(t *testing.T) {
	x := Board{Steps: []Step{{Title: "Look", State: "done"}, {Title: "Fix", State: "todo"}, {Title: "Test", State: "todo"}}}
	if v := x.view(true, "working", 0); v.State != "working" || v.Now != "Starting: Fix" || len(v.Left) != 1 {
		t.Errorf("%+v", v)
	}
	if v := x.view(true, "done", 0); v.State != "paused" || len(v.Left) != 2 {
		t.Errorf("%+v", v)
	}
	x.Steps = x.Steps[:1]
	if v := x.view(true, "working", 0); v.Now != "Finishing up" {
		t.Errorf("%+v", v)
	}
}
