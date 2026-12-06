package core

import (
	"testing"
	"time"
)

// The messages are real Claude Code errors (Claude Code 2.1, 2026-11/12).
func TestClassifyClaude(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 6, 13, 10, 0, 0, zone)
	cases := []struct {
		typ, text string
		state     string
		until     time.Time
	}{
		{"rate_limit", "You've hit your 5-hour limit · resets 3pm (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 6, 15, 0, 0, 0, zone)},
		{"", "You've hit your 5-hour limit · resets 3pm (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 6, 15, 0, 0, 0, zone)},
		{"", "You've hit your 5-hour limit · resets 1am (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 7, 1, 0, 0, 0, zone)},
		{"", "You've hit your 5-hour limit · resets 2:30pm (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 6, 14, 30, 0, 0, zone)},
		{"", "You've hit your 5-hour limit · resets 1pm (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 7, 13, 0, 0, 0, zone)}, // 1pm already passed
		{"rate_limit", "You've hit your weekly limit · resets Dec 9, 5pm (Europe/Berlin)", HealthLimited, time.Date(2026, 12, 9, 17, 0, 0, 0, zone)},
		{"rate_limit", "You've hit your weekly limit · resets Jan 2, 5pm (Europe/Berlin)", HealthLimited, time.Date(2027, 1, 2, 17, 0, 0, 0, zone)},
		{"rate_limit", "rate limited", HealthLimited, now.Add(time.Hour)}, // no reset time: an hour
		{"", "Login reached its time limit · Please run /login", HealthLogin, time.Time{}},
		{"authentication_failed", "", HealthLogin, time.Time{}},
		{"", "Claude Code can't use your Claude subscription, usually because a payment is past due · Pay or renew at https://claude.ai/settings", HealthBilling, time.Time{}},
		{"billing_error", "anything", HealthBilling, time.Time{}},
		{"overloaded", "Overloaded", HealthError, now.Add(5 * time.Minute)},
		{"", "You have hit your weekly limit", HealthLimited, now.Add(time.Hour)},
	}
	for _, c := range cases {
		h, ok := ClassifyClaude(c.typ, c.text, now)
		if !ok || h.State != c.state || !h.Until.Equal(c.until) {
			t.Errorf("%q %q: got ok=%v %s until %v, want %s until %v", c.typ, c.text, ok, h.State, h.Until, c.state, c.until)
		}
	}
	for _, text := range []string{"Here is the summary you asked for.", "The weekly report is done", ""} {
		if h, ok := ClassifyClaudeText(text, now); ok {
			t.Errorf("%q: not an account problem, got %s", text, h.State)
		}
	}
	if _, ok := ClassifyClaude("max_output_tokens", "Response too long", now); ok {
		t.Error("max_output_tokens is not an account problem")
	}
}

func TestStateFromSummary(t *testing.T) {
	now := time.Now()
	for _, st := range []string{HealthLimited, HealthLogin, HealthBilling, HealthError} {
		h := Health{State: st, Until: now.Add(time.Hour)}
		if got := StateFromSummary(h.Summary(time.Local)); got != st {
			t.Errorf("%s -> %q -> %q", st, h.Summary(time.Local), got)
		}
	}
	if StateFromSummary("Finished") != "" {
		t.Error("Finished is no state")
	}
}

func TestHealthOK(t *testing.T) {
	now := time.Now()
	var nilH *Health
	if !nilH.OK(now) {
		t.Error("nil = ok")
	}
	if (&Health{State: HealthLimited, Until: now.Add(time.Minute)}).OK(now) {
		t.Error("limited before reset")
	}
	if !(&Health{State: HealthLimited, Until: now.Add(-time.Minute)}).OK(now) {
		t.Error("limited after reset = ok")
	}
	if (&Health{State: HealthLogin}).OK(now.Add(1000 * time.Hour)) {
		t.Error("login never clears by time")
	}
}

func TestIsClaudeCode(t *testing.T) {
	for cmd, want := range map[string]bool{
		"claude": true, "claude --continue": true, `C:\x\claude.exe --settings C:/AI/goblin/h.json`: true,
		"pi --model x": false, "": false, "claude-local": false, "kilo": false,
	} {
		if got := (Launcher{Command: cmd}).IsClaudeCode(); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}
