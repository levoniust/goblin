package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/server"
)

// goblin hook: harnesses report what a chat is doing (2026-11-15/16: notifications + working/idle status).
//
//	goblin hook claude                     Claude Code hook (all events): reads the hook JSON on stdin
//	goblin hook <harness> <event> [text]   anything else (Pi, Kilo, scripts): event = working | permission |
//	                                       question | done | ended, text = what to show
//
// It only acts inside a Goblin chat (GOBLIN_KIND set; the chat is GOBLIN_CHAT or tmux's TMUX_PANE), sends one small
// request to this computer's Goblin and always exits 0 quickly, printing nothing. Exception (0.5.0): a Claude Code
// session outside Goblin still reports how its turns end (finished / API error), because the Claude account it uses
// is the same one Goblin's Claude chats use (usage limits, login, payment).
func cmdHook(home string, args []string) {
	defer func() { recover() }()
	kind, chat := os.Getenv("GOBLIN_KIND"), os.Getenv("GOBLIN_CHAT")
	if chat == "" {
		chat = os.Getenv("TMUX_PANE")
	}
	if len(args) == 0 {
		return
	}
	var e server.HookEvent
	if args[0] == "claude" {
		var in map[string]any
		json.NewDecoder(io.LimitReader(os.Stdin, 4<<20)).Decode(&in)
		if kind == "" && str(in, "hook_event_name") == "Stop" {
			e = server.HookEvent{Event: "done"} // outside Goblin: only "the account works"; no transcript reading
		} else {
			e = claudeEvent(in)
		}
		// 0.6.0: the Kilo and Pi plugins send Claude-shaped events and say which program they are
		e.UI = "claude-code"
		if ui := str(in, "goblin_ui"); ui != "" {
			e.UI = ui
		}
		for i := range e.Questions {
			if e.UI == "kilo" && e.Questions[i].Multi {
				e.Questions[i].Other = false // Kilo's typed extra in a multi-choice question: not driven by keys yet
			}
		}
		if kind == "" && e.Event != "failed" && e.Event != "done" {
			return
		}
	} else if len(args) > 1 {
		if kind == "" {
			return
		}
		e = server.HookEvent{Event: args[1], Detail: strings.Join(args[2:], " "), UI: args[0]}
	}
	if e.Event == "" {
		return
	}
	if kind == "" {
		chat = "" // not a Goblin chat: TMUX_PANE (if any) belongs to another tmux server
	}
	e.Chat, e.Kind, e.Harness = chat, kind, args[0]
	if chat == "" { // the host finds the chat by its process (a chat started before GOBLIN_CHAT existed)
		e.PIDs = ancestors()
	}
	cfg, err := core.LoadConfig(home)
	if err != nil {
		return
	}
	tok, err := os.ReadFile(server.UITokenPath(home))
	if err != nil {
		return
	}
	b, _ := json.Marshal(e)
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/hook", cfg.UIPort), bytes.NewReader(b))
	req.Header.Set("X-Goblin-Hook", strings.TrimSpace(string(tok)))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil {
		resp.Body.Close()
	}
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

// claudeEvent maps a Claude Code hook to a Goblin event.
func claudeEvent(in map[string]any) server.HookEvent {
	tool := str(in, "tool_name")
	ti, _ := in["tool_input"].(map[string]any)
	switch str(in, "hook_event_name") {
	case "UserPromptSubmit":
		return server.HookEvent{Event: "working", Detail: "You: " + str(in, "prompt")}
	case "PreToolUse":
		if tool == "AskUserQuestion" {
			return askEvent(ti)
		}
		return server.HookEvent{Event: "working"}
	case "PostToolUse":
		return server.HookEvent{Event: "working"}
	case "PermissionRequest":
		// Claude Code asks permission for its own question tool right after PreToolUse: the same question (0.6.0;
		// before, this replaced the question with an "Allow AskUserQuestion?" prompt and a guessed Yes / No)
		if tool == "AskUserQuestion" {
			return askEvent(ti)
		}
		return server.HookEvent{Event: "permission", Title: "Allow " + tool + "?", Detail: toolSummary(ti)}
	case "Notification":
		msg := str(in, "message")
		switch {
		case strings.Contains(strings.ToLower(msg), "permission"):
			// a reminder of the prompt already shown (PermissionRequest / AskUserQuestion): it must not replace it
			return server.HookEvent{Event: "permission", Title: "Needs permission", Detail: msg, Idle: true}
		case strings.Contains(strings.ToLower(msg), "waiting for your input"):
			// a reminder: while a question or permission prompt is open it must not close it (0.6.0)
			return server.HookEvent{Event: "done", Title: "Waiting for you", Detail: msg, Idle: true}
		}
	case "Stop":
		last := str(in, "last_assistant_message")
		if last == "" {
			last = lastAssistantText(str(in, "transcript_path"))
		}
		return server.HookEvent{Event: "done", Title: "Finished", Detail: last}
	case "StopFailure": // 0.5.0: the turn ended on an API error (usage limit, login, payment, overload, ...)
		text := str(in, "last_assistant_message")
		if text == "" {
			text = fmt.Sprint(in["error_details"])
		}
		if text == "" || text == "<nil>" {
			text = lastAssistantText(str(in, "transcript_path"))
		}
		return server.HookEvent{Event: "failed", Error: str(in, "error"), Detail: text}
	case "SessionEnd":
		return server.HookEvent{Event: "ended"}
	}
	return server.HookEvent{}
}

// askEvent: a question dialog with ALL its questions (0.6.0; before, only the first one reached the app). Options,
// Detail and Title stay filled from the first question for apps older than Switchboard 2.0.9.
func askEvent(ti map[string]any) server.HookEvent {
	e := server.HookEvent{Event: "question", Title: "Has a question"}
	qs, _ := ti["questions"].([]any)
	for _, x := range qs {
		q, _ := x.(map[string]any)
		if q == nil {
			continue
		}
		multi, _ := q["multiSelect"].(bool)
		if m, ok := q["multiple"].(bool); ok { // Kilo's name for it
			multi = m
		}
		item := server.AskQuestion{Header: str(q, "header"), Question: str(q, "question"), Multi: multi, Other: true,
			Options: []server.AlertOption{}}
		opts, _ := q["options"].([]any)
		for i, o := range opts {
			om, _ := o.(map[string]any)
			item.Options = append(item.Options, server.AlertOption{Key: fmt.Sprint(i + 1), Label: str(om, "label"),
				Detail: str(om, "description")})
		}
		e.Questions = append(e.Questions, item)
	}
	if len(e.Questions) == 0 {
		return e
	}
	e.Detail, e.Options = e.Questions[0].Question, e.Questions[0].Options
	if len(e.Questions) > 1 {
		e.Title = fmt.Sprintf("Has %d questions", len(e.Questions))
	}
	return e
}

func toolSummary(ti map[string]any) string {
	for _, k := range []string{"command", "file_path", "url", "pattern", "path", "description"} {
		if s := str(ti, k); s != "" {
			return s
		}
	}
	b, _ := json.Marshal(ti)
	return string(b)
}

// lastAssistantText: the last text Claude wrote, from the end of the session transcript (JSON lines).
func lastAssistantText(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 512<<10 {
		f.Seek(st.Size()-512<<10, io.SeekStart)
	}
	last := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		var l struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type, Text string
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.Type != "assistant" {
			continue
		}
		for _, c := range l.Message.Content {
			if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
				last = c.Text
			}
		}
	}
	return last
}
