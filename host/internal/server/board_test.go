package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

// oneChat: a terminal backend with one running chat (only Windows is used by boards).
type oneChat struct {
	term.Backend
	panes []string
}

func (o oneChat) Windows() ([]term.Window, error) {
	var ws []term.Window
	for i, p := range o.panes {
		ws = append(ws, term.Window{ID: "@" + p[1:], Pane: p, Index: i, Name: "Orchestrator"})
	}
	return ws, nil
}

func boardServer(t *testing.T, panes ...string) *Server {
	s := &Server{cfg: &core.Config{}, home: t.TempDir(), term: oneChat{panes: panes}}
	s.ev = newEvents(s)
	s.boards = newBoardStore(s.home)
	return s
}

func post(t *testing.T, s *Server, sid, body string) (int, map[string]any) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/board/x", strings.NewReader(body))
	r.SetPathValue("sid", sid)
	s.postBoard(w, r)
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, m
}

func board(t *testing.T, s *Server, sid string) Board {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/board/x", nil)
	r.SetPathValue("sid", sid)
	s.getBoard(w, r)
	var b Board
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &b) != nil {
		t.Fatalf("get board %s: %d %s", sid, w.Code, w.Body)
	}
	return b
}

func TestBoardPlanStepsPercent(t *testing.T) {
	s := boardServer(t, "%7")
	if c, _ := post(t, s, "@7", `{"op":"plan","goal":"Fix the shadows","steps":["Read the bug","Fix it","Run tests","Review"]}`); c != 200 {
		t.Fatal(c)
	}
	post(t, s, "@7", `{"op":"step","n":1,"state":"done"}`)
	post(t, s, "%7", `{"op":"step","n":2,"state":"working","note":"on GamingPC"}`)
	b := board(t, s, "@7")
	if b.Goal != "Fix the shadows" || b.Percent != 25 || b.Current != "Step 2 of 4: Fix it" || b.Name != "Orchestrator" {
		t.Fatalf("%+v", b)
	}
	// the same step state again (an agent retrying) adds nothing to the timeline
	n := len(b.Updates)
	post(t, s, "@7", `{"op":"step","n":1,"state":"done"}`)
	if b = board(t, s, "@7"); len(b.Updates) != n {
		t.Fatalf("repeat added an update: %d -> %d", n, len(b.Updates))
	}
	// re-planning keeps finished steps
	post(t, s, "@7", `{"op":"plan","steps":["Read the bug","Fix it","Run tests","Review","Write notes"]}`)
	if b = board(t, s, "@7"); b.Percent != 20 || b.Steps[0].State != "done" || b.Steps[1].State != "working" {
		t.Fatalf("replan: %+v", b)
	}
	if c, _ := post(t, s, "@7", `{"op":"step","n":9,"state":"done"}`); c != 400 {
		t.Fatalf("bad step: %d", c)
	}
	if c, _ := post(t, s, "@7", `{"op":"step","n":1,"state":"bogus"}`); c != 400 {
		t.Fatalf("bad state: %d", c)
	}
	if c, _ := post(t, s, "@99", `{"op":"update","text":"x"}`); c != 404 {
		t.Fatalf("no chat: %d", c)
	}
	// stored: a new store (restart) sees it, and it is still readable after the chat ended (by pane)
	s2 := boardServer(t)
	s2.home, s2.boards = s.home, newBoardStore(s.home)
	if b = board(t, s2, "%7"); b.Percent != 20 || len(b.Updates) < 4 {
		t.Fatalf("after restart: %+v", b)
	}
}

func TestBoardQuestionWithNote(t *testing.T) {
	s := boardServer(t, "%3")
	post(t, s, "@3", `{"op":"plan","goal":"g","steps":["a"]}`)
	c, m := post(t, s, "@3", `{"op":"ask","text":"Push to GitHub now?","options":["Yes","No","Later"]}`)
	qid, _ := m["question"].(string)
	if c != 200 || qid == "" {
		t.Fatalf("ask: %d %v", c, m)
	}
	answer := func(body string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/board/@3/answer", strings.NewReader(body))
		r.SetPathValue("sid", "@3")
		s.answerBoard(w, r)
		return w.Code
	}
	if code := answer(`{"question":"` + qid + `"}`); code != 400 {
		t.Fatalf("empty answer: %d", code)
	}
	if code := answer(`{"question":"` + qid + `","option":"Later","note":"after 1.2 ships"}`); code != 200 {
		t.Fatalf("answer: %d", code)
	}
	if code := answer(`{"question":"` + qid + `","option":"Yes"}`); code != 409 {
		t.Fatalf("second answer: %d", code)
	}
	b := board(t, s, "@3")
	q := b.Questions[0]
	if q.State != "answered" || q.Option != "Later" || q.Note != "after 1.2 ships" || q.Options[2] != "Later" {
		t.Fatalf("%+v", q)
	}
	// a note alone is an answer too
	_, m = post(t, s, "@3", `{"op":"ask","text":"Which folder?"}`)
	if code := answer(`{"question":"` + m["question"].(string) + `","note":"use ~/projects/app"}`); code != 200 {
		t.Fatalf("note-only: %d", code)
	}
}

func TestBoardNudge(t *testing.T) {
	s := boardServer(t, "%5")
	post(t, s, "@5", `{"op":"plan","goal":"g","steps":["a","b"]}`)
	post(t, s, "@5", `{"op":"step","n":1,"state":"working"}`)
	s.nudgeBoards() // fresh: nothing
	if n := len(board(t, s, "@5").Updates); n != 2 {
		t.Fatalf("too early: %d updates", n)
	}
	s.boards.mu.Lock()
	s.boards.byPn["%5"].Updated = time.Now().Add(-11 * time.Minute).UnixMilli()
	s.boards.mu.Unlock()
	s.nudgeBoards()
	s.nudgeBoards() // once per quiet period
	b := board(t, s, "@5")
	if len(b.Updates) != 3 || !b.Updates[2].Auto || b.Updates[2].Text != "Still working on: a" {
		t.Fatalf("%+v", b.Updates)
	}
	// quiet for another while: its own line is replaced, not repeated
	s.boards.mu.Lock()
	s.boards.byPn["%5"].Nudged = time.Now().Add(-6 * time.Minute).UnixMilli()
	s.boards.mu.Unlock()
	s.nudgeBoards()
	if n := len(board(t, s, "@5").Updates); n != 3 {
		t.Fatalf("%d updates", n)
	}
}

// The agent that asked ("May I use Claude?") can't answer itself; the person's app can.
func TestAskerCannotAnswer(t *testing.T) {
	s := boardServer(t)
	s.boards.byPn["%9"] = &Board{Pane: "%9"}
	do := func(h http.HandlerFunc, who, body string) int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("sid", "%9")
		w := httptest.NewRecorder()
		h(w, r.WithContext(context.WithValue(r.Context(), memberKey, core.Member{ID: who, Name: who})))
		return w.Code
	}
	if c := do(s.postBoard, "agent", `{"op":"ask","text":"May I?","options":["Yes"]}`); c != 200 {
		t.Fatal(c)
	}
	a := `{"question":"` + s.boards.byPn["%9"].Questions[0].ID + `","option":"Yes"}`
	if c := do(s.answerBoard, "agent", a); c != 403 {
		t.Fatal("the agent answered itself:", c)
	}
	if c := do(s.answerBoard, "phone", a); c != 200 {
		t.Fatal(c)
	}
}
