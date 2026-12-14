package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Board commands (orchestrator v2): the chat this agent runs in publishes a simple progress board
// that Switchboard shows as its default screen: steps (progress %), short updates, questions with option buttons and
// a note. They act on the agent's own chat on its own computer.
//   plan GOAL -- STEP...         set the goal and steps (re-planning keeps finished steps)
//                                a step may end in [small], [medium] or [big]: how much of the job it is
//   step N working|done|failed|skipped|todo [NOTE]
//   step N 2/5 [NOTE]            being worked on, 2 of its 5 pieces are finished
//   update TEXT                  one line on the timeline
//   ask-tim QUESTION [--option A]... [--wait SECONDS]   wait for the answer; prints the option and the note
//   question ID                  the answer to an earlier question (if any)
//   board                        has this chat an open job? (for the plugin of `orchestrate`)
//   finish --done T [--not-done T] [--needs T]   the job has ended: what is done, what is not, what the user must do;
//                                closes the chats the orchestrator started for it, on every computer (helpers.go)
// Helpers (new, wait, type, stop) appear on the board by themselves.
// GOBLIN_NOTIFY = a program run as `PROGRAM TITLE MESSAGE` for questions, failed steps and the end (a phone push).

func ownBoard() (*hostRef, string) {
	p := os.Getenv("GOBLIN_CHAT")
	if p == "" {
		p = os.Getenv("TMUX_PANE")
	}
	if p == "" {
		die("this command must run inside a Goblin chat (GOBLIN_CHAT is not set)")
	}
	h := st.Local
	return &h, "/api/board/" + url.PathEscape(p)
}

func boardOp(body map[string]any) map[string]any {
	h, path := ownBoard()
	var out map[string]any
	if err := call(h, "POST", path, body, &out); err != nil {
		die("board: %v", err)
	}
	return out
}

type question struct {
	ID, Text, State, Option, Note string
}

func findQuestion(id string) *question {
	h, path := ownBoard()
	var b struct{ Questions []question }
	if err := call(h, "GET", path, nil, &b); err != nil {
		return nil
	}
	for _, q := range b.Questions {
		if q.ID == id {
			return &q
		}
	}
	return nil
}

func printAnswer(q *question) {
	if q.Option != "" {
		fmt.Println("ANSWER: " + q.Option)
	} else {
		fmt.Println("ANSWER: (no option chosen, see the note)")
	}
	if q.Note != "" {
		fmt.Println("NOTE: " + q.Note)
	}
}

// stepSize: "Write the fix [big]" -> "Write the fix", 3 (0 = not said).
func stepSize(x string) (string, int) {
	x = strings.TrimSpace(x)
	for name, n := range map[string]int{"[small]": 1, "[medium]": 2, "[big]": 3} {
		if len(x) > len(name) && strings.EqualFold(x[len(x)-len(name):], name) {
			return strings.TrimSpace(x[:len(x)-len(name)]), n
		}
	}
	return x, 0
}

// planSteps splits titles and sizes. A size given as an argument of its own ("Test it" medium, or [medium]) belongs to
// the step before it: small models write it like that (seen 2026-12-13, the sizes showed up as steps).
func planSteps(in []string) ([]string, []int) {
	steps, sizes := []string{}, []int{}
	for _, x := range in {
		x = strings.TrimSpace(x)
		if n := map[string]int{"small": 1, "medium": 2, "big": 3}[strings.ToLower(strings.Trim(x, "[]()"))]; n > 0 && len(steps) > 0 {
			if sizes[len(sizes)-1] == 0 {
				sizes[len(sizes)-1] = n
			}
			continue
		}
		if x == "" {
			continue
		}
		t, n := stepSize(x)
		steps, sizes = append(steps, t), append(sizes, n)
	}
	return steps, sizes
}

// pieces: "2/5".
func pieces(x string) (int, int, bool) {
	a, b, ok := strings.Cut(x, "/")
	n, err1 := strconv.Atoi(a)
	m, err2 := strconv.Atoi(b)
	return n, m, ok && err1 == nil && err2 == nil && m > 0 && n >= 0 && n <= m
}

func push(title, msg string) {
	if n := os.Getenv("GOBLIN_NOTIFY"); n != "" {
		if err := exec.Command(n, title, msg).Run(); err != nil {
			fmt.Fprintf(os.Stderr, "(phone push failed: %v; it is on the Goblin screen)\n", err)
		}
	}
}

type ownJob struct {
	Closed  bool
	Updated int64
	Steps   []struct{ State, Title string }
}

// openSteps: `2 "Your approval", 4 "Test it"` ("" = none).
func (b *ownJob) openSteps() string {
	var l []string
	for i, s := range b.Steps {
		if s.State == "todo" || s.State == "working" {
			l = append(l, fmt.Sprintf("%d %q", i+1, s.Title))
		}
	}
	return strings.Join(l, ", ")
}

// job: the board of the chat this runs in; nil when there is none (most chats).
func job() *ownJob {
	if me() == "" {
		return nil
	}
	h, path := ownBoard()
	var b ownJob
	if call(h, "GET", path, nil, &b) != nil || b.Closed || len(b.Steps) == 0 {
		return nil
	}
	return &b
}

type jobState struct {
	State     string `json:"state"`
	Questions int    `json:"questions"`
	Helpers   int    `json:"helpers"`
}

func boardState() jobState {
	h, path := ownBoard()
	var b struct {
		ownJob
		Questions, Helpers []struct{ State string }
	}
	if err := call(h, "GET", path, nil, &b); err != nil {
		if strings.HasPrefix(err.Error(), "404") {
			return jobState{State: "none"}
		}
		die("board: %v", err)
	}
	r := jobState{State: "open"}
	if b.Closed {
		r.State = "closed"
	} else if len(b.Steps) == 0 {
		r.State = "none"
	}
	for _, q := range b.Questions {
		if q.State == "open" {
			r.Questions++
		}
	}
	for _, x := range b.Helpers {
		if x.State == "working" {
			r.Helpers++
		}
	}
	return r
}

func stepState(n int) string {
	if b := job(); b != nil && n >= 1 && n <= len(b.Steps) {
		return b.Steps[n-1].State
	}
	return ""
}

// reportHelper puts a worker's state on this chat's board. Never in the way: no board, an older host = nothing.
func reportHelper(to *hostRef, chat, name, state string) {
	if state == "" || job() == nil {
		return
	}
	h, path := ownBoard()
	call(h, "POST", path, map[string]any{"op": "helper", "helper": map[string]string{"host": to.Name, "chat": chat, "name": name, "state": state}}, nil)
}

// remindNews: the job's chat said nothing for 5 minutes: the next command it runs tells it.
func remindNews() {
	b := job()
	if b == nil {
		return
	}
	if m := int(time.Since(time.UnixMilli(b.Updated)).Minutes()); m >= 5 {
		fmt.Fprintf(os.Stderr, "\nREMINDER: your user has had no news for %d minutes. Run now: goblin-agent update \"<one plain line: what is going on>\"\n", m)
	}
}

func boardCmd(a []string, opts []string, wait time.Duration) bool {
	switch a[0] {
	case "plan":
		goal, steps := "", []string{}
		rest := a[1:]
		for i, x := range rest {
			if x == "--" {
				goal, steps = strings.Join(rest[:i], " "), rest[i+1:]
				break
			}
		}
		if len(steps) == 0 {
			die(`plan GOAL -- "step 1" "step 2" ...`)
		}
		steps, sizes := planSteps(steps)
		if msg := tooBig(steps, sizes); msg != "" && onePiece == "" && os.Getenv("GOBLIN_KIND") == "orchestrator" {
			fmt.Fprintln(os.Stderr, msg)
			quit(8)
		}
		boardOp(map[string]any{"op": "plan", "goal": goal, "steps": steps, "sizes": sizes})
		fmt.Printf("plan set: %d steps\n", len(steps))
		if os.Getenv("GOBLIN_KIND") == "orchestrator" {
			if nv, err := tryNetwork(); err == nil {
				ns := gather(nv)
				measureLater(allPlaces(ns))
				fmt.Print(whoCanHelp(ns))
			}
		}
	case "board": // for the orchestrator's plugin: {"state":"none|open|closed","questions":open ones,"helpers":busy ones}
		b, _ := json.Marshal(boardState())
		fmt.Println(string(b))
	case "step":
		if len(a) < 3 {
			die("step N working|done|failed|skipped|todo [NOTE]")
		}
		n, err := strconv.Atoi(a[1])
		if err != nil {
			die("step: N must be a number")
		}
		body := map[string]any{"op": "step", "n": n, "state": a[2], "note": strings.Join(a[3:], " ")}
		if part, parts, ok := pieces(a[2]); ok {
			body["state"], body["part"], body["parts"] = "working", part, parts
		}
		was := stepState(n)
		boardOp(body)
		if a[2] == "failed" && was != "failed" {
			push("A step failed", body["note"].(string))
		}
	case "update":
		if len(a) < 2 {
			die("update TEXT")
		}
		boardOp(map[string]any{"op": "update", "text": strings.Join(a[1:], " ")})
	case "finish":
		if endReport["done"] == "" && endReport["not-done"] == "" {
			die(`finish --done "what is done" [--not-done "what is not"] [--needs "what the user must do"] ((plain words, the user reads this))`)
		}
		if b := job(); b != nil && endReport["not-done"] == "" {
			if open := b.openSteps(); open != "" {
				die("not finished yet, these steps are still open on your user's screen: %s. Mark each one (goblin-agent step N done|failed|skipped \"...\"), or say what is missing with --not-done", open)
			}
		}
		if os.Getenv("GOBLIN_KIND") == "orchestrator" {
			closeHelpers(endReport["not-done"] != "")
		}
		boardOp(map[string]any{"op": "close", "result": map[string]string{"done": endReport["done"], "not_done": endReport["not-done"], "needs": endReport["needs"]}})
		msg := endReport["done"]
		if endReport["not-done"] != "" {
			msg += " Not done: " + endReport["not-done"]
		}
		if endReport["needs"] != "" {
			msg += " Needs you: " + endReport["needs"]
		}
		push("The job has ended", strings.TrimSpace(msg))
	case "question":
		if len(a) < 2 {
			die("question ID")
		}
		q := findQuestion(a[1])
		if q == nil {
			die("no question %s", a[1])
		}
		if q.State != "answered" {
			fmt.Println("NOT ANSWERED YET")
			os.Exit(3)
		}
		printAnswer(q)
	case "ask-tim":
		if len(a) < 2 {
			die(`ask-tim "question" [--option A]... [--wait SECONDS]`)
		}
		text := strings.Join(a[1:], " ")
		out := boardOp(map[string]any{"op": "ask", "text": text, "options": opts})
		id, _ := out["question"].(string)
		msg := text
		if len(opts) > 0 {
			msg += " (" + strings.Join(opts, " / ") + ")"
		}
		push("Goblin has a question", msg)
		fmt.Fprintf(os.Stderr, "(question %s is on the Goblin screen; waiting for the answer)\n", id)
		deadline := time.Now().Add(wait)
		for {
			if q := findQuestion(id); q != nil && q.State == "answered" {
				printAnswer(q)
				return true
			}
			if wait > 0 && time.Now().After(deadline) {
				fmt.Printf("NOT ANSWERED YET: question %s is still open (check later: goblin-agent question %s)\n", id, id)
				os.Exit(3)
			}
			time.Sleep(3 * time.Second)
		}
	default:
		return false
	}
	return true
}
