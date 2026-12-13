package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

// Claude account health (0.5.0). One Claude Code account per computer user: every Claude Code launcher on this node
// shares it. It is set from Claude Code's StopFailure hook (any Claude session of this user, Goblin chat or not) and
// cleared by the next turn that ends normally, or by the reset time of a usage limit. Kept in claude-health.json so a
// restart does not forget a weekly limit.
type healthStore struct {
	mu   sync.Mutex
	path string
	cur  *core.Health // nil = ok
}

func newHealthStore(home string) *healthStore {
	h := &healthStore{path: filepath.Join(home, "claude-health.json")}
	if b, err := os.ReadFile(h.path); err == nil {
		var x core.Health
		if json.Unmarshal(b, &x) == nil && x.State != "" && x.State != core.HealthOK {
			h.cur = &x
		}
	}
	return h
}

// get: the health right now, nil = ok (an expired limit is ok).
func (h *healthStore) get(now time.Time) *core.Health {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cur == nil || h.cur.OK(now) {
		return nil
	}
	c := *h.cur
	return &c
}

func (h *healthStore) saveLocked() {
	if h.cur == nil {
		os.Remove(h.path)
		return
	}
	b, _ := json.Marshal(h.cur)
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, h.path)
	}
}

// fail records a problem; changed = the state or the reset time is new (worth telling people about).
func (h *healthStore) fail(x core.Health) (changed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := x.Since
	prev := h.cur
	if prev != nil && !prev.OK(now) && prev.State == x.State && prev.Until.Equal(x.Until) {
		return false // the same thing again (several chats hit the same limit)
	}
	if prev != nil && !prev.OK(now) && prev.State == x.State {
		x.Since = prev.Since
	}
	h.cur = &x
	h.saveLocked()
	return true
}

// ok records a turn that ended normally; changed = it had been marked as not working (and that was still in force,
// or a limit whose reset time passed without anyone noticing).
func (h *healthStore) ok() (was *core.Health) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cur == nil {
		return nil
	}
	was, h.cur = h.cur, nil
	h.saveLocked()
	return was
}

// withHealth: the launchers as clients see them: `local` filled in and, for Claude Code launchers whose account
// can't be used right now, `health`.
func (s *Server) withHealth(ls []core.Launcher) []core.Launcher {
	out := core.WithLocal(ls)
	for i := range out { // model: auto = whatever the house model is now (0.7.0)
		if out[i].Model == "auto" {
			out[i].Model = houseModel(s.modelServers(context.Background()), s.cfg.Live().AutoPrefer)
		}
	}
	hl := s.health.get(time.Now())
	if hl == nil {
		return out
	}
	for i := range out {
		if out[i].IsClaudeCode() {
			c := *hl
			out[i].Health = &c
		}
	}
	return out
}

// claudeHook: health side of a Claude Code hook event (before the chat lookup: sessions outside Goblin count too).
// It returns an alert to show (once per change) or nil.
func (s *Server) claudeHook(e HookEvent) *Alert {
	if e.Harness != "claude" {
		return nil
	}
	// Pi and Kilo send Claude-shaped events through `goblin hook claude` too: only Claude Code launchers (or a
	// session outside Goblin, which has no kind and can only be Claude Code) speak for the Claude account.
	if e.Kind != "" && e.Event != "failed" { // StopFailure only ever comes from Claude Code itself
		isClaude := false
		for _, l := range s.cfg.Live().Launchers {
			if l.Kind == e.Kind && l.IsClaudeCode() {
				isClaude = true
			}
		}
		if !isClaude {
			return nil
		}
	}
	now := time.Now()
	switch e.Event {
	case "failed":
		x, ok := core.ClassifyClaude(e.Error, e.Detail, now)
		if !ok || !s.health.fail(x) {
			return nil
		}
		s.ev.broadcast(map[string]any{"type": "info"}) // launchers changed: clients re-read /api/info
		return s.healthAlert(capitalize(x.Summary(time.Local)), x.Detail)
	case "done":
		was := s.health.ok()
		if was == nil {
			return nil
		}
		s.ev.broadcast(map[string]any{"type": "info"})
		return s.healthAlert("Works again", "It was: "+was.Summary(time.Local)+". "+was.Detail)
	}
	return nil
}

// healthAlert: shown as "Claude · <computer>: <title>" (the app puts session name and computer first).
func (s *Server) healthAlert(title, body string) *Alert {
	return s.alerts.notice(title, body, "Claude", s.id.ID)
}

func capitalize(t string) string {
	if t == "" {
		return t
	}
	return strings.ToUpper(t[:1]) + t[1:]
}
