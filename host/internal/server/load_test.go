package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestParseNvidiaSMI(t *testing.T) {
	g := parseNvidiaSMI("NVIDIA GeForce RTX 3090, 12, 20142, 24576\nNVIDIA GeForce RTX 3090, 0, 22488, 24576\n")
	if len(g) != 2 || g[0].Util != 12 || g[0].MemUsed != 20142 || g[1].MemTot != 24576 || g[0].Name != "NVIDIA GeForce RTX 3090" {
		t.Fatalf("%+v", g)
	}
	if len(parseNvidiaSMI("")) != 0 || len(parseNvidiaSMI("garbage")) != 0 {
		t.Fatal("bad input must give no GPUs")
	}
}

func TestAcceptingSwitch(t *testing.T) {
	s := &Server{cfg: &core.Config{}, home: t.TempDir()}
	if !s.accepting() {
		t.Fatal("default: accepting")
	}
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.postAccepting(w, httptest.NewRequest("POST", "/api/load/accepting", strings.NewReader(body)))
		return w
	}
	if w := post(`{"on":false}`); w.Code != 200 || s.accepting() {
		t.Fatalf("pause: %d %s", w.Code, w.Body)
	}
	if w := post(`{"on":true}`); w.Code != 200 || !s.accepting() {
		t.Fatalf("resume: %d", w.Code)
	}
	if w := post(`{"on":true}`); w.Code != 200 { // twice is fine
		t.Fatalf("resume again: %d", w.Code)
	}
	if w := post(`{}`); w.Code != 400 {
		t.Fatalf("missing on: %d", w.Code)
	}
}

func TestNodeLoadSlotsAndInFlight(t *testing.T) {
	slots := fake(map[string]string{"/slots": `[{"id":0,"is_processing":true},{"id":1,"is_processing":false}]`})
	defer slots.Close()
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release; w.Write([]byte(`{}`)) }))
	defer slow.Close()
	s := &Server{cfg: &core.Config{}, home: t.TempDir()}
	s.load.gpuAt = time.Now() // no nvidia-smi in tests
	s.models.list, s.models.at = []ModelServer{
		{Name: "llama", URL: slots.URL, Up: true, Kind: "llama.cpp"},
		{Name: "other", URL: slow.URL, Up: true, Kind: "openai"},
	}, time.Now()
	done := make(chan struct{})
	go func() {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/llm/other/v1/chat/completions", strings.NewReader(`{}`))
		r.SetPathValue("server", "other")
		r.SetPathValue("rest", "v1/chat/completions")
		s.llmProxy(w, r)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for s.load.count("other") == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	nl := s.nodeLoad(context.Background())
	if !nl.Accepting || len(nl.Servers) != 2 {
		t.Fatalf("%+v", nl)
	}
	if l := nl.Servers[0]; l.Busy != 1 || l.Slots != 2 {
		t.Fatalf("llama slots: %+v", l)
	}
	if o := nl.Servers[1]; o.Busy != 1 || o.InFlight != 1 {
		t.Fatalf("in flight: %+v", o)
	}
	close(release)
	<-done
	if n := s.load.count("other"); n != 0 {
		t.Fatalf("in flight after the answer: %d", n)
	}
}
