package main

import (
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestIsCloud(t *testing.T) {
	yes := true
	for _, c := range []struct {
		l    core.Launcher
		want bool
	}{
		{core.Launcher{Command: "claude", Claude: true, Local: &yes}, true}, // marked local by hand: still cloud
		{core.Launcher{Command: "codex --no-daemon", Local: &yes}, true},
		{core.Launcher{Command: `C:\x\codex.exe`}, true},
		{core.Launcher{Command: "opencode", Icon: "chip"}, false},
		{core.Launcher{Command: ""}, false},
	} {
		if got := isCloud(c.l); got != c.want {
			t.Errorf("%+v: %v", c.l, got)
		}
	}
}

func TestAllowed(t *testing.T) {
	ask := cloudQuestion("Powerhouse", "ChatGPT") + " Why: hard"
	q := func(text, state, opt string) question { return question{Text: text, State: state, Option: opt} }
	for name, c := range map[string]struct {
		qs   []question
		want bool
	}{
		"nothing asked":    {nil, false},
		"not answered":     {[]question{q(ask, "open", "")}, false},
		"yes":              {[]question{q(ask, "answered", cloudYes)}, true},
		"no":               {[]question{q(ask, "answered", "No, use the local models")}, false},
		"only a note":      {[]question{q(ask, "answered", "")}, false},
		"other question":   {[]question{q("Go on?", "answered", cloudYes)}, false},
		"other agent":      {[]question{q(cloudQuestion("Powerhouse", "Claude"), "answered", cloudYes)}, false},
		"other computer":   {[]question{q(cloudQuestion("Laptop", "ChatGPT"), "answered", cloudYes)}, false},
		"no, later yes":    {[]question{q(ask, "answered", "No"), q(ask, "answered", cloudYes)}, true},
		"yes, later no":    {[]question{q(ask, "answered", cloudYes), q(ask, "answered", "No")}, false},
		"yes, asked again": {[]question{q(ask, "answered", cloudYes), q(ask, "open", "")}, true},
	} {
		if got := allowed(c.qs, "Powerhouse", "ChatGPT"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestShellCloud(t *testing.T) {
	for text, want := range map[string]bool{
		"claude -p hi": true, "cd x && ~/.local/bin/claude": true, "CODEX.EXE exec": true, "sh -c 'codex'": true,
		"ls": false, "cat claude-notes.md": false, "go test ./...": false,
	} {
		if shellCloud("shell", text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
	if shellCloud("opencode", "write about claude") {
		t.Error("only shells: a task may mention it")
	}
	if !shellCloud("opencode", "claude -p hi") || !shellCloud("pi", "codex") || shellCloud("pi", "claude is a name, explain it") {
		t.Error("the shell left behind by an agent")
	}
	t.Setenv("GOBLIN_KIND", "opencode")
	if gated() {
		t.Error("a chat of the person's own")
	}
	t.Setenv("GOBLIN_HELPER", "1")
	if !gated() {
		t.Error("a helper's chat")
	}
}
