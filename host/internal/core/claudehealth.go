package core

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Claude's reset times name a time zone; Windows has no zoneinfo of its own
)

// Claude account health (0.5.0): when Claude Code stops working because the account hit a usage limit, the login ran
// out or the subscription is not paid, Goblin notices it (the StopFailure hook, or the error text a chat shows),
// remembers it per computer, and clients and the orchestrator route around it until it is back.

// Health states. An empty or "ok" state means the launcher can be used.
const (
	HealthOK      = "ok"
	HealthLimited = "limited" // usage limit (5-hour, weekly, ...): back by itself at Until
	HealthLogin   = "login"   // signed out / login expired: back when someone logs in again
	HealthBilling = "billing" // subscription not paid / account on hold: back when it is paid
	HealthError   = "error"   // overloaded / server error: try again after Until (a few minutes)
)

// Health of a launcher's account, as clients see it in /api/launchers (only set when not ok).
type Health struct {
	State  string    `json:"state"`
	Until  time.Time `json:"until,omitzero"` // limited / error: when it should work again (zero = unknown)
	Detail string    `json:"detail,omitempty"`
	Error  string    `json:"error,omitempty"` // Claude Code's error type, e.g. rate_limit
	Since  time.Time `json:"since"`
}

// OK: usable right now (an expired limit counts as usable).
func (h *Health) OK(now time.Time) bool {
	if h == nil || h.State == "" || h.State == HealthOK {
		return true
	}
	if (h.State == HealthLimited || h.State == HealthError) && !h.Until.IsZero() && !now.Before(h.Until) {
		return true
	}
	return false
}

// Summary: one short line, e.g. "limit until 15:00", "needs login".
func (h *Health) Summary(loc *time.Location) string {
	if h == nil {
		return "ok"
	}
	until := ""
	if !h.Until.IsZero() {
		u := h.Until.In(loc)
		if u.YearDay() == time.Now().In(loc).YearDay() {
			until = " until " + u.Format("15:04")
		} else {
			until = " until " + u.Format("Mon Jan 2 15:04")
		}
	}
	switch h.State {
	case HealthLimited:
		return "usage limit" + until
	case HealthLogin:
		return "needs login"
	case HealthBilling:
		return "needs payment"
	case HealthError:
		return "API errors" + until
	}
	return h.State
}

// IsClaudeCode: the launcher runs Claude Code (command `claude ...`, any path, .exe or not).
func (l Launcher) IsClaudeCode() bool {
	c := strings.Fields(strings.ToLower(strings.ReplaceAll(l.Command, `\`, "/")))
	return len(c) > 0 && strings.TrimSuffix(filepath.Base(c[0]), ".exe") == "claude"
}

// ClassifyClaude turns Claude Code's StopFailure error type and/or its error text into a Health. ok=false: not an
// account problem (a bad request, a too-long answer, ...): nothing to remember.
func ClassifyClaude(errType, text string, now time.Time) (Health, bool) {
	h := Health{Error: errType, Detail: clipLine(text, 200), Since: now}
	switch errType {
	case "rate_limit":
		h.State = HealthLimited
	case "authentication_failed", "oauth_org_not_allowed", "verification_required", "cloud_credential_error":
		h.State = HealthLogin
	case "billing_error", "account_on_hold":
		h.State = HealthBilling
	case "overloaded", "server_error":
		h.State = HealthError
	}
	if h.State == "" { // unknown or missing type: the text decides
		h.State = stateFromText(text)
	}
	if h.State == "" {
		return Health{}, false
	}
	switch h.State {
	case HealthLimited:
		if t, ok := ParseReset(text, now); ok {
			h.Until = t
		} else {
			h.Until = now.Add(time.Hour) // unknown reset: look again in an hour (the next real use confirms)
		}
	case HealthError:
		h.Until = now.Add(5 * time.Minute)
	}
	return h, true
}

// StateFromSummary: the state named by a Summary ("usage limit until 15:00" -> limited), "" if none. The host
// titles a chat whose turn failed "Claude: <summary>", so clients can read the state without parsing Claude's text.
func StateFromSummary(s string) string {
	s = strings.ToLower(s)
	switch {
	case strings.HasPrefix(s, "usage limit"):
		return HealthLimited
	case strings.HasPrefix(s, "needs login"):
		return HealthLogin
	case strings.HasPrefix(s, "needs payment"):
		return HealthBilling
	case strings.HasPrefix(s, "api errors"):
		return HealthError
	}
	return ""
}

// ClassifyClaudeText: the same, from text alone (a chat's last message or screen); used by goblin-agent wait.
func ClassifyClaudeText(text string, now time.Time) (Health, bool) {
	return ClassifyClaude("", text, now)
}

var (
	reLimit   = regexp.MustCompile(`(?i)you('?ve| have) (hit|reached) your .{0,30}limit|usage limit reached|limit will reset`)
	reLogin   = regexp.MustCompile(`(?i)please run /login|login reached its time limit|oauth token (has )?expired|invalid api key|not logged in`)
	reBilling = regexp.MustCompile(`(?i)payment is past due|pay or renew|can'?t use your claude subscription|credit balance is too low|account (is )?on hold`)
)

func stateFromText(t string) string {
	switch {
	case reBilling.MatchString(t):
		return HealthBilling
	case reLogin.MatchString(t):
		return HealthLogin
	case reLimit.MatchString(t):
		return HealthLimited
	}
	return ""
}

// "resets 3pm (Europe/Berlin)", "resets 3:30am (Europe/Berlin)", "resets Nov 30, 5pm (Europe/Berlin)"
var reReset = regexp.MustCompile(`(?i)resets?\s+(?:at\s+)?(?:([A-Z][a-z]{2,8})\s+(\d{1,2}),?\s+)?(\d{1,2})(?::(\d{2}))?\s*([ap]m)\b(?:\s*\(([A-Za-z_]+/[A-Za-z_/]+|UTC)\))?`)

// ParseReset finds the reset time in a limit message: the next such moment after now, in the zone the message names
// (else now's zone).
func ParseReset(text string, now time.Time) (time.Time, bool) {
	m := reReset.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	loc := now.Location()
	if m[6] != "" {
		if l, err := time.LoadLocation(m[6]); err == nil {
			loc = l
		}
	}
	hour, _ := strconv.Atoi(m[3])
	min := 0
	if m[4] != "" {
		min, _ = strconv.Atoi(m[4])
	}
	if hour < 1 || hour > 12 || min > 59 {
		return time.Time{}, false
	}
	hour %= 12
	if strings.EqualFold(m[5], "pm") {
		hour += 12
	}
	n := now.In(loc)
	if m[1] != "" { // a date: "Nov 30"
		mon, ok := parseMonth(m[1])
		day, _ := strconv.Atoi(m[2])
		if !ok || day < 1 || day > 31 {
			return time.Time{}, false
		}
		t := time.Date(n.Year(), mon, day, hour, min, 0, 0, loc)
		if t.Before(n.Add(-24 * time.Hour)) { // "Jan 2" seen on Dec 30: next year
			t = t.AddDate(1, 0, 0)
		}
		return t, true
	}
	t := time.Date(n.Year(), n.Month(), n.Day(), hour, min, 0, 0, loc)
	if !t.After(n) {
		t = t.AddDate(0, 0, 1)
	}
	return t, true
}

func parseMonth(s string) (time.Month, bool) {
	s = strings.ToLower(s)
	for m := time.January; m <= time.December; m++ {
		if strings.HasPrefix(strings.ToLower(m.String()), s[:min(3, len(s))]) && len(s) >= 3 {
			return m, true
		}
	}
	return 0, false
}

func clipLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
