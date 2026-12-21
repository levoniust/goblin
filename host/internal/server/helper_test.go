package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

// startTerm remembers which launcher a chat was started with.
type startTerm struct {
	term.Backend
	got core.Launcher
}

func (f *startTerm) Windows() ([]term.Window, error) { return nil, nil }
func (f *startTerm) CommandFor(l core.Launcher, _ bool) string {
	f.got = l
	return ""
}
func (f *startTerm) NewWindow(_, _, _ string) (string, string, error) { return "@1", "%1", nil }

func TestHelpersAreMarked(t *testing.T) {
	f := &startTerm{}
	s := boardServer(t)
	s.term, s.meta = f, loadMeta(filepath.Join(s.home, "sessions.json"))
	s.cfg.Roots = []string{t.TempDir()}
	s.cfg.Launchers = []core.Launcher{{Kind: "pi", Name: "pi", Command: "pi"}, {Kind: "claude", Name: "claude", Command: "claude"}}
	for body, want := range map[string]bool{
		`{"kind":"pi"}`:                 false, // the person, in the app
		`{"kind":"pi","by":"h/%2"}`:     true,
		`{"kind":"pi","helper":true}`:   true,  // --keep
		`{"kind":"claude","by":"h/%2"}`: false, // allowed by the person before
	} {
		w := httptest.NewRecorder()
		s.createSession(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != 200 || (f.got.HelperBin != "") != want {
			t.Errorf("%s: %d %q", body, w.Code, f.got.HelperBin)
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.home, "helper-bin", "claude")); err != nil || !strings.Contains(string(b), "exit 9") {
		t.Error("no stand-in:", err)
	}
}
