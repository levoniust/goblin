package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The automatic model tests (2026-12-17: a model he loads is tested without him, and the system takes care of its own
// problems). The tester is a service of its own on one computer: it writes model-tests.json next to goblin.yaml (what it does
// now, and each model's state); Goblin shows that, takes the buttons (Pause, Test again) in model-tests-control.json, and says
// ONE notice when a model could not be tested or the tester itself has stopped.

const testerSilent = 15 * time.Minute // it writes at least every minute or so, also during a test

type testsFile struct {
	Beat  int64 `json:"beat"` // ms
	Items []struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		PC    string `json:"pc"`
		State string `json:"state"`
		Note  string `json:"note"`
	} `json:"items"`
	Bench struct {
		Problem string `json:"problem"`
	} `json:"bench"`
}

type testsControl struct {
	Paused bool             `json:"paused"`
	Again  map[string]int64 `json:"again"` // model id -> when the button was pressed (ms)
}

var testsMu sync.Mutex // the control file has one writer at a time

func (s *Server) testsPath() string   { return filepath.Join(s.home, "model-tests.json") }
func (s *Server) controlPath() string { return filepath.Join(s.home, "model-tests-control.json") }

func (s *Server) hasTests() bool {
	st, err := os.Stat(s.testsPath())
	return err == nil && st.Mode().IsRegular()
}

func (s *Server) testsControl() testsControl {
	var c testsControl
	if b, err := os.ReadFile(s.controlPath()); err == nil {
		json.Unmarshal(b, &c)
	}
	if c.Again == nil {
		c.Again = map[string]int64{}
	}
	return c
}

func (s *Server) getTests(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(s.testsPath())
	if err != nil {
		http.Error(w, "no model tests on this computer", http.StatusNotFound)
		return
	}
	var out map[string]any
	var f testsFile
	if json.Unmarshal(b, &out) != nil || json.Unmarshal(b, &f) != nil {
		http.Error(w, "model-tests.json is broken", http.StatusInternalServerError)
		return
	}
	out["paused"] = s.testsControl().Paused // at once, not when the tester next looks
	out["running"] = time.Since(time.UnixMilli(f.Beat)) < testerSilent
	writeJSON(w, out)
}

// postTests: {"paused": true|false} or {"again": "<model id>"}.
func (s *Server) postTests(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paused *bool  `json:"paused"`
		Again  string `json:"again"`
	}
	if readBody(r, &in) != nil || (in.Paused == nil) == (in.Again == "") {
		http.Error(w, `send {"paused": true|false} or {"again": "<model id>"}`, http.StatusBadRequest)
		return
	}
	b, _ := os.ReadFile(s.testsPath())
	var f testsFile
	json.Unmarshal(b, &f)
	testsMu.Lock()
	defer testsMu.Unlock()
	c := s.testsControl()
	if in.Paused != nil {
		c.Paused = *in.Paused
	} else {
		known := false
		for _, x := range f.Items {
			known = known || x.ID == in.Again
		}
		if !known {
			http.Error(w, "no such model in the tests", http.StatusNotFound)
			return
		}
		c.Again[in.Again] = time.Now().UnixMilli()
	}
	out, _ := json.Marshal(c)
	tmp := s.controlPath() + ".tmp"
	err := os.WriteFile(tmp, out, 0o600)
	if err == nil {
		err = os.Rename(tmp, s.controlPath())
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "paused": c.Paused})
}

// testNotices: what needs a notice now; said = what was said before (key -> text), so each is said once. One that is over is forgotten.
func testNotices(f testsFile, now time.Time, said map[string]string) (title, body string) {
	open := map[string]bool{}
	tell := func(key, t, b string) {
		open[key] = true
		if _, ok := said[key]; !ok && title == "" {
			said[key] = b
			title, body = t, b
		}
	}
	if age := now.Sub(time.UnixMilli(f.Beat)); age > testerSilent {
		tell("tester", "Model tests have stopped", fmt.Sprintf("The test service has not reported for %d minutes and did not come back by itself.", int(age.Minutes())))
		return title, body // the rest is old news
	}
	if f.Bench.Problem != "" {
		tell("bench", "Model tests cannot run", f.Bench.Problem)
	}
	for _, x := range f.Items {
		if x.State == "problem" {
			tell(x.ID, x.Model+" could not be tested", x.PC+": "+x.Note+" It is tried again once a day. Settings, Models, Model ranking: Test again.")
		}
	}
	for k := range said {
		if !open[k] {
			delete(said, k)
		}
	}
	return title, body
}

func (s *Server) watchTests(ctx context.Context) {
	path := filepath.Join(s.home, "model-tests-said.json")
	said := map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &said)
	}
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
		b, err := os.ReadFile(s.testsPath())
		var f testsFile
		if err != nil || json.Unmarshal(b, &f) != nil || time.Since(start) < testerSilent && time.Since(time.UnixMilli(f.Beat)) > testerSilent {
			continue // after a power cut the tester needs a moment too
		}
		was, _ := json.Marshal(said)
		title, body := testNotices(f, time.Now(), said)
		if title != "" {
			s.ev.broadcast(map[string]any{"type": "alert", "alert": s.alerts.noticeKind("goblin", title, body, "Model tests", s.id.ID)})
		}
		if is, _ := json.Marshal(said); string(is) != string(was) {
			os.WriteFile(path, is, 0o600)
		}
	}
}
