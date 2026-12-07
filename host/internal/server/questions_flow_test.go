package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

// fakeTerm: one chat (%5) whose screen is set by the test; records every key the host presses.
type fakeTerm struct {
	term.Backend
	mu     sync.Mutex
	screen string
	sent   []string
}

func (f *fakeTerm) Windows() ([]term.Window, error) {
	return []term.Window{{ID: "@5", Pane: "%5", Name: "test chat"}}, nil
}
func (f *fakeTerm) Capture(pane string, lines int) (string, error) { return f.screen, nil }
func (f *fakeTerm) SendKeys(pane string, keys []string, literal string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if literal != "" {
		f.sent = append(f.sent, "'"+literal+"'")
	}
	f.sent = append(f.sent, keys...)
	return nil
}

func flowServer(t *testing.T, ft *fakeTerm) *Server {
	s := &Server{term: ft, alerts: newAlertStore(t.TempDir()), id: &core.Identity{ID: "h1"}}
	s.ev = newEvents(s)
	return s
}

func call(t *testing.T, s *Server, h http.HandlerFunc, method, id, body string) (int, string) {
	r := httptest.NewRequest(method, "/api/alerts/"+id, strings.NewReader(body))
	r.SetPathValue("aid", id)
	w := httptest.NewRecorder()
	h(w, r)
	return w.Code, w.Body.String()
}

// The whole path: a Claude Code hook with 3 questions -> the alert has them all -> one answer presses every key.
func TestQuestionFlowClaude(t *testing.T) {
	ft := &fakeTerm{}
	s := flowServer(t, ft)
	s.hookEvent(HookEvent{Chat: "%5", Kind: "claude", Harness: "test", Event: "question", UI: uiClaude, Questions: []AskQuestion{
		{Question: "Pick a color", Options: opts("Red", "Green"), Other: true},
		{Question: "Which extras?", Options: opts("Cheese", "Bacon"), Multi: true, Other: true},
	}})
	_, _, p := s.alerts.view("%5")
	if p == nil || len(p.Questions) != 2 {
		t.Fatalf("pending %+v", p)
	}
	id := itoa(p.ID)
	if code, body := call(t, s, s.getAlert, "GET", id, ""); code != 200 || !strings.Contains(body, `"Which extras?"`) || !strings.Contains(body, `"ui":"claude-code"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, s, s.answerAlert, "POST", id, `{"answers":[{"pick":[3]}]}`); code != 400 {
		t.Fatalf("a wrong answer: %d %s", code, body)
	}
	code, body := call(t, s, s.answerAlert, "POST", id, `{"answers":[{"text":"Purple"},{"pick":[1,2]}]}`)
	if code != 200 || !strings.Contains(body, "Purple · Cheese, Bacon") {
		t.Fatalf("%d %s", code, body)
	}
	want := "'3' 'Purple' Enter '1' '2' Down Down Down Enter '1'"
	if got := strings.Join(ft.sent, " "); got != want {
		t.Fatalf("keys %q\nwant %q", got, want)
	}
	if a := s.alerts.get(p.ID); a.State != "answered" {
		t.Fatalf("state %s", a.State)
	}
}

// A Claude Code permission prompt: the real choices come off the screen (before: a guessed Yes / No).
func TestPermissionFromScreen(t *testing.T) {
	ft := &fakeTerm{screen: " Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and don't ask again for git commands\n   3. No, and tell Claude what to do differently (esc)\n"}
	s := flowServer(t, ft)
	s.hookEvent(HookEvent{Chat: "%5", Kind: "claude", Harness: "test", Event: "permission", Title: "Allow Bash?", Detail: "git push", UI: uiClaude})
	_, _, p := s.alerts.view("%5")
	code, body := call(t, s, s.getAlert, "GET", itoa(p.ID), "")
	if code != 200 || !strings.Contains(body, "don't ask again") || !strings.Contains(body, `"ui":"digits"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, s, s.answerAlert, "POST", itoa(p.ID), `{"answers":[{"pick":[2]}]}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := strings.Join(ft.sent, " "); got != "'2'" {
		t.Fatalf("keys %q", got)
	}
}

// A Pi select dialog: no options in the hook, read off the screen, answered with arrows.
func TestPiQuestionFromScreen(t *testing.T) {
	ft := &fakeTerm{screen: "────\n\n Which one?\n\n → Alpha\n   Beta\n   Gamma\n\n ↑↓ navigate  enter select  esc cancel\n\n────\n"}
	s := flowServer(t, ft)
	s.hookEvent(HookEvent{Chat: "%5", Kind: "pi", Harness: "test", Event: "question", Detail: "Which one?", UI: uiPi,
		Questions: []AskQuestion{{Question: "Which one?", Options: []AlertOption{}, Other: true}}})
	_, _, p := s.alerts.view("%5")
	if code, body := call(t, s, s.getAlert, "GET", itoa(p.ID), ""); code != 200 || !strings.Contains(body, `"Gamma"`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, s, s.answerAlert, "POST", itoa(p.ID), `{"answers":[{"pick":[3]}]}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := strings.Join(ft.sent, " "); got != "Down Down Enter" {
		t.Fatalf("keys %q", got)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }
