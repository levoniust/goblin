package server

import (
	"fmt"
	"strings"
	"time"
)

// What a person wants to know about a job at a glance (0.8.0): how far, what now, what is left, does it need me.
// Goblin works it out from the steps, the questions and what it sees of the chats, so it does not depend on the
// model remembering to say it.

// Helper is a worker chat of this job, on any computer. goblin-agent reports it when the orchestrator starts, waits for
// or stops one.
type Helper struct {
	Host  string `json:"host"` // computer name
	Chat  string `json:"chat"`
	Name  string `json:"name"`  // what it does
	State string `json:"state"` // working | waiting | done | trouble | stopped
	TS    int64  `json:"ts"`
}

// Result: how a job ended.
type Result struct {
	Done    string `json:"done,omitempty"`
	NotDone string `json:"not_done,omitempty"`
	Needs   string `json:"needs,omitempty"`
}

// View: the board in a few plain lines.
type View struct {
	State   string   `json:"state"` // starting | working | needs_you | problem | paused | finished | ended (not all done) | stopped
	Now     string   `json:"now"`
	Left    []string `json:"left"` // titles of the steps still to do
	Latest  string   `json:"latest,omitempty"`
	LatestT int64    `json:"latest_ts,omitempty"`
	EtaMin  int      `json:"eta_min,omitempty"` // rough minutes left, 0 = not known yet
	EtaMax  int      `json:"eta_max,omitempty"`
	Minutes int      `json:"minutes"` // since the start (to the end when finished)
}

func (s Step) weight() float64 {
	if s.Size == 0 {
		return 2
	}
	return float64(s.Size)
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// helper stores a worker's state and returns the line for the timeline ("" = nothing new).
func (x *Board) helper(h Helper) string {
	ok := map[string]bool{"working": true, "waiting": true, "done": true, "trouble": true, "stopped": true}
	if !ok[h.State] || h.Host == "" || h.Chat == "" {
		return ""
	}
	h.Name, h.Host, h.TS = bclip(strings.TrimSpace(strings.TrimPrefix(h.Name, "Worker:")), 120), bclip(h.Host, 60), nowMS()
	var old *Helper
	for i := range x.Helpers {
		// a chat id is used again after a restart: a stopped helper is never the same one
		if y := &x.Helpers[i]; y.Host == h.Host && y.Chat == h.Chat && y.State != "stopped" {
			old = y
		}
	}
	if old == nil {
		if h.State == "stopped" || h.Name == "" {
			return "" // not one of this job's helpers
		}
		if x.Helpers = append(x.Helpers, h); len(x.Helpers) > 100 {
			x.Helpers = x.Helpers[len(x.Helpers)-100:]
		}
		return fmt.Sprintf("A helper started on %s: %s", h.Host, h.Name)
	}
	was := old.State
	if was == h.State {
		return ""
	}
	old.State, old.TS = h.State, h.TS
	switch h.State {
	case "working":
		return fmt.Sprintf("The helper on %s went on: %s", h.Host, old.Name)
	case "waiting":
		return fmt.Sprintf("The helper on %s is waiting for an answer: %s", h.Host, old.Name)
	case "done":
		return fmt.Sprintf("The helper on %s reported back: %s", h.Host, old.Name)
	case "trouble":
		return fmt.Sprintf("The helper on %s ran into trouble: %s", h.Host, old.Name)
	}
	if was == "done" { // stopped after its report: tidying up, not news
		return ""
	}
	return fmt.Sprintf("The helper on %s was stopped: %s", h.Host, old.Name)
}

func (x *Board) busyHelpers() int {
	n := 0
	for _, h := range x.Helpers {
		if h.State == "working" {
			n++
		}
	}
	return n
}

func (x *Board) working() (Step, bool) {
	for _, s := range x.Steps {
		if s.State == "working" {
			return s, true
		}
	}
	return Step{}, false
}

// quietLine: Goblin's own news about a job that said nothing for a while. chat = the orchestrator chat's status.
func (x *Board) quietLine(chat string) string {
	st, _ := x.working()
	n := x.busyHelpers()
	switch {
	case x.open() > 0:
		return "Waiting for your answer"
	case n > 0:
		return fmt.Sprintf("Still working on: %s. %s busy", st.Title, count(n, "helper"))
	case chat == "working" || chat == "":
		return "Still working on: " + st.Title
	}
	return "Paused at: " + st.Title + ". Nothing is running right now"
}

func (x *Board) open() int {
	n := 0
	for _, q := range x.Questions {
		if q.State == "open" {
			n++
		}
	}
	return n
}

// eta: rough minutes left from the pace so far, without the time spent waiting for answers. Only once at least two
// steps and a quarter of the work are done; before that any number would be a guess.
func (x *Board) eta(now int64) (int, int) {
	done := 0
	for _, s := range x.Steps {
		if s.State == "done" {
			done++
		}
	}
	p, _ := progress(x.Steps)
	if done < 2 || p < 25 || p >= 100 || x.open() > 0 {
		return 0, 0
	}
	// answers can overlap (two questions at once): count the time once
	var waited, until int64
	for _, q := range x.Questions {
		from := max(q.TS, until)
		if q.Answered > from {
			waited += q.Answered - from
			until = q.Answered
		}
	}
	spent := float64(now-x.Started-waited) / 60000
	if spent <= 0 {
		return 0, 0
	}
	left := spent * float64(100-p) / float64(p)
	round := func(f float64) int {
		n := int(f + 0.5)
		if n > 10 {
			n = (n + 4) / 5 * 5
		}
		return max(n, 1)
	}
	lo, hi := round(left*0.7), round(left*1.6)
	if hi <= lo {
		hi = lo + 1
	}
	return lo, hi
}

// view: live = the orchestrator chat still exists; chat = its status.
func (x *Board) view(live bool, chat string, now int64) *View {
	v := &View{Left: []string{}}
	failed, has := "", false
	for _, s := range x.Steps {
		switch s.State {
		case "todo":
			v.Left = append(v.Left, s.Title)
		case "failed":
			failed = s.Title
		}
	}
	cur, busy := x.working()
	has = len(x.Steps) > 0
	if n := len(x.Updates); n > 0 {
		v.Latest, v.LatestT = x.Updates[n-1].Text, x.Updates[n-1].TS
	}
	end := now
	if x.Closed {
		end = x.Updated
	}
	v.Minutes = int(max(end-x.Started, 0) / 60000)
	trouble := false
	for _, h := range x.Helpers {
		trouble = trouble || h.State == "trouble"
	}
	switch {
	case x.Closed && (failed != "" || len(v.Left) > 0 || busy):
		v.State, v.Now = "ended", "The job ended, but not everything was done"
	case x.Closed:
		v.State, v.Now = "finished", "The job is finished"
	case !live:
		v.State, v.Now = "stopped", "The Orchestrator chat was closed before the job was finished"
	case x.open() > 0:
		v.State, v.Now = "needs_you", "Waiting for your answer"
	case chat == "permission" || chat == "question":
		v.State, v.Now = "needs_you", "Waiting for your answer in the chat"
	case !has:
		v.State, v.Now = "starting", "Making a plan"
	case busy && x.busyHelpers() == 0 && chat != "" && chat != "working":
		v.State, v.Now = "paused", "Paused at: "+cur.Title
	case busy:
		v.State, v.Now = "working", cur.Title
		if cur.Parts > 0 {
			v.Now += fmt.Sprintf(" (%d of %d finished)", cur.Part, cur.Parts)
		}
		if trouble {
			v.State = "problem"
		}
	case failed != "":
		v.State, v.Now = "problem", "This step failed: "+failed
	default:
		switch {
		case chat != "" && chat != "working" && x.busyHelpers() == 0:
			v.State, v.Now = "paused", "Paused between two steps"
		case len(v.Left) > 0: // the next one, even when the orchestrator forgot to say it began
			v.State, v.Now, v.Left = "working", "Starting: "+v.Left[0], v.Left[1:]
		default:
			v.State, v.Now = "working", "Finishing up"
		}
	}
	if !x.Closed && live && v.State != "paused" {
		v.EtaMin, v.EtaMax = x.eta(now)
	}
	return v
}

func (s *Server) chatStatus(pane string) string {
	if s.alerts == nil {
		return ""
	}
	st, _, _ := s.alerts.view(pane)
	return st
}

// boardView: a copy of the board with its view (the caller holds the boards lock).
func (s *Server) boardView(x *Board) Board {
	c := *x
	if c.Helpers == nil {
		c.Helpers = []Helper{}
	}
	_, live := s.windowFor(x.Pane)
	c.View = x.view(live, s.chatStatus(x.Pane), time.Now().UnixMilli())
	return c
}
