package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Board commands (orchestrator v2, Tim 2026-12-02): the chat this agent runs in publishes a simple progress board
// that Switchboard shows as its default screen: steps (progress %), short updates, questions with option buttons and
// a note. They act on the agent's own chat on its own computer.
//   plan GOAL -- STEP...         set the goal and steps (re-planning keeps finished steps)
//   step N working|done|failed|skipped|todo [NOTE]
//   update TEXT                  one line on the timeline
//   ask-tim QUESTION [--option A]... [--wait SECONDS]   wait for the answer; prints the option and the note
//   question ID                  the answer to an earlier question (if any)
//   finish                       the job is done (the board shows it finished)
// GOBLIN_NOTIFY = a program run as `PROGRAM TITLE MESSAGE` for every question (a phone push).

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
		boardOp(map[string]any{"op": "plan", "goal": goal, "steps": steps})
		fmt.Printf("plan set: %d steps\n", len(steps))
	case "step":
		if len(a) < 3 {
			die("step N working|done|failed|skipped|todo [NOTE]")
		}
		n, err := strconv.Atoi(a[1])
		if err != nil {
			die("step: N must be a number")
		}
		boardOp(map[string]any{"op": "step", "n": n, "state": a[2], "note": strings.Join(a[3:], " ")})
	case "update":
		if len(a) < 2 {
			die("update TEXT")
		}
		boardOp(map[string]any{"op": "update", "text": strings.Join(a[1:], " ")})
	case "finish":
		boardOp(map[string]any{"op": "close"})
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
		if n := os.Getenv("GOBLIN_NOTIFY"); n != "" {
			msg := text
			if len(opts) > 0 {
				msg += " (" + strings.Join(opts, " / ") + ")"
			}
			if err := exec.Command(n, "Goblin has a question", msg).Run(); err != nil {
				fmt.Fprintf(os.Stderr, "(phone push failed: %v; the question is on the Goblin screen)\n", err)
			}
		}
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
