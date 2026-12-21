package core

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Shared note: one text for every agent on every computer (goblin.yaml shared_note = its http(s) address).
// Goblin fetches it at start and every NoteEvery, fills in {pc} and {goblin}, leaves out the
// <!-- full --> ... <!-- /full --> parts when shared_note_level is "limited", and writes it between
// NoteBegin and NoteEnd in each harness's global instructions file that exists (Pi, OpenCode, Claude, Codex).
// Text outside the markers is never changed; a harness folder that does not exist is never created.

const (
	NoteBegin = "<!-- goblin:home-network (written by Goblin from the shared note; change the shared note, not this part) -->"
	NoteEnd   = "<!-- /goblin:home-network -->"
	NoteEvery = 15 * time.Minute
	noteMax   = 64 << 10
)

var (
	fullRE    = regexp.MustCompile(`(?s)<!--\s*full\s*-->.*?<!--\s*/full\s*-->\n?`)
	commentRE = regexp.MustCompile(`(?s)<!--.*?-->\n?`)
	blankRE   = regexp.MustCompile(`\n{3,}`)
)

// RenderNote turns the fetched note into the text for this computer.
func RenderNote(text, level, pc, goblin string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if level == "limited" {
		text = fullRE.ReplaceAllString(text, "")
	}
	text = commentRE.ReplaceAllString(text, "") // editors' notes and the markers themselves
	text = strings.NewReplacer("{pc}", pc, "{goblin}", goblin).Replace(text)
	text = blankRE.ReplaceAllString(text, "\n\n")
	return strings.TrimSpace(text)
}

// MergeNote puts block between the markers in existing (replacing what was there), or at the top when the
// markers are missing. An empty block removes the marked part.
func MergeNote(existing, block string) string {
	nl := "\n"
	if strings.Contains(existing, "\r\n") {
		nl = "\r\n"
		existing = strings.ReplaceAll(existing, "\r\n", "\n")
	}
	part := ""
	if block != "" {
		part = NoteBegin + "\n" + block + "\n" + NoteEnd + "\n"
	}
	out, found := existing, false
	if b := strings.Index(existing, NoteBegin); b >= 0 {
		if e := strings.Index(existing[b:], NoteEnd); e >= 0 {
			rest := strings.TrimPrefix(existing[b+e+len(NoteEnd):], "\n")
			if part == "" {
				rest = strings.TrimPrefix(rest, "\n")
			}
			out, found = existing[:b]+part+rest, true
		}
	}
	if !found && part != "" {
		if strings.TrimSpace(existing) == "" {
			out = part
		} else {
			out = part + "\n" + existing
		}
	}
	if nl != "\n" {
		out = strings.ReplaceAll(out, "\n", nl)
	}
	return out
}

// NoteTargets lists the instruction files to keep up to date: file -> the folder that must already exist.
func NoteTargets(home, goos string) map[string]string {
	t := map[string]string{}
	add := func(dir, file string) { t[filepath.Join(dir, file)] = dir }
	add(filepath.Join(home, ".pi", "agent"), "AGENTS.md")
	if m, _ := filepath.Glob(filepath.Join(home, ".pi", "agent-*")); m != nil {
		for _, d := range m {
			add(d, "AGENTS.md")
		}
	}
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		add(d, "AGENTS.md")
	}
	if goos == "windows" {
		add(`C:\AI\pi-s\agent`, "AGENTS.md") // the Surface's Pi
	}
	add(filepath.Join(home, ".config", "opencode"), "AGENTS.md")
	add(filepath.Join(home, ".claude"), "CLAUDE.md")
	add(filepath.Join(home, ".codex"), "AGENTS.md")
	return t
}

// ApplyNote writes block into every target whose folder exists. It returns the files it changed.
func ApplyNote(targets map[string]string, block string) (changed []string, errs []error) {
	for file, dir := range targets {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		old, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
			continue
		}
		neu := MergeNote(string(old), block)
		if neu == string(old) {
			continue
		}
		mode := os.FileMode(0o644)
		if st, err := os.Stat(file); err == nil {
			mode = st.Mode().Perm()
			if !strings.Contains(string(old), NoteBegin) { // first time: keep the file as it was
				os.WriteFile(file+".before-goblin", old, mode)
			}
		}
		tmp := file + ".goblin-tmp"
		if err := os.WriteFile(tmp, []byte(neu), mode); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Rename(tmp, file); err != nil {
			os.Remove(tmp)
			errs = append(errs, err)
			continue
		}
		changed = append(changed, file)
	}
	return changed, errs
}

func fetchNote(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, noteMax+1))
	if err != nil {
		return "", err
	}
	if len(b) > noteMax || strings.ContainsRune(string(b), 0) {
		return "", fmt.Errorf("not a short text file")
	}
	return string(b), nil
}

// SyncNote fetches the note once (or uses the last good copy when the address can't be reached) and applies it.
func (c *Config) SyncNote(ctx context.Context, dataHome string) {
	l := c.Live()
	if l.SharedNote == "" {
		return
	}
	cache := filepath.Join(dataHome, "shared-note.md")
	text, err := fetchNote(ctx, l.SharedNote)
	if err != nil {
		b, cerr := os.ReadFile(cache)
		if cerr != nil {
			log.Printf("shared note: %s: %v (no saved copy yet)", l.SharedNote, err)
			return
		}
		text = string(b)
	} else if old, _ := os.ReadFile(cache); string(old) != text {
		os.WriteFile(cache, []byte(text), 0o644)
	}
	exe, _ := os.Executable()
	block := RenderNote(text, l.SharedNoteLevel, c.Name, consoleGoblin(exe))
	if block == "" {
		return // an empty note never wipes the files
	}
	home, _ := os.UserHomeDir()
	changed, errs := ApplyNote(NoteTargets(home, runtime.GOOS), block)
	if len(changed) > 0 {
		log.Printf("shared note (%s) written to %s", noteLevel(l.SharedNoteLevel), strings.Join(changed, ", "))
	}
	for _, e := range errs {
		log.Printf("shared note: %v", e)
	}
}

// consoleGoblin: on Windows the host runs as goblinw.exe (no console), which prints nothing in a terminal;
// agents must be told goblin.exe from the same folder.
func consoleGoblin(exe string) string {
	i := strings.LastIndexAny(exe, `/\\`) + 1
	if strings.EqualFold(exe[i:], "goblinw.exe") {
		return exe[:i] + "goblin.exe"
	}
	return exe
}

func noteLevel(s string) string {
	if s == "" {
		return "full"
	}
	return s
}

// RunNote keeps the shared note up to date until ctx ends; poke (may be nil) asks for a sync now (settings saved).
func (c *Config) RunNote(ctx context.Context, dataHome string, poke <-chan struct{}) {
	t := time.NewTicker(NoteEvery)
	defer t.Stop()
	for {
		c.SyncNote(ctx, dataHome)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-poke:
		}
	}
}
