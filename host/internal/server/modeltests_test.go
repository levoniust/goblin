package server

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestModelTests(t *testing.T) {
	s := &Server{cfg: &core.Config{}, home: t.TempDir()}
	do := func(method, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/ranking/tests", strings.NewReader(body))
		if method == "GET" {
			s.getTests(w, r)
		} else {
			s.postTests(w, r)
		}
		return w
	}
	if w := do("GET", ""); w.Code != 404 || slices.Contains(s.features(), "model_tests") {
		t.Fatalf("no tester here: %d", w.Code)
	}
	write := func(beat time.Time) {
		os.WriteFile(s.testsPath(), []byte(fmt.Sprintf(`{"v":1,"beat":%d,"now":null,"items":[{"id":"a-pi-x","model":"A","pc":"X","state":"waiting"}]}`, beat.UnixMilli())), 0o600)
	}
	write(time.Now())
	if w := do("GET", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"running":true`) || !strings.Contains(w.Body.String(), `"paused":false`) || !slices.Contains(s.features(), "model_tests") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	write(time.Now().Add(-time.Hour))
	if w := do("GET", ""); !strings.Contains(w.Body.String(), `"running":false`) {
		t.Fatalf("silent tester: %s", w.Body)
	}
	for _, bad := range []string{``, `{}`, `{"paused":true,"again":"a-pi-x"}`} {
		if w := do("POST", bad); w.Code != 400 {
			t.Fatalf("%q: %d", bad, w.Code)
		}
	}
	if w := do("POST", `{"again":"nobody"}`); w.Code != 404 {
		t.Fatalf("unknown model: %d", w.Code)
	}
	if do("POST", `{"paused":true}`).Code != 200 || do("POST", `{"again":"a-pi-x"}`).Code != 200 {
		t.Fatal("buttons")
	}
	if c := s.testsControl(); !c.Paused || c.Again["a-pi-x"] == 0 {
		t.Fatalf("one button must not undo the other: %+v", c)
	}
	if w := do("GET", ""); !strings.Contains(w.Body.String(), `"paused":true`) {
		t.Fatalf("pause shows at once: %s", w.Body)
	}
}

func TestTestNotices(t *testing.T) {
	now, said := time.Now(), map[string]string{}
	file := func(beat time.Time, state, bench string) (f testsFile) {
		json.Unmarshal([]byte(fmt.Sprintf(`{"beat":%d,"bench":{"problem":%q},"items":[{"id":"a","model":"A","pc":"X","state":%q,"note":"it crashed."}]}`, beat.UnixMilli(), bench, state)), &f)
		return f
	}
	if title, _ := testNotices(file(now, "waiting", ""), now, said); title != "" {
		t.Fatal("nothing to say:", title)
	}
	if title, body := testNotices(file(now, "problem", ""), now, said); title != "A could not be tested" || !strings.Contains(body, "X: it crashed.") {
		t.Fatal(title, body)
	}
	if title, _ := testNotices(file(now, "problem", ""), now, said); title != "" {
		t.Fatal("said twice")
	}
	testNotices(file(now, "done", ""), now, said)
	if title, _ := testNotices(file(now, "problem", ""), now, said); title == "" {
		t.Fatal("a new problem after it worked is said again")
	}
	if title, _ := testNotices(file(now.Add(-time.Hour), "problem", ""), now, said); title != "Model tests have stopped" {
		t.Fatal(title)
	}
	if title, _ := testNotices(file(now, "done", "no disk space"), now, said); title != "Model tests cannot run" {
		t.Fatal(title)
	}
}
