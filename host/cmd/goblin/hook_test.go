package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClaudeEvent(t *testing.T) {
	cases := []struct {
		in    map[string]any
		event string
	}{
		{map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "hi"}, "working"},
		{map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash"}, "working"},
		{map[string]any{"hook_event_name": "PermissionRequest", "tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}}, "permission"},
		{map[string]any{"hook_event_name": "Notification", "message": "Claude needs your permission to use Bash"}, "permission"},
		{map[string]any{"hook_event_name": "Notification", "message": "Claude is waiting for your input"}, "done"},
		{map[string]any{"hook_event_name": "Notification", "message": "something else"}, ""},
		{map[string]any{"hook_event_name": "Stop", "last_assistant_message": "Done."}, "done"},
		{map[string]any{"hook_event_name": "SessionEnd"}, "ended"},
		{map[string]any{"hook_event_name": "SubagentStop"}, ""},
	}
	for _, c := range cases {
		if e := claudeEvent(c.in); e.Event != c.event {
			t.Errorf("%v -> %q, want %q", c.in["hook_event_name"], e.Event, c.event)
		}
	}
	p := claudeEvent(map[string]any{"hook_event_name": "PermissionRequest", "tool_name": "Bash", "tool_input": map[string]any{"command": "rm x"}})
	if p.Title != "Allow Bash?" || p.Detail != "rm x" {
		t.Fatalf("permission: %+v", p)
	}
	q := claudeEvent(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "AskUserQuestion", "tool_input": map[string]any{
		"questions": []any{map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "A"}, map[string]any{"label": "B", "description": "bee"}}}}}})
	if q.Event != "question" || q.Detail != "Which?" || len(q.Options) != 2 || q.Options[1].Key != "2" || q.Options[1].Detail != "bee" {
		t.Fatalf("question: %+v", q)
	}
}

func TestLastAssistantText(t *testing.T) {
	f := filepath.Join(t.TempDir(), "t.jsonl")
	os.WriteFile(f, []byte(`{"type":"user","message":{"content":"hi"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"first"}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash"}]}}
{"type":"assistant","message":{"content":[{"type":"text","text":"All done."}]}}
{"type":"user","message":{"content":[{"type":"tool_result"}]}}
`), 0o600)
	if got := lastAssistantText(f); got != "All done." {
		t.Fatalf("got %q", got)
	}
	if lastAssistantText(filepath.Join(t.TempDir(), "none")) != "" {
		t.Fatal("missing file")
	}
}

func TestAncestors(t *testing.T) {
	a := ancestors()
	if len(a) < 2 || a[0] != os.Getpid() || a[1] != os.Getppid() {
		t.Fatalf("ancestors %v (pid %d ppid %d)", a, os.Getpid(), os.Getppid())
	}
}

// 0.5.0: Claude Code's StopFailure (the turn ended on an API error) becomes "failed" with the error type and text.
func TestClaudeStopFailure(t *testing.T) {
	e := claudeEvent(map[string]any{"hook_event_name": "StopFailure", "error": "rate_limit",
		"last_assistant_message": "You've hit your 5-hour limit · resets 3pm (Europe/Berlin)"})
	if e.Event != "failed" || e.Error != "rate_limit" || !strings.Contains(e.Detail, "5-hour limit") {
		t.Fatalf("%+v", e)
	}
	e = claudeEvent(map[string]any{"hook_event_name": "StopFailure", "error": "billing_error", "error_details": "payment is past due"})
	if e.Event != "failed" || e.Detail != "payment is past due" {
		t.Fatalf("details as text: %+v", e)
	}
}

// 0.6.0: every question reaches the app (before: only the first), with multi-choice from Claude Code or Kilo.
func TestAskEventAllQuestions(t *testing.T) {
	e := askEvent(map[string]any{"questions": []any{
		map[string]any{"header": "Color", "question": "Pick a color", "options": []any{map[string]any{"label": "Red"}, map[string]any{"label": "Green"}}},
		map[string]any{"header": "Extras", "question": "Which extras?", "multiSelect": true, "options": []any{map[string]any{"label": "Cheese", "description": "yum"}}},
		map[string]any{"question": "Kilo style", "multiple": true, "options": []any{}},
	}})
	if len(e.Questions) != 3 || e.Title != "Has 3 questions" || e.Detail != "Pick a color" || len(e.Options) != 2 {
		t.Fatalf("%+v", e)
	}
	if e.Questions[0].Multi || !e.Questions[1].Multi || !e.Questions[2].Multi || e.Questions[1].Options[0].Detail != "yum" ||
		e.Questions[1].Header != "Extras" || !e.Questions[0].Other {
		t.Fatalf("%+v", e.Questions)
	}
	if one := askEvent(map[string]any{"questions": []any{map[string]any{"question": "Only"}}}); one.Title != "Has a question" {
		t.Fatalf("%+v", one)
	}
	n := claudeEvent(map[string]any{"hook_event_name": "Notification", "message": "Claude is waiting for your input"})
	if n.Event != "done" || !n.Idle {
		t.Fatalf("reminder %+v", n)
	}
}

// Claude Code sends PreToolUse AND PermissionRequest for its question tool: both are the same question (0.6.0), and
// its permission reminder (Notification) never replaces an open prompt.
func TestAskUserQuestionPermissionIsTheQuestion(t *testing.T) {
	ti := map[string]any{"questions": []any{map[string]any{"question": "Q1", "options": []any{map[string]any{"label": "A"}}},
		map[string]any{"question": "Q2", "options": []any{}}}}
	p := claudeEvent(map[string]any{"hook_event_name": "PermissionRequest", "tool_name": "AskUserQuestion", "tool_input": ti})
	if p.Event != "question" || len(p.Questions) != 2 {
		t.Fatalf("%+v", p)
	}
	if b := claudeEvent(map[string]any{"hook_event_name": "PermissionRequest", "tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}}); b.Event != "permission" || b.Idle {
		t.Fatalf("%+v", b)
	}
	n := claudeEvent(map[string]any{"hook_event_name": "Notification", "message": "Claude needs your permission to use AskUserQuestion"})
	if n.Event != "permission" || !n.Idle {
		t.Fatalf("%+v", n)
	}
}
