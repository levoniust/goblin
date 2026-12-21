package server

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

func TestTitleAndPromptNames(t *testing.T) {
	l := core.Launcher{Kind: "claude", Name: "claude", Label: "Claude Code", Command: "claude"}
	for in, want := range map[string]string{
		"✳ Crawl4AI repository evaluation": "Crawl4AI repository evaluation", "⠂ Fix the shadow": "Fix the shadow",
		"OC | Fix failing tests in gt/work/shop": "Fix failing tests in gt/work/shop", "✳ Claude Code": "", "OpenCode": "",
		"workstation": "", "π - my project": "", `C:\Users\x\pi.cmd`: "", "": "", "~/projects/my stuff": "", "OC | New session - 2026-12-13T00": "",
		"✳ A very long conversation title about many things": "A very long conversation title about",
		"Ärger mit dem Übergang":                             "Ärger mit dem Übergang",
	} {
		if got := titleName(in, "/home/x/luna", l); got != want {
			t.Errorf("title %q: %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"can you please fix the failing tests in luna?": "Fix the failing tests in luna", "hi": "", "/model": "", "yes": "",
		"how many agents can run\nsecond line": "How many agents can run", "üüüüüüüüüüüüüüüüüüüüüüüüüüü a": "ÜÜÜ",
	} {
		got := promptName(in)
		if want == "ÜÜÜ" {
			if len(got) > autoNameMax || !strings.HasPrefix(got, "Üü") || strings.ContainsRune(got, 0xFFFD) {
				t.Errorf("long word: %q", got)
			}
		} else if got != want {
			t.Errorf("prompt %q: %q, want %q", in, got, want)
		}
	}
}

type nameTerm struct {
	term.Backend
	ws []term.Window
}

func (f *nameTerm) Windows() ([]term.Window, error) { return append([]term.Window{}, f.ws...), nil }
func (f *nameTerm) Rename(id, name string) error    { f.ws[0].Name = name; return nil }

func TestChatsNameThemselves(t *testing.T) {
	f := &nameTerm{ws: []term.Window{{ID: "@1", Pane: "%1", Name: "claude", Cwd: "/home/x"}}}
	s := boardServer(t)
	s.term, s.meta = f, loadMeta(filepath.Join(s.home, "sessions.json"))
	s.cfg.Launchers = []core.Launcher{{Kind: "claude", Name: "claude"}, {Kind: "orch", Name: "Goblin", Orchestrator: true}}
	set := func(pane, name, title string, m Meta) {
		for i := range f.ws {
			if f.ws[i].Pane == pane {
				f.ws[i].Name, f.ws[i].Title = name, title
			}
		}
		s.meta.Live[pane] = m
	}
	look := func() {
		seen := map[string]string{}
		for range 2 {
			ws, _ := f.Windows()
			s.nameChats(ws, seen)
		}
	}
	name := func(pane string) string {
		w, _ := s.windowFor(pane)
		return w.Name
	}
	p := f.ws[0].Pane
	set(p, "claude", "✳ Claude Code", Meta{Kind: "claude", Name: "claude"})
	if look(); name(p) != "claude" {
		t.Fatal("nothing to name it after yet:", name(p))
	}
	s.nameFromPrompt(p, "please look at the garden lights")
	s.nameFromPrompt(p, "and then something else")
	if look(); name(p) != "Look at the garden lights" {
		t.Fatal(name(p))
	}
	f.ws[0].Title = "✳ Garden lights flicker"
	if look(); name(p) != "Garden lights flicker" || s.meta.Live[p].Name != name(p) {
		t.Fatal(name(p))
	}
	f.ws[0].Title = "✳ Claude Code" // after /clear: keeps its last name
	if look(); name(p) != "Garden lights flicker" {
		t.Fatal(name(p))
	}
	ren := func(n string) int {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"`+n+`"}`))
		r.SetPathValue("sid", p)
		w := httptest.NewRecorder()
		s.renameSession(w, r)
		return w.Code
	}
	f.ws[0].Title = "✳ Another subject here"
	if ren("My lights"); name(p) != "My lights" {
		t.Fatal(name(p))
	}
	if look(); name(p) != "My lights" {
		t.Fatal("a person's name was changed:", name(p))
	}
	ren("")
	if look(); name(p) != "Another subject here" {
		t.Fatal("renamed to nothing = names itself again:", name(p))
	}
	set(p, "Worker: x", "✳ Some title here", Meta{Kind: "claude", Name: "Worker: x"})
	if look(); name(p) != "Worker: x" {
		t.Fatal("a given name was changed:", name(p))
	}
	set(p, "Goblin", "OC | Some title here", Meta{Kind: "orch", Name: "Goblin"})
	if look(); name(p) != "Goblin" {
		t.Fatal("no job yet: the Overlord keeps its name:", name(p))
	}
	s.nameFromPrompt(p, "please make four small tools")
	if look(); name(p) != "Make four small tools" {
		t.Fatal(name(p))
	}
	s.boards.byPn[p] = &Board{Pane: p, Goal: "Four small Python tools, each with its own checks"}
	if look(); name(p) != "Four small Python tools" {
		t.Fatal("named after its job:", name(p))
	}
	s.boards.byPn[p] = &Board{Pane: p, Goal: "Update version 2.5 of the app"}
	if look(); name(p) != "Update version 2.5 of the app" {
		t.Fatal("a new job, a new name:", name(p))
	}
	delete(s.boards.byPn, p) // after a reboot the board is put away
	if look(); name(p) != "Update version 2.5 of the app" {
		t.Fatal("keeps the last job's name:", name(p))
	}
	ren("My boss")
	s.boards.byPn[p] = &Board{Pane: p, Goal: "Something else entirely"}
	if look(); name(p) != "My boss" {
		t.Fatal("a person's name was changed:", name(p))
	}
}
