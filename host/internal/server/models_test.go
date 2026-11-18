package server

import (
	"context"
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
		"/v1/models": `{"data":[{"id":"qwen3.8-flash-next"}]}`,
		"/props":     `{"model_path":"/m/Qwen-UD-Q4_K_XL-00001-of-00004.gguf","default_generation_settings":{"n_ctx":262144}}`,
	})
	defer single.Close()
	m := probeModels(ctx, "qwen", single.URL)
	if !m.Up || m.Kind != "llama.cpp" || len(m.Models) != 1 || m.Models[0].State != "loaded" || m.Models[0].Ctx != 262144 || m.Models[0].File != "Qwen-UD-Q4_K_XL-00001-of-00004.gguf" {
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
