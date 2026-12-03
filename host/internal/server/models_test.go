package server

import (
	"context"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fake(routes map[string]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := routes[r.URL.Path]; ok {
			w.Write([]byte(b))
			return
		}
		http.NotFound(w, r)
	}))
}

func TestProbeModels(t *testing.T) {
	ctx := context.Background()
	single := fake(map[string]string{
		"/v1/models": `{"data":[{"id":"qwen3.8-flash-next","architecture":{"input_modalities":["text","image"]}}]}`,
		"/props":     `{"model_path":"/m/Qwen-UD-Q4_K_XL-00001-of-00004.gguf","default_generation_settings":{"n_ctx":262144}}`,
	})
	defer single.Close()
	m := probeModels(ctx, "qwen", single.URL)
	if !m.Up || m.Kind != "llama.cpp" || len(m.Models) != 1 || m.Models[0].State != "loaded" || m.Models[0].Ctx != 262144 || m.Models[0].File != "Qwen-UD-Q4_K_XL-00001-of-00004.gguf" || len(m.Models[0].Inputs) != 2 {
		t.Fatalf("single: %+v", m)
	}
	router := fake(map[string]string{"/v1/models": `{"data":[{"id":"gpt-oss-20b","status":{"value":"loaded"}},{"id":"nemotron-e4b","status":{"value":"unloaded"}}]}`})
	defer router.Close()
	if m := probeModels(ctx, "", router.URL); m.Kind != "llama.cpp-router" || m.Models[1].State != "unloaded" {
		t.Fatalf("router: %+v", m)
	}
	ollama := fake(map[string]string{"/api/tags": `{"models":[{"name":"llama3:8b"}]}`})
	defer ollama.Close()
	if m := probeModels(ctx, "", ollama.URL); !m.Up || m.Kind != "ollama" || m.Models[0].ID != "llama3:8b" {
		t.Fatalf("ollama: %+v", m)
	}
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	if m := probeModels(ctx, "gone", dead.URL); m.Up || m.Error == "" || !m.Local {
		t.Fatalf("dead: %+v", m)
	}
}

func TestLLMProxy(t *testing.T) {
	up := fake(map[string]string{"/v1/models": `{"data":[{"id":"m1"}]}`, "/v1/chat/completions": `{"choices":[{"message":{"content":"pong"}}]}`})
	defer up.Close()
	s := &Server{cfg: &core.Config{}}
	s.models.list, s.models.at = []ModelServer{{Name: "box", URL: up.URL, Up: true}, {Name: "off", URL: "http://127.0.0.1:1"}}, time.Now()
	call := func(server, rest string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/llm/"+server+"/"+rest, strings.NewReader(`{"model":"m1"}`))
		r.SetPathValue("server", server)
		r.SetPathValue("rest", rest)
		s.llmProxy(w, r)
		return w
	}
	if w := call("box", "v1/chat/completions"); w.Code != 200 || !strings.Contains(w.Body.String(), "pong") {
		t.Fatalf("proxy: %d %s", w.Code, w.Body)
	}
	for _, c := range []struct {
		server, rest string
		code         int
	}{{"box", "props", 400}, {"box", "v1/../props", 400}, {"nope", "v1/models", 404}, {"off", "v1/models", 503}} {
		if w := call(c.server, c.rest); w.Code != c.code {
			t.Errorf("%s/%s: %d, want %d", c.server, c.rest, w.Code, c.code)
		}
	}
}
