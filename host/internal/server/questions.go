package server

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Questions (0.6.0, feature `questions`): an alert carries EVERY question of a harness's question dialog and every
// choice, and the app answers them all in one request. Before, only the first question reached the app, answering
// it pressed one key and closed the alert, and the harness sat waiting on question 2.
//
// Where the questions come from:
//   - Claude Code (AskUserQuestion) and Kilo (question tool): the hook carries them all.
//   - Pi (an extension's select dialog) and permission prompts: read off the chat's screen when the app asks
//     (GET /api/alerts/{id}).
//
// How answers become keys was measured on the real dialogs (2026-12-06, Claude Code 2.1.337, Kilo 7.8.27, Pi):
//   Claude Code: digit = pick (moves to the next question; a lone single-choice question submits at once).
//     "Type something" = digit n+1, then the text, then Enter. Multi-choice: digits toggle with the cursor staying on
//     row 1; Down x(n+1) reaches "Submit", Enter moves on (a typed extra: Down x n, text, Down, Enter). With several
//     questions or any multi-choice a review page follows: "1" = Submit answers.
//   Kilo: the same digits and typed answers; multi-choice: digits toggle, Tab moves on; with several questions (or a
//     multi-choice one) a review page follows: Enter submits.
//   Pi: no numbers: Down x(pick-1), Enter. An input dialog: the text, Enter.

// AskQuestion is one question of a dialog.
type AskQuestion struct {
	Header   string        `json:"header,omitempty"`
	Question string        `json:"question"`
	Options  []AlertOption `json:"options"`
	Multi    bool          `json:"multi,omitempty"`
	Other    bool          `json:"other,omitempty"` // a typed answer is possible
}

// QAnswer answers one question: the picked options (1-based) and/or a typed answer.
type QAnswer struct {
	Pick []int  `json:"pick,omitempty"`
	Text string `json:"text,omitempty"`
}

// Dialog styles: how a dialog on the screen is driven.
const (
	uiClaude = "claude-code"
	uiKilo   = "kilo"
	uiPi     = "pi"
	uiDigits = "digits" // a numbered menu read off the screen (permission prompts): press the number
	uiArrows = "arrows" // an arrow menu read off the screen (Pi): Down x(n-1), Enter
)

type keyStep struct {
	keys    []string
	literal string
}

func digit(n int) keyStep       { return keyStep{literal: strconv.Itoa(n)} }
func press(k ...string) keyStep { return keyStep{keys: k} }
func repeat(k string, n int) keyStep {
	ks := make([]string, 0, n)
	for i := 0; i < n; i++ {
		ks = append(ks, k)
	}
	return keyStep{keys: ks}
}

// answerSteps turns the app's answers into the keys for the dialog on screen.
func answerSteps(ui string, qs []AskQuestion, ans []QAnswer) ([]keyStep, error) {
	if len(qs) == 0 {
		return nil, errors.New("no questions to answer")
	}
	if len(ans) != len(qs) {
		return nil, fmt.Errorf("%d answers for %d questions", len(ans), len(qs))
	}
	multi := false
	for i, q := range qs {
		a := ans[i]
		a.Text = strings.TrimSpace(strings.ReplaceAll(a.Text, "\n", " "))
		ans[i] = a
		if len(a.Pick) == 0 && a.Text == "" {
			return nil, fmt.Errorf("question %d has no answer", i+1)
		}
		if !q.Multi && len(a.Pick) > 1 {
			return nil, fmt.Errorf("question %d takes one answer", i+1)
		}
		if !q.Multi && len(a.Pick) == 1 && a.Text != "" {
			return nil, fmt.Errorf("question %d: pick an option or type an answer, not both", i+1)
		}
		if a.Text != "" && !q.Other {
			return nil, fmt.Errorf("question %d takes no typed answer", i+1)
		}
		for _, p := range a.Pick {
			if p < 1 || p > len(q.Options) {
				return nil, fmt.Errorf("question %d has no option %d", i+1, p)
			}
		}
		multi = multi || q.Multi
	}
	var st []keyStep
	switch ui {
	case uiClaude, uiKilo:
		for i, q := range qs {
			a, n := ans[i], len(q.Options)
			if !q.Multi {
				if a.Text != "" {
					st = append(st, digit(n+1), keyStep{literal: a.Text}, press("Enter"))
				} else {
					st = append(st, digit(a.Pick[0]))
				}
				continue
			}
			for _, p := range a.Pick {
				st = append(st, digit(p))
			}
			if ui == uiKilo {
				st = append(st, press("Tab"))
			} else if a.Text != "" {
				st = append(st, repeat("Down", n), keyStep{literal: a.Text}, press("Down"), press("Enter"))
			} else {
				st = append(st, repeat("Down", n+1), press("Enter"))
			}
		}
		if ui == uiClaude && (len(qs) > 1 || multi) {
			st = append(st, digit(1)) // review page: "1. Submit answers"
		}
		if ui == uiKilo && (len(qs) > 1 || multi) {
			st = append(st, press("Enter")) // review page: enter submits
		}
	case uiDigits:
		if len(qs) != 1 || qs[0].Multi || len(ans[0].Pick) != 1 {
			return nil, errors.New("this prompt takes one choice")
		}
		st = append(st, digit(ans[0].Pick[0]))
	case uiArrows, uiPi:
		if len(qs) != 1 || qs[0].Multi {
			return nil, errors.New("this prompt takes one answer")
		}
		if a := ans[0]; a.Text != "" {
			st = append(st, keyStep{literal: a.Text}, press("Enter"))
		} else {
			st = append(st, repeat("Down", a.Pick[0]-1), press("Enter"))
		}
	default:
		return nil, fmt.Errorf("can't answer a %q dialog", ui)
	}
	return st, nil
}

// answerSummary: what the alert history shows as the answer ("Green · Small · Cheese, Onion").
func answerSummary(qs []AskQuestion, ans []QAnswer) string {
	parts := make([]string, 0, len(ans))
	for i, a := range ans {
		var got []string
		for _, p := range a.Pick {
			if i < len(qs) && p >= 1 && p <= len(qs[i].Options) {
				got = append(got, qs[i].Options[p-1].Label)
			}
		}
		if a.Text != "" {
			got = append(got, a.Text)
		}
		parts = append(parts, strings.Join(got, ", "))
	}
	return clip(strings.Join(parts, " · "), 200)
}

// sendSteps presses the keys one step at a time: the dialogs redraw between keys and drop keys that come too fast.
func (s *Server) sendSteps(pane string, st []keyStep) error {
	for i, x := range st {
		if i > 0 {
			time.Sleep(180 * time.Millisecond)
		}
		if err := s.term.SendKeys(pane, x.keys, x.literal); err != nil {
			return err
		}
	}
	return nil
}

// ---- reading a dialog off the screen

var (
	numberedRe = regexp.MustCompile(`^\s*(?:[❯›>→▶]\s*)?(\d{1,2})\.\s+(.+?)\s*$`)
	borderRe   = regexp.MustCompile(`^[\s─━═┃│╹▀▔-]*$`)
)

// screenLines: the visible screen with trailing blank lines dropped.
func screenLines(text string) []string {
	ls := strings.Split(strings.ReplaceAll(text, "\r", ""), "\n")
	for len(ls) > 0 && strings.TrimSpace(ls[len(ls)-1]) == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}

// numberedMenu finds the last numbered menu on the screen (1. .. 2. ..): a permission prompt's real choices
// ("1. Yes", "2. Yes, and don't ask again for ...", "3. No, and tell Claude ..."). Lines between items (descriptions,
// wrapped text) are skipped; the numbers must run 1, 2, 3 ... with no gap.
func numberedMenu(ls []string) []AlertOption {
	start := len(ls) - 30
	if start < 0 {
		start = 0
	}
	var best, cur []AlertOption
	for _, l := range ls[start:] {
		m := numberedRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		label := strings.TrimSpace(m[2])
		switch {
		case n == 1:
			cur = []AlertOption{{Key: "1", Label: label}}
		case n == len(cur)+1:
			cur = append(cur, AlertOption{Key: m[1], Label: label})
		default:
			cur = nil
		}
		if len(cur) >= 2 {
			best = append([]AlertOption{}, cur...)
		}
	}
	return best
}

// piSelect reads Pi's select dialog: the title, a blank line, the options ("→ " marks the current one), a blank line
// and the "↑↓ navigate" hint, all between two border lines.
func piSelect(ls []string) (AskQuestion, bool) {
	hint := -1
	for i := len(ls) - 1; i >= 0 && i >= len(ls)-40; i-- {
		if strings.Contains(ls[i], "↑↓") && strings.Contains(ls[i], "navigate") {
			hint = i
			break
		}
	}
	if hint < 0 {
		return AskQuestion{}, false
	}
	i := hint - 1
	for i >= 0 && strings.TrimSpace(ls[i]) == "" {
		i--
	}
	var opts []string
	for ; i >= 0 && strings.TrimSpace(ls[i]) != "" && !borderRe.MatchString(ls[i]); i-- {
		t := strings.TrimSpace(ls[i])
		t = strings.TrimSpace(strings.TrimPrefix(t, "→"))
		opts = append([]string{t}, opts...)
	}
	if len(opts) == 0 {
		return AskQuestion{}, false
	}
	var title []string
	for i >= 0 && strings.TrimSpace(ls[i]) == "" {
		i--
	}
	for ; i >= 0 && strings.TrimSpace(ls[i]) != "" && !borderRe.MatchString(ls[i]); i-- {
		title = append([]string{strings.TrimSpace(ls[i])}, title...)
	}
	q := AskQuestion{Question: strings.Join(title, " ")}
	for n, o := range opts {
		q.Options = append(q.Options, AlertOption{Key: strconv.Itoa(n + 1), Label: o})
	}
	return q, true
}

// fromScreen fills in an open alert's questions from the chat's screen when the hook could not send them: a
// permission prompt (numbered menu, or Pi's arrow menu) or a Pi dialog. It sets the dialog style it found in a.UI.
func (s *Server) fromScreen(a *Alert) {
	if a == nil || a.State != "open" || (a.Type != "permission" && a.Type != "question") {
		return
	}
	if a.Type == "question" && a.UI != uiPi && len(a.Questions) > 0 {
		return // the hook sent them all
	}
	text, err := s.term.Capture(a.Pane, 0)
	if err != nil {
		return
	}
	ls := screenLines(text)
	ask := a.Body
	if ask == "" {
		ask = a.Title
	}
	if q, ok := piSelect(ls); ok {
		if q.Question == "" {
			q.Question = ask
		}
		a.Questions, a.UI = []AskQuestion{q}, uiArrows
		a.ScreenOptions = q.Options
		return
	}
	if a.UI == uiPi && a.Type == "question" { // Pi input dialog: typed answer only
		a.Questions = []AskQuestion{{Question: ask, Options: []AlertOption{}, Other: true}}
		return
	}
	// numbered menus only for Claude Code: elsewhere a numbered list in the chat text could pass for one
	if a.UI != uiClaude {
		return
	}
	if opts := numberedMenu(ls); len(opts) >= 2 {
		a.Questions, a.UI = []AskQuestion{{Question: ask, Options: opts}}, uiDigits
		a.ScreenOptions = opts
	}
}
