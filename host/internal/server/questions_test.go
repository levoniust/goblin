package server

import (
	"reflect"
	"strings"
	"testing"

	"github.com/levoniust/goblin/host/internal/term"
)

func flat(st []keyStep) []string {
	var out []string
	for _, s := range st {
		if s.literal != "" {
			out = append(out, "'"+s.literal+"'")
		}
		out = append(out, s.keys...)
	}
	return out
}

func opts(labels ...string) []AlertOption {
	var o []AlertOption
	for i, l := range labels {
		o = append(o, AlertOption{Key: string(rune('1' + i)), Label: l})
	}
	return o
}

// The key sequences measured on the real dialogs (2026-12-06), see questions.go.
func TestAnswerStepsClaude(t *testing.T) {
	qs := []AskQuestion{
		{Question: "Pick a color", Options: opts("Red", "Green", "Blue", "Yellow"), Other: true},
		{Question: "Pick a size", Options: opts("Small", "Large"), Other: true},
		{Question: "Which extras?", Options: opts("Cheese", "Bacon", "Onion"), Multi: true, Other: true},
	}
	st, err := answerSteps(uiClaude, qs, []QAnswer{{Pick: []int{2}}, {Text: "Medium"}, {Pick: []int{1, 3}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"'2'", "'3'", "'Medium'", "Enter", "'1'", "'3'", "Down", "Down", "Down", "Down", "Enter", "'1'"}
	if got := flat(st); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	// a typed extra in a multi-choice question: Down to "Type something", text, Down to Submit, Enter
	st, _ = answerSteps(uiClaude, qs[2:], []QAnswer{{Pick: []int{2}, Text: "Hamster"}})
	want = []string{"'2'", "Down", "Down", "Down", "'Hamster'", "Down", "Enter", "'1'"}
	if got := flat(st); !reflect.DeepEqual(got, want) {
		t.Fatalf("multi+text got %v", got)
	}
	// a lone single-choice question submits at once: no review page
	st, _ = answerSteps(uiClaude, qs[:1], []QAnswer{{Pick: []int{4}}})
	if got := flat(st); !reflect.DeepEqual(got, []string{"'4'"}) {
		t.Fatalf("single got %v", got)
	}
}

func TestAnswerStepsKilo(t *testing.T) {
	qs := []AskQuestion{
		{Question: "Pick a name", Options: opts("Rex", "Max"), Other: true},
		{Question: "Which extras?", Options: opts("Cheese", "Bacon", "Onion"), Multi: true},
	}
	st, err := answerSteps(uiKilo, qs, []QAnswer{{Text: "Bruno"}, {Pick: []int{1, 3}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"'3'", "'Bruno'", "Enter", "'1'", "'3'", "Tab", "Enter"}
	if got := flat(st); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	st, _ = answerSteps(uiKilo, qs[:1], []QAnswer{{Pick: []int{2}}})
	if got := flat(st); !reflect.DeepEqual(got, []string{"'2'"}) {
		t.Fatalf("single got %v", got)
	}
	if _, err := answerSteps(uiKilo, qs, []QAnswer{{Pick: []int{1}}, {Pick: []int{1}, Text: "x"}}); err == nil {
		t.Fatal("kilo multi-choice took a typed answer")
	}
}

func TestAnswerStepsChecks(t *testing.T) {
	qs := []AskQuestion{{Question: "q", Options: opts("A", "B"), Other: true}}
	bad := [][]QAnswer{
		{},                               // no answer
		{{}},                             // empty answer
		{{Pick: []int{3}}},               // no such option
		{{Pick: []int{1, 2}}},            // two picks on a single choice
		{{Pick: []int{1}, Text: "both"}}, // pick and text
	}
	for _, a := range bad {
		if _, err := answerSteps(uiClaude, qs, a); err == nil {
			t.Errorf("%+v was accepted", a)
		}
	}
	if _, err := answerSteps("", qs, []QAnswer{{Pick: []int{1}}}); err == nil {
		t.Error("unknown dialog style accepted")
	}
	st, _ := answerSteps(uiArrows, qs, []QAnswer{{Pick: []int{2}}})
	if got := flat(st); !reflect.DeepEqual(got, []string{"Down", "Enter"}) {
		t.Fatalf("arrows got %v", got)
	}
	st, _ = answerSteps(uiPi, []AskQuestion{{Question: "Name?", Other: true}}, []QAnswer{{Text: "Bruno"}})
	if got := flat(st); !reflect.DeepEqual(got, []string{"'Bruno'", "Enter"}) {
		t.Fatalf("pi input got %v", got)
	}
	if s := answerSummary([]AskQuestion{qs[0], {Options: opts("X", "Y", "Z"), Multi: true}},
		[]QAnswer{{Pick: []int{2}}, {Pick: []int{1, 3}, Text: "W"}}); s != "B · X, Z, W" {
		t.Fatalf("summary %q", s)
	}
}

// A Claude Code permission prompt as it looks on screen.
func TestNumberedMenu(t *testing.T) {
	screen := `● I'll list the files.
  1. first point of an earlier answer
  2. second point

 Bash command
   rm -rf build
 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and don't ask again for rm commands in /home/user/x
   3. No, and tell Claude what to do differently (esc)

 Esc to cancel`
	got := numberedMenu(screenLines(screen))
	if len(got) != 3 || got[0].Label != "Yes" || got[2].Key != "3" || !strings.HasPrefix(got[1].Label, "Yes, and don't") {
		t.Fatalf("%+v", got)
	}
	if numberedMenu(screenLines("nothing here\n 1. only one")) != nil {
		t.Fatal("a single item is no menu")
	}
}

// Pi's select dialog (ExtensionSelectorComponent): no numbers, "→" marks the current option.
func TestPiSelect(t *testing.T) {
	screen := `some chat text
────────────────────────────────────────

 Deploy to which computer?

 → Desktop
   Laptop
   Tablet

 ↑↓ navigate  enter select  esc cancel

────────────────────────────────────────
`
	q, ok := piSelect(screenLines(screen))
	if !ok || q.Question != "Deploy to which computer?" || len(q.Options) != 3 || q.Options[0].Label != "Desktop" ||
		q.Options[2].Label != "Tablet" {
		t.Fatalf("%v %+v", ok, q)
	}
	if _, ok := piSelect(screenLines("just a chat\n> prompt")); ok {
		t.Fatal("found a dialog in plain text")
	}
}

// Claude Code's "waiting for your input" reminder must not close an open question (0.6.0).
func TestIdleReminderKeepsQuestion(t *testing.T) {
	a := newAlertStore(t.TempDir())
	q, _ := a.apply(HookEvent{Chat: "%1", Event: "question", Questions: []AskQuestion{{Question: "x", Options: opts("A", "B")}}, UI: uiClaude}, term.Window{}, "h")
	if q == nil || len(q.Questions) != 1 || q.UI != uiClaude {
		t.Fatalf("%+v", q)
	}
	if al, changed := a.apply(HookEvent{Chat: "%1", Event: "done", Title: "Waiting for you", Idle: true}, term.Window{}, "h"); al != nil || changed {
		t.Fatal("the reminder made an alert")
	}
	if _, _, p := a.view("%1"); p == nil || p.ID != q.ID || p.State != "open" {
		t.Fatalf("question no longer open: %+v", p)
	}
	// a real finish still closes it
	a.apply(HookEvent{Chat: "%1", Event: "done", Title: "Finished"}, term.Window{}, "h")
	if got := a.get(q.ID); got.State != "closed" {
		t.Fatalf("state %s", got.State)
	}
}

// The question from PreToolUse stays the one open alert when PermissionRequest and the Notification reminder follow.
func TestQuestionSurvivesFollowUps(t *testing.T) {
	a := newAlertStore(t.TempDir())
	qs := []AskQuestion{{Question: "x", Options: opts("A", "B")}, {Question: "y", Options: opts("C", "D")}}
	q, _ := a.apply(HookEvent{Chat: "%2", Event: "question", Questions: qs, UI: uiClaude}, term.Window{}, "h")
	if al, _ := a.apply(HookEvent{Chat: "%2", Event: "question", Questions: qs, UI: uiClaude}, term.Window{}, "h"); al != nil {
		t.Fatal("PermissionRequest made a second alert")
	}
	if al, _ := a.apply(HookEvent{Chat: "%2", Event: "permission", Title: "Needs permission", Idle: true}, term.Window{}, "h"); al != nil {
		t.Fatal("the reminder replaced the question")
	}
	if _, _, p := a.view("%2"); p == nil || p.ID != q.ID || len(p.Questions) != 2 {
		t.Fatalf("%+v", p)
	}
}
