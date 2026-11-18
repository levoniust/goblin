package core

import "testing"

func TestLauncherLocal(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		l    Launcher
		want bool
	}{
		{Launcher{Kind: "claude", Command: "claude", Icon: "cloud"}, false},
		{Launcher{Kind: "claude", Command: `C:\Users\x\.local\bin\claude.exe`}, false},
		{Launcher{Kind: "kilo", Command: "kilo"}, true},
		{Launcher{Kind: "pi", Command: "pi --model llamacpp/flint"}, true},
		{Launcher{Kind: "shell"}, true},
		{Launcher{Kind: "cl", Command: "claude", Local: &yes}, true}, // claude pointed at a local model
		{Launcher{Kind: "k", Command: "kilo", Local: &no}, false},
	} {
		if c.l.IsLocal() != c.want {
			t.Errorf("%+v local = %v", c.l, !c.want)
		}
	}
}
