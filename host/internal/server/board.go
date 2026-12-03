package server

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

// Boards (orchestrator v2, Tim 2026-12-02): a chat can publish a simple progress board: a goal, steps (progress % =
// steps done / steps), short updates and questions for the person with option buttons and a note. Switchboard shows
// it as the orchestrator's default screen; the raw terminal stays one tap away. Stored per chat in <home>/boards.
//
//   GET  /api/boards                 every board on this computer (newest first, without long histories)
//   GET  /api/board/{sid}            one board
//   POST /api/board/{sid}            {op:"plan",goal,steps:[…]} | {op:"step",n,state,note} | {op:"update",text}
//                                    | {op:"ask",text,options:[…]} → {question} | {op:"close"}
//   POST /api/board/{sid}/answer     {question, option, note}   (option and/or note)
// Events: {type:"board", chat:<pane>} after every change.

type Board struct {
	Pane      string     `json:"pane"`
	Name      string     `json:"name,omitempty"` // the chat's name when the board was made
	Goal      string     `json:"goal"`
	Steps     []Step     `json:"steps"`
	Percent   int        `json:"percent"`
	Current   string     `json:"current,omitempty"` // the step being worked on now
	Updates   []Update   `json:"updates"`
	Questions []Question `json:"questions"`
	Closed    bool       `json:"closed,omitempty"` // the job is finished
	Started   int64      `json:"started"`
	Updated   int64      `json:"updated"` // last real update (ms)
	Nudged    int64      `json:"nudged,omitempty"`
}

type Step struct {
	Title string `json:"title"`
	State string `json:"state"` // todo | working | done | failed | skipped
	Note  string `json:"note,omitempty"`
}

type Update struct {
	TS   int64  `json:"ts"`
	Text string `json:"text"`
	Auto bool   `json:"auto,omitempty"` // written by Goblin ("still working …"), not by the orchestrator
}

type Question struct {
	ID       string   `json:"id"`
	TS       int64    `json:"ts"`
	Text     string   `json:"text"`
	Options  []string `json:"options"`
	State    string   `json:"state"` // open | answered
	Option   string   `json:"option,omitempty"`
	Note     string   `json:"note,omitempty"`
	Answered int64    `json:"answered,omitempty"`
	By       string   `json:"by,omitempty"` // the device that answered
}

const (
	maxUpdates = 200
	quietNudge = 10 * time.Minute
)

type boardStore struct {
	mu   sync.Mutex
	dir  string
	byPn map[string]*Board
}

func newBoardStore(home string) *boardStore {
	b := &boardStore{dir: filepath.Join(home, "boards"), byPn: map[string]*Board{}}
	os.MkdirAll(b.dir, 0o700)
	files, _ := filepath.Glob(filepath.Join(b.dir, "*.json"))
	for _, f := range files {
		var x Board
		if core.ReadJSON(f, &x) == nil && x.Pane != "" {
			b.byPn[x.Pane] = &x
		}
	}
	return b
}

func boardFile(dir, pane string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, pane)
	return filepath.Join(dir, safe+".json")
}

func (b *boardStore) save(x *Board) {
	x.Percent, x.Current = progress(x.Steps)
	core.WriteJSON(boardFile(b.dir, x.Pane), x)
}

// progress: % of steps done (failed/skipped count as finished), and the step being worked on.
func progress(steps []Step) (int, string) {
	if len(steps) == 0 {
		return 0, ""
	}
	done, cur := 0, ""
	for i, s := range steps {
		switch s.State {
		case "done", "skipped", "failed":
			done++
		case "working":
			if cur == "" {
				cur = fmt.Sprintf("Step %d of %d: %s", i+1, len(steps), s.Title)
			}
		}
	}
	return done * 100 / len(steps), cur
}

func nowMS() int64 { return time.Now().UnixMilli() }

// pane: the chat a request names (window id, pane or index while it runs; the pane of a stored board after it ended).
func (s *Server) boardPane(sid string) (string, string) {
	if w, ok := s.windowFor(sid); ok {
		return w.Pane, w.Name
	}
	s.boards.mu.Lock()
	defer s.boards.mu.Unlock()
	if _, ok := s.boards.byPn[sid]; ok {
		return sid, ""
	}
	return "", ""
}

func (s *Server) listBoards(w http.ResponseWriter, r *http.Request) {
	s.boards.mu.Lock()
	out := make([]Board, 0, len(s.boards.byPn))
	for _, x := range s.boards.byPn {
		c := *x
		if len(c.Updates) > 20 {
			c.Updates = c.Updates[len(c.Updates)-20:]
		}
		out = append(out, c)
	}
	s.boards.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	writeJSON(w, out)
}

func (s *Server) getBoard(w http.ResponseWriter, r *http.Request) {
	pane, _ := s.boardPane(r.PathValue("sid"))
	s.boards.mu.Lock()
	x, ok := s.boards.byPn[pane]
	var c Board
	if ok {
		c = *x
	}
	s.boards.mu.Unlock()
	if !ok {
		http.Error(w, "no board for that chat", http.StatusNotFound)
		return
	}
	writeJSON(w, c)
}

func bclip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}

func (s *Server) postBoard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Op      string   `json:"op"`
		Goal    string   `json:"goal"`
		Steps   []string `json:"steps"`
		N       int      `json:"n"` // 1-based step number
		State   string   `json:"state"`
		Note    string   `json:"note"`
		Text    string   `json:"text"`
		Options []string `json:"options"`
	}
	if readBody(r, &in) != nil {
		http.Error(w, "bad request", 400)
		return
	}
	pane, name := s.boardPane(r.PathValue("sid"))
	if pane == "" {
		http.Error(w, "no such chat", http.StatusNotFound)
		return
	}
	s.boards.mu.Lock()
	x := s.boards.byPn[pane]
	if x == nil || (in.Op == "plan" && x.Closed) {
		x = &Board{Pane: pane, Name: name, Started: nowMS(), Steps: []Step{}, Updates: []Update{}, Questions: []Question{}}
		s.boards.byPn[pane] = x
	}
	note := func(t string) { x.Updates = append(x.Updates, Update{TS: nowMS(), Text: bclip(t, 500)}) }
	var out any = map[string]any{"ok": true}
	var bad string
	switch in.Op {
	case "plan":
		if in.Goal != "" {
			x.Goal = bclip(in.Goal, 200)
		}
		old := map[string]Step{}
		for _, st := range x.Steps {
			old[st.Title] = st
		}
		x.Steps = x.Steps[:0]
		for _, t := range in.Steps {
			t = bclip(t, 200)
			if t == "" {
				continue
			}
			st, ok := old[t] // re-planning keeps what is already done
			if !ok {
				st = Step{Title: t, State: "todo"}
			}
			x.Steps = append(x.Steps, st)
		}
		note(fmt.Sprintf("Plan: %d steps", len(x.Steps)))
	case "step":
		ok := map[string]bool{"todo": true, "working": true, "done": true, "failed": true, "skipped": true}
		if in.N < 1 || in.N > len(x.Steps) || !ok[in.State] {
			bad = fmt.Sprintf("step needs n 1..%d and state todo|working|done|failed|skipped", len(x.Steps))
			break
		}
		st := &x.Steps[in.N-1]
		if st.State == in.State && (in.Note == "" || bclip(in.Note, 300) == st.Note) {
			break // a repeat (an agent retrying a command): nothing new for the timeline
		}
		st.State = in.State
		if in.Note != "" {
			st.Note = bclip(in.Note, 300)
		}
		verb := map[string]string{"todo": "Back to do", "working": "Working on", "done": "Done", "failed": "Failed", "skipped": "Skipped"}[in.State]
		t := fmt.Sprintf("%s: step %d, %s", verb, in.N, st.Title)
		if in.Note != "" {
			t += ": " + in.Note
		}
		note(t)
	case "update":
		if strings.TrimSpace(in.Text) == "" {
			bad = "update needs text"
			break
		}
		note(in.Text)
	case "ask":
		if strings.TrimSpace(in.Text) == "" {
			bad = "ask needs text"
			break
		}
		opts := []string{}
		for _, o := range in.Options {
			if o = bclip(o, 80); o != "" && len(opts) < 6 {
				opts = append(opts, o)
			}
		}
		q := Question{ID: fmt.Sprintf("q%d", nowMS()), TS: nowMS(), Text: bclip(in.Text, 1000), Options: opts, State: "open"}
		x.Questions = append(x.Questions, q)
		out = map[string]any{"question": q.ID}
	case "close":
		x.Closed = true
		note("Finished")
	default:
		bad = "op must be plan, step, update, ask or close"
	}
	if bad != "" {
		s.boards.mu.Unlock()
		http.Error(w, bad, 400)
		return
	}
	if len(x.Updates) > maxUpdates {
		x.Updates = x.Updates[len(x.Updates)-maxUpdates:]
	}
	x.Updated = nowMS()
	s.boards.save(x)
	s.boards.mu.Unlock()
	s.ev.broadcast(map[string]any{"type": "board", "chat": pane})
	writeJSON(w, out)
}

func (s *Server) answerBoard(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Question string `json:"question"`
		Option   string `json:"option"`
		Note     string `json:"note"`
	}
	if readBody(r, &in) != nil || in.Question == "" || (strings.TrimSpace(in.Option) == "" && strings.TrimSpace(in.Note) == "") {
		http.Error(w, "send {question, option and/or note}", 400)
		return
	}
	pane, _ := s.boardPane(r.PathValue("sid"))
	by := caller(r).Name
	s.boards.mu.Lock()
	x := s.boards.byPn[pane]
	var q *Question
	if x != nil {
		for i := range x.Questions {
			if x.Questions[i].ID == in.Question {
				q = &x.Questions[i]
			}
		}
	}
	switch {
	case q == nil:
		s.boards.mu.Unlock()
		http.Error(w, "no such question", 404)
		return
	case q.State != "open":
		s.boards.mu.Unlock()
		http.Error(w, "already answered", http.StatusConflict)
		return
	}
	q.State, q.Option, q.Note, q.Answered, q.By = "answered", bclip(in.Option, 80), bclip(in.Note, 2000), nowMS(), by
	t := "You answered: " + q.Option
	if q.Option == "" {
		t = "You answered with a note"
	} else if q.Note != "" {
		t += " (with a note)"
	}
	x.Updates = append(x.Updates, Update{TS: nowMS(), Text: t})
	x.Updated = nowMS()
	s.boards.save(x)
	c := *q
	s.boards.mu.Unlock()
	s.ev.broadcast(map[string]any{"type": "board", "chat": pane})
	writeJSON(w, c)
}

// nudgeBoards: a board that has a step in progress but has been quiet for 10 min gets "Still working on …" from
// Goblin itself (once per quiet period), so the screen never looks frozen. Ended chats are left alone.
func (s *Server) nudgeBoards() {
	now := time.Now()
	live := map[string]bool{}
	if ws, err := s.term.Windows(); err == nil {
		for _, w := range ws {
			live[w.Pane] = true
		}
	}
	var changed []string
	s.boards.mu.Lock()
	for pane, x := range s.boards.byPn {
		last := max(x.Updated, x.Nudged)
		if x.Closed || !live[pane] || x.Current == "" || now.Sub(time.UnixMilli(last)) < quietNudge {
			continue
		}
		mins := int(now.Sub(time.UnixMilli(x.Updated)).Minutes())
		x.Updates = append(x.Updates, Update{TS: now.UnixMilli(), Text: fmt.Sprintf("Still working: %s (no news for %d min)", x.Current, mins), Auto: true})
		x.Nudged = now.UnixMilli()
		s.boards.save(x)
		changed = append(changed, pane)
	}
	s.boards.mu.Unlock()
	for _, p := range changed {
		s.ev.broadcast(map[string]any{"type": "board", "chat": p})
	}
}

func (s *Server) runBoardNudges(stop <-chan struct{}) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			s.nudgeBoards()
		}
	}
}
