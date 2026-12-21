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

// Boards (Overlord v2): a chat can publish a simple progress board: a goal, steps (progress % =
// steps done / steps), short updates and questions for the person with option buttons and a note. Switchboard shows
// it as the Overlord's default screen; the raw terminal stays one tap away. Stored per chat in <home>/boards.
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
	// 0.8.0: what a person wants to know, worked out by Goblin (board_view.go)
	Helpers []Helper `json:"helpers"`
	Result  *Result  `json:"result,omitempty"` // how the job ended, in plain words
	View    *View    `json:"view,omitempty"`   // filled in when the board is read, not stored
}

type Step struct {
	Title string `json:"title"`
	State string `json:"state"` // todo | working | done | failed | skipped
	Note  string `json:"note,omitempty"`
	// 0.8.0
	Size     int   `json:"size,omitempty"` // 1 small, 2 medium (also 0), 3 big: how much of the job it is
	Part     int   `json:"part,omitempty"` // of a step being worked on: Part of Parts pieces are finished
	Parts    int   `json:"parts,omitempty"`
	Started  int64 `json:"started,omitempty"`
	Finished int64 `json:"finished,omitempty"`
}

type Update struct {
	TS   int64  `json:"ts"`
	Text string `json:"text"`
	Auto bool   `json:"auto,omitempty"` // written by Goblin ("still working …"), not by the Overlord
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
	By       string   `json:"by,omitempty"`    // the device that answered
	Asker    string   `json:"asker,omitempty"` // the member that asked: never the one that answers
}

const (
	maxUpdates = 200
	quietNudge = 5 * time.Minute // news at least every 5 min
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

// retire: after a reboot the chats are gone and their pane ids start again at %0, so a new chat would show an old
// job. The old boards are kept under another name.
func (b *boardStore) retire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for pane, x := range b.byPn {
		if strings.HasPrefix(pane, "old-") {
			continue
		}
		delete(b.byPn, pane)
		os.Remove(boardFile(b.dir, pane))
		x.Pane = fmt.Sprintf("old-%d", x.Started)
		b.byPn[x.Pane] = x
		b.save(x)
	}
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
	x.View = nil
	core.WriteJSON(boardFile(b.dir, x.Pane), x)
}

// progress: % of the work done, and the step being worked on. Big steps count more than small ones, a step in pieces
// counts by its finished pieces, a failed step is not done, a skipped one is no part of the job any more.
func progress(steps []Step) (int, string) {
	done, all, cur := 0.0, 0.0, ""
	for i, s := range steps {
		w := s.weight()
		if s.State != "skipped" {
			all += w
		}
		switch s.State {
		case "done":
			done += w
		case "working":
			if s.Parts > 0 {
				done += w * float64(s.Part) / float64(s.Parts)
			}
			if cur == "" {
				cur = fmt.Sprintf("Step %d of %d: %s", i+1, len(steps), s.Title)
			}
		}
	}
	if all == 0 {
		if len(steps) > 0 { // everything skipped
			return 100, ""
		}
		return 0, ""
	}
	return int(done*100/all + 1e-9), cur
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
		c := s.boardView(x)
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
		c = s.boardView(x)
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
		Sizes   []int    `json:"sizes"` // plan: one per step (1 small, 2 medium, 3 big)
		Part    int      `json:"part"`  // step: Part of Parts pieces are finished
		Parts   int      `json:"parts"`
		Result  *Result  `json:"result"` // close
		Helper  *Helper  `json:"helper"`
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
	if in.Op == "helper" { // from goblin-agent itself, never the start of a board
		if in.Helper == nil || x == nil || x.Closed {
			s.boards.mu.Unlock()
			writeJSON(w, map[string]any{"ok": false})
			return
		}
	}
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
		first := len(x.Steps) == 0
		x.Steps = x.Steps[:0]
		for i, t := range in.Steps {
			t = bclip(t, 200)
			if t == "" {
				continue
			}
			st, ok := old[t] // re-planning keeps what is already done
			if !ok {
				st = Step{Title: t, State: "todo"}
			}
			if i < len(in.Sizes) && in.Sizes[i] >= 1 && in.Sizes[i] <= 3 {
				st.Size = in.Sizes[i]
			}
			x.Steps = append(x.Steps, st)
		}
		if first {
			note(fmt.Sprintf("The job is split into %s", count(len(x.Steps), "step")))
		} else { // the % can go down now: say why
			note(fmt.Sprintf("The plan changed: now %s", count(len(x.Steps), "step")))
		}
	case "step":
		ok := map[string]bool{"todo": true, "working": true, "done": true, "failed": true, "skipped": true}
		if in.N < 1 || in.N > len(x.Steps) || !ok[in.State] {
			bad = fmt.Sprintf("step needs n 1..%d and state todo|working|done|failed|skipped", len(x.Steps))
			break
		}
		st := &x.Steps[in.N-1]
		if in.State == "working" && in.Parts > 0 && in.Parts <= 1000 && in.Part >= 0 && in.Part <= in.Parts && (st.Part != in.Part || st.Parts != in.Parts) {
			st.Part, st.Parts = in.Part, in.Parts
			if st.State == "working" {
				t := fmt.Sprintf("%s: %d of %d finished", st.Title, in.Part, in.Parts)
				if in.Note != "" {
					st.Note = bclip(in.Note, 300)
					t += ". " + in.Note
				}
				note(t)
				break
			}
		}
		if st.State == in.State && (in.Note == "" || bclip(in.Note, 300) == st.Note) {
			break // a repeat (an agent retrying a command): nothing new for the timeline
		}
		st.State = in.State
		switch in.State {
		case "working":
			st.Started, st.Finished = nowMS(), 0
		case "todo":
			st.Started, st.Finished, st.Part, st.Parts = 0, 0, 0, 0
		default:
			st.Finished = nowMS()
		}
		if in.Note != "" {
			st.Note = bclip(in.Note, 300)
		}
		verb := map[string]string{"todo": "Back to do", "working": "Working on", "done": "Done", "failed": "Failed", "skipped": "Skipped"}[in.State]
		t := fmt.Sprintf("%s: %s", verb, st.Title)
		if in.Note != "" {
			t += ". " + in.Note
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
		q := Question{ID: fmt.Sprintf("q%d", nowMS()), TS: nowMS(), Text: bclip(in.Text, 1000), Options: opts, State: "open", Asker: caller(r).ID}
		x.Questions = append(x.Questions, q)
		out = map[string]any{"question": q.ID}
	case "helper":
		if t := x.helper(*in.Helper); t != "" {
			note(t)
		}
	case "close":
		x.Closed = true
		if in.Result != nil {
			x.Result = &Result{Done: bclip(in.Result.Done, 1000), NotDone: bclip(in.Result.NotDone, 1000), Needs: bclip(in.Result.Needs, 1000)}
		}
		note("The job has ended")
	default:
		bad = "op must be plan, step, update, ask, helper or close"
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
	case q.Asker != "" && q.Asker == caller(r).ID: // an agent can't say yes to itself
		s.boards.mu.Unlock()
		http.Error(w, "only a person can answer this, in the app", http.StatusForbidden)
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

// nudgeBoards: a board that has a step in progress but has been quiet for 5 min gets a line from Goblin itself, so the
// screen never looks frozen. It says what Goblin can see (working or paused, helpers), and a new line replaces the last
// one of its own. Ended chats are left alone.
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
		u := Update{TS: now.UnixMilli(), Text: x.quietLine(s.chatStatus(pane)), Auto: true}
		if n := len(x.Updates); n > 0 && x.Updates[n-1].Auto {
			x.Updates[n-1] = u
		} else {
			x.Updates = append(x.Updates, u)
		}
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
