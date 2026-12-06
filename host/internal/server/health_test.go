package server

import (
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

func healthServer(t *testing.T, panes ...string) *Server {
	cfg := &core.Config{Name: "box", Launchers: []core.Launcher{
		{Kind: "claude", Command: "claude"},
		{Kind: "rclaude", Command: `C:\x\claude.exe --settings h.json`},
		{Kind: "pi", Command: "pi --model x"},
	}}
	s := &Server{cfg: cfg, home: t.TempDir(), term: oneChat{panes: panes}, id: &core.Identity{ID: "n1"}}
	s.ev = newEvents(s)
	s.alerts = newAlertStore(s.home)
	s.health = newHealthStore(s.home)
	return s
}

func healthOf(s *Server, kind string) *core.Health {
	for _, l := range s.withHealth(s.cfg.Live().Launchers) {
		if l.Kind == kind {
			return l.Health
		}
	}
	return nil
}

func TestClaudeHealthFlow(t *testing.T) {
	s := healthServer(t, "%1")
	limit := "You've hit your 5-hour limit · resets 3pm (Europe/Berlin)"

	// a Goblin Claude chat hits the limit: both Claude Code launchers are marked, Pi is not; one notice
	s.hookEvent(HookEvent{Chat: "%1", Kind: "claude", Harness: "claude", Event: "failed", Error: "rate_limit", Detail: limit})
	h := healthOf(s, "claude")
	if h == nil || h.State != core.HealthLimited || h.Until.IsZero() {
		t.Fatalf("claude health: %+v", h)
	}
	if r := healthOf(s, "rclaude"); r == nil || r.State != core.HealthLimited {
		t.Fatalf("every Claude Code launcher shares the account: %+v", r)
	}
	if healthOf(s, "pi") != nil {
		t.Fatal("Pi is not Claude")
	}
	notices := func() (n int) {
		for _, a := range s.alerts.all() {
			if a.Pane == "" {
				n++
			}
		}
		return
	}
	if notices() != 1 {
		t.Fatalf("one notice, got %d", notices())
	}
	// the chat itself shows as finished with the error as its last message
	if st, last, _ := s.alerts.view("%1"); st != "done" || last == "" {
		t.Fatalf("chat: %q %q", st, last)
	}
	// the same limit again (another chat, or outside Goblin): no second notice
	s.hookEvent(HookEvent{Harness: "claude", Event: "failed", Error: "rate_limit", Detail: limit, PIDs: []int{999}})
	if notices() != 1 {
		t.Fatal("same limit twice made a second notice")
	}
	// Pi finishing (it uses `goblin hook claude` too) does not clear it
	s.hookEvent(HookEvent{Chat: "%1", Kind: "pi", Harness: "claude", Event: "done", Detail: "ok"})
	if healthOf(s, "claude") == nil {
		t.Fatal("a Pi turn cleared Claude's limit")
	}
	// survives a restart
	s.health = newHealthStore(s.home)
	if healthOf(s, "claude") == nil {
		t.Fatal("forgotten after restart")
	}
	// a Claude turn that ends normally (here: a session outside Goblin) clears it, with one notice
	s.hookEvent(HookEvent{Harness: "claude", Event: "done", PIDs: []int{999}})
	if healthOf(s, "claude") != nil {
		t.Fatal("not cleared by a normal turn")
	}
	if notices() != 2 || s.alerts.all()[0].Title != "Works again" {
		t.Fatalf("works-again notice: %+v", s.alerts.all()[0])
	}
	s.hookEvent(HookEvent{Harness: "claude", Event: "done", PIDs: []int{999}})
	if notices() != 2 {
		t.Fatal("normal turns while ok made notices")
	}
	// login trouble does not clear by time; a non-account error is ignored
	s.hookEvent(HookEvent{Harness: "claude", Event: "failed", Error: "max_output_tokens", Detail: "too long", PIDs: []int{999}})
	if healthOf(s, "claude") != nil {
		t.Fatal("max_output_tokens is not an account problem")
	}
	s.hookEvent(HookEvent{Harness: "claude", Event: "failed", Error: "authentication_failed", Detail: "Please run /login", PIDs: []int{999}})
	if h := healthOf(s, "claude"); h == nil || h.State != core.HealthLogin {
		t.Fatalf("login: %+v", h)
	}
}

func TestHealthExpires(t *testing.T) {
	s := healthServer(t)
	s.health.fail(core.Health{State: core.HealthLimited, Until: time.Now().Add(-time.Second), Since: time.Now().Add(-time.Hour)})
	if healthOf(s, "claude") != nil {
		t.Fatal("a limit past its reset time still blocks")
	}
}
