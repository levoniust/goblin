package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleNote = "<!-- editors only -->\n# Net (you are on {pc})\n\n- shared line\n<!-- full -->\n- secret route: {goblin} ssh Powerhouse\n<!-- /full -->\n- last line\n"

func TestRenderNoteLevels(t *testing.T) {
	full := RenderNote(sampleNote, "", "GamingPC", `C:\AI\goblin\goblin.exe`)
	if !strings.Contains(full, `C:\AI\goblin\goblin.exe ssh Powerhouse`) || !strings.Contains(full, "you are on GamingPC") {
		t.Fatalf("full: %q", full)
	}
	if strings.Contains(full, "<!--") || strings.Contains(full, "editors only") {
		t.Fatalf("comments left in: %q", full)
	}
	lim := RenderNote(strings.ReplaceAll(sampleNote, "\n", "\r\n"), "limited", "Laptop", "g")
	if strings.Contains(lim, "secret route") || !strings.Contains(lim, "shared line") || !strings.Contains(lim, "last line") {
		t.Fatalf("limited: %q", lim)
	}
	if strings.Contains(lim, "\r") || strings.Contains(lim, "\n\n\n") {
		t.Fatalf("line ends: %q", lim)
	}
}

func TestMergeNote(t *testing.T) {
	own := "# My own rules\nkeep me\n"
	a := MergeNote(own, "NOTE v1")
	if !strings.HasPrefix(a, NoteBegin) || !strings.HasSuffix(a, own) {
		t.Fatalf("first merge: %q", a)
	}
	b := MergeNote(a, "NOTE v2")
	if strings.Contains(b, "v1") || !strings.Contains(b, "NOTE v2") || strings.Count(b, NoteBegin) != 1 || !strings.HasSuffix(b, own) {
		t.Fatalf("update: %q", b)
	}
	if MergeNote(b, "NOTE v2") != b {
		t.Fatal("same note must not change the file")
	}
	if c := MergeNote(b, ""); c != own {
		t.Fatalf("removal: %q", c)
	}
	if MergeNote("", "X") != NoteBegin+"\nX\n"+NoteEnd+"\n" {
		t.Fatal("empty file")
	}
	crlf := MergeNote("a\r\nb\r\n", "N")
	if strings.Count(crlf, "\r\n") != strings.Count(crlf, "\n") {
		t.Fatalf("CRLF file must stay CRLF: %q", crlf)
	}
	// own text after the block survives updates
	mid := NoteBegin + "\nold\n" + NoteEnd + "\nafter\n"
	if got := MergeNote("before\n"+mid, "new"); got != "before\n"+NoteBegin+"\nnew\n"+NoteEnd+"\nafter\n" {
		t.Fatalf("middle: %q", got)
	}
}

func TestApplyNoteOnlyExistingFolders(t *testing.T) {
	d := t.TempDir()
	pi := filepath.Join(d, ".pi", "agent")
	os.MkdirAll(pi, 0o755)
	os.WriteFile(filepath.Join(pi, "AGENTS.md"), []byte("own\n"), 0o600)
	tg := NoteTargets(d, "linux")
	ch, errs := ApplyNote(tg, "BLOCK")
	if len(errs) > 0 || len(ch) != 1 {
		t.Fatalf("changed %v errs %v", ch, errs)
	}
	if _, err := os.Stat(filepath.Join(d, ".claude")); !os.IsNotExist(err) {
		t.Fatal("must not create harness folders")
	}
	b, _ := os.ReadFile(filepath.Join(pi, "AGENTS.md"))
	if !strings.Contains(string(b), "BLOCK") || !strings.HasSuffix(string(b), "own\n") {
		t.Fatalf("content %q", b)
	}
	if bak, _ := os.ReadFile(filepath.Join(pi, "AGENTS.md.before-goblin")); string(bak) != "own\n" {
		t.Fatalf("backup %q", bak)
	}
	if st, _ := os.Stat(filepath.Join(pi, "AGENTS.md")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	os.MkdirAll(filepath.Join(d, ".claude"), 0o755) // folder exists, file not yet: created
	ch, _ = ApplyNote(tg, "BLOCK")
	if len(ch) != 1 || !strings.HasSuffix(ch[0], "CLAUDE.md") {
		t.Fatalf("second run changed %v", ch)
	}
	if ch, _ = ApplyNote(tg, "BLOCK"); len(ch) != 0 {
		t.Fatalf("nothing new must change nothing: %v", ch)
	}
}

func TestSyncNoteFetchCacheAndOff(t *testing.T) {
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("USERPROFILE", d)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	os.MkdirAll(filepath.Join(d, ".codex"), 0o755)
	body := sampleNote
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body == "" {
			http.Error(w, "gone", 500)
			return
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Config{Name: "Box", SharedNote: srv.URL, SharedNoteLevel: "limited"}
	data := t.TempDir()
	c.SyncNote(context.Background(), data)
	f := filepath.Join(d, ".codex", "AGENTS.md")
	b, _ := os.ReadFile(f)
	if !strings.Contains(string(b), "you are on Box") || strings.Contains(string(b), "secret") {
		t.Fatalf("written %q", b)
	}
	// server down: the saved copy is used, nothing is wiped
	body = ""
	os.Remove(f)
	c.SyncNote(context.Background(), data)
	if b, _ = os.ReadFile(f); !strings.Contains(string(b), "you are on Box") {
		t.Fatalf("cache not used: %q", b)
	}
	// off: nothing happens
	os.Remove(f)
	(&Config{Name: "Box"}).SyncNote(context.Background(), data)
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Fatal("off must not write")
	}
}

func TestCheckConfigSharedNote(t *testing.T) {
	if p := CheckConfig([]byte("shared_note: ftp://x\nshared_note_level: some\n")); len(p) != 2 {
		t.Fatalf("problems %v", p)
	}
	if p := CheckConfig([]byte("shared_note: http://192.168.1.10:30370/home-network.md\nshared_note_level: limited\n")); len(p) != 0 {
		t.Fatalf("problems %v", p)
	}
}

func TestConsoleGoblin(t *testing.T) {
	if g := consoleGoblin(`C:\AI\goblin\goblinw.exe`); g != `C:\AI\goblin\goblin.exe` {
		t.Fatal(g)
	}
	if g := consoleGoblin("/home/me/.local/bin/goblin"); g != "/home/me/.local/bin/goblin" {
		t.Fatal(g)
	}
}
