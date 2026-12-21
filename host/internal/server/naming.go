package server

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

// Chats name themselves (0.8.0), so a list full of "claude" and "pi" can be told apart. Two sources,
// neither costs a model call:
//  1. the title the program gives its terminal: Claude Code, OpenCode and Kilo name their conversations there;
//  2. for the others (Pi), or until there is a title: the first words of the first message (from the hooks).
// The Overlord is named after its job: the goal on its board, and until there is one its first message.
// A name a person (or the Overlord, for a worker) chose is never touched. Renaming a chat to "" makes it name itself.

const autoNameMax = 38 // bytes; core.CleanName cuts at 40

// autoNamed: this chat may be named by Goblin.
func autoNamed(m Meta, l core.Launcher, window string) bool {
	if m.Kind == "" || m.Kind == "shell" || m.Named {
		return false
	}
	return m.Auto || window == l.Name || l.Orchestrator && (window == "Goblin" || window == "Overlord") // names the apps give it
}

// goalName: the first part of a job's goal, as short as it still makes sense ("Four small tools, each with ..." -> "Four small tools").
func goalName(goal string) string {
	goal = strings.TrimSpace(goal)
	for i, r := range goal {
		next := goal[i+utf8.RuneLen(r):]
		if strings.ContainsRune(",;:(", r) || r == '.' && (next == "" || next[0] == ' ') {
			if len(strings.Fields(goal[:i])) >= 3 {
				goal = goal[:i]
				break
			}
		}
	}
	return shortName(goal)
}

// jobName: what the Overlord in this chat is working on ("" = no job yet).
func (s *Server) jobName(pane string) string {
	if s.boards == nil {
		return ""
	}
	s.boards.mu.Lock()
	defer s.boards.mu.Unlock()
	if x, ok := s.boards.byPn[pane]; ok {
		return goalName(x.Goal)
	}
	return ""
}

// titleName: the conversation's name in a terminal title, "" when the title says nothing about it.
func titleName(title, cwd string, l core.Launcher) string {
	t := strings.TrimLeftFunc(strings.TrimSpace(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '/' && r != '~' && r != '.'
	})
	if t == "" || strings.HasPrefix(strings.TrimSpace(title), "π") { // Pi: "π - folder"
		return ""
	}
	for _, p := range []string{"OC | ", "OpenCode | ", "Kilo | ", "Kilo Code | ", "KiloCode | ", "Claude Code | ", "Claude Code - "} {
		if len(t) > len(p) && strings.EqualFold(t[:len(p)], p) {
			t = strings.TrimSpace(t[len(p):])
		}
	}
	low := strings.ToLower(t)
	base := strings.ToLower(filepath.Base(cwd))
	for _, x := range []string{"claude", "claude code", "opencode", "oc", "kilo", "kilo code", "kilocode", "pi", "new session", "new chat", "untitled", base,
		strings.ToLower(l.Name), strings.ToLower(l.Label), strings.ToLower(l.Kind), strings.ToLower(l.Command)} {
		if low == x {
			return ""
		}
	}
	// a computer name, a program or a path is not a conversation; titles have at least two words
	if !strings.Contains(t, " ") || strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~") || strings.Contains(t, `:\`) ||
		strings.Contains(low, ".exe") || strings.HasPrefix(low, "new session - ") || strings.HasPrefix(low, "npm ") || strings.HasPrefix(low, "node ") {
		return ""
	}
	return shortName(t)
}

// promptName: a name from a first message: "can you please fix the failing tests in x" -> "Fix the failing tests in x".
func promptName(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" || strings.ContainsRune("/!<[#{", rune(msg[0])) { // commands, pasted blocks
		return ""
	}
	line, _, _ := strings.Cut(msg, "\n")
	w := strings.Fields(line)
	filler := map[string]bool{"please": true, "pls": true, "hey": true, "hi": true, "hello": true, "ok": true, "okay": true, "can": true, "could": true,
		"would": true, "will": true, "you": true, "we": true, "i": true, "want": true, "need": true, "to": true, "lets": true, "let's": true, "now": true, "so": true, "tell": true, "me": true}
	for len(w) > 2 && filler[strings.ToLower(strings.Trim(w[0], ",.!:"))] {
		w = w[1:]
	}
	if len(w) < 2 {
		return ""
	}
	return shortName(strings.Join(w, " "))
}

// shortName cuts at a word and starts with a capital letter.
func shortName(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r == '|' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
	if len(s) > autoNameMax {
		cut := autoNameMax
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if i := strings.LastIndexByte(s[:cut+1], ' '); i > 12 {
			cut = i
		}
		s = s[:cut]
	}
	s = strings.TrimRight(s, " .,:;!?-")
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// nameFromPrompt remembers the first message that says something, as the name until there is a better one.
func (s *Server) nameFromPrompt(pane, msg string) {
	n := promptName(msg)
	if n == "" {
		return
	}
	s.meta.mu.Lock()
	defer s.meta.mu.Unlock()
	if m, ok := s.meta.Live[pane]; ok && m.First == "" {
		m.First = n
		s.meta.Live[pane] = m
		s.meta.save()
	}
}

// nameChats renames the chats that name themselves. seen = the names wanted at the last look: a title counts once it
// stayed the same for two looks (programs write working notes there too). Returns true when a name changed.
func (s *Server) nameChats(ws []term.Window, seen map[string]string) bool {
	changed := false
	for _, w := range ws {
		s.meta.mu.Lock()
		m, ok := s.meta.Live[w.Pane]
		s.meta.mu.Unlock()
		if !ok {
			continue
		}
		l, _ := s.launcher(m.Kind)
		if !autoNamed(m, l, w.Name) {
			delete(seen, w.Pane)
			continue
		}
		var want string
		if l.Orchestrator {
			want = s.jobName(w.Pane)
		} else {
			want = titleName(w.Title, w.Cwd, l)
		}
		if want == "" && !m.Titled {
			want = m.First
		}
		if want == "" || want == w.Name {
			continue
		}
		if seen[w.Pane] != want {
			seen[w.Pane] = want
			continue
		}
		if s.term.Rename(w.ID, want) != nil {
			continue
		}
		s.meta.mu.Lock()
		if m, ok = s.meta.Live[w.Pane]; ok {
			m.Auto, m.Name, m.Titled = true, want, m.Titled || want != m.First
			s.meta.Live[w.Pane] = m
			s.meta.save()
		}
		s.meta.mu.Unlock()
		changed = true
	}
	return changed
}
