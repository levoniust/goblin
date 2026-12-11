package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Model registry (punch list P7, the orchestrator's "what can each computer run"): the model servers on this node
// (llama.cpp servers and routers, Ollama, anything OpenAI-compatible) found on the usual local ports, plus the ones
// listed in goblin.yaml `models:` (e.g. a LAN box that is not a Goblin node). All of them are local models.

// ModelServer is one endpoint and what it serves.
type ModelServer struct {
	Name   string      `json:"name"`
	URL    string      `json:"url"`
	Up     bool        `json:"up"`
	Kind   string      `json:"kind,omitempty"` // llama.cpp | llama.cpp-router | ollama | openai
	Models []ModelInfo `json:"models"`
	Local  bool        `json:"local"`
	Error  string      `json:"error,omitempty"`
}

type ModelInfo struct {
	ID    string `json:"id"`
	State string `json:"state,omitempty"` // loaded | unloaded | loading | sleeping ("" = unknown)
	Ctx   int    `json:"ctx,omitempty"`
	File  string `json:"file,omitempty"`
	// Inputs: what the model takes (text, image, audio, video) when its server says so (0.4+); unknown = nil
	Inputs []string `json:"inputs,omitempty"`
	// Preferred: listed in this node's goblin.yaml auto_prefer, so "auto" routing picks it first (0.6.1+)
	Preferred bool `json:"preferred,omitempty"`
}

// autoPorts: where local model servers usually listen.
var autoPorts = []int{8080, 8081, 8082, 8083, 8084, 8085, 8086, 8087, 8088, 11434}

type modelCache struct {
	mu   sync.Mutex
	at   time.Time
	list []ModelServer
	seen map[string]ModelServer // url -> last time it was up: a server that stops when idle still shows its models
}

func (s *Server) modelServers(ctx context.Context) []ModelServer {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	if time.Since(s.models.at) < 15*time.Second && s.models.list != nil {
		return s.models.list
	}
	type ep struct{ name, url string }
	var eps []ep
	seen := map[string]bool{}
	for _, m := range s.cfg.Live().Models {
		u := strings.TrimRight(m.URL, "/")
		if u != "" && !seen[u] {
			seen[u] = true
			eps = append(eps, ep{m.Name, u})
		}
	}
	for _, p := range autoPorts {
		if p == s.cfg.Port || p == s.cfg.UIPort || p == s.cfg.KeeperPort {
			continue
		}
		u := fmt.Sprintf("http://127.0.0.1:%d", p)
		if !seen[u] {
			eps = append(eps, ep{"", u})
		}
	}
	out := make([]ModelServer, len(eps))
	var wg sync.WaitGroup
	for i, e := range eps {
		wg.Add(1)
		go func(i int, e ep) {
			defer wg.Done()
			out[i] = probeModels(ctx, e.name, e.url)
		}(i, e)
	}
	wg.Wait()
	list := []ModelServer{}
	if s.models.seen == nil {
		s.models.seen = map[string]ModelServer{}
	}
	for i, m := range out {
		if m.Up {
			s.models.seen[m.URL] = m
		} else if old, ok := s.models.seen[m.URL]; ok {
			// was up before (e.g. a router that stops when idle): keep its name and models, marked stopped
			old.Up, old.Error = false, m.Error
			old.Models = append([]ModelInfo(nil), old.Models...)
			for j := range old.Models {
				old.Models[j].State = "stopped"
			}
			m = old
		}
		if m.Up || eps[i].name != "" || len(m.Models) > 0 { // auto-found ones only once seen up
			list = append(list, m)
		}
	}
	s.models.list, s.models.at = list, time.Now()
	return list
}

func getJSON(ctx context.Context, url string, v any) error {
	c, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, "GET", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %d", url, resp.StatusCode)
	}
	return json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4<<20)).Decode(v)
}

func probeModels(ctx context.Context, name, base string) ModelServer {
	m := ModelServer{Name: name, URL: base, Local: true, Models: []ModelInfo{}}
	if m.Name == "" {
		m.Name = strings.TrimPrefix(base, "http://127.0.0.1:")
	}
	var list struct {
		Data []struct {
			ID     string `json:"id"`
			Status *struct {
				Value string `json:"value"`
			} `json:"status"`
			Arch *struct {
				Inputs []string `json:"input_modalities"`
			} `json:"architecture"`
		} `json:"data"`
	}
	if err := getJSON(ctx, base+"/v1/models", &list); err != nil {
		var tags struct {
			Models []struct{ Name string } `json:"models"`
		}
		if getJSON(ctx, base+"/api/tags", &tags) != nil { // Ollama
			m.Error = err.Error()
			return m
		}
		m.Up, m.Kind = true, "ollama"
		for _, t := range tags.Models {
			m.Models = append(m.Models, ModelInfo{ID: t.Name})
		}
		return m
	}
	m.Up, m.Kind = true, "openai"
	router := false
	for _, d := range list.Data {
		mi := ModelInfo{ID: d.ID}
		if d.Arch != nil {
			mi.Inputs = d.Arch.Inputs
		}
		if d.Status != nil {
			router, mi.State = true, d.Status.Value
		}
		m.Models = append(m.Models, mi)
	}
	var props struct {
		ModelPath string `json:"model_path"`
		Settings  struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
		Sleeping bool `json:"is_sleeping"`
	}
	switch {
	case router:
		m.Kind = "llama.cpp-router"
	case getJSON(ctx, base+"/props", &props) == nil && props.ModelPath != "":
		m.Kind = "llama.cpp"
		for i := range m.Models {
			m.Models[i].Ctx, m.Models[i].File = props.Settings.NCtx, filepath.Base(props.ModelPath)
			m.Models[i].State = "loaded"
			if props.Sleeping {
				m.Models[i].State = "sleeping"
			}
		}
	}
	return m
}

// GET /api/models → this node's model servers.
func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, withPreferred(s.modelServers(r.Context()), s.cfg.Live().AutoPrefer))
}

// withPreferred marks the auto_prefer models on a copy (the cached list is shared, and auto_prefer reloads live).
func withPreferred(list []ModelServer, prefer []string) []ModelServer {
	if len(prefer) == 0 {
		return list
	}
	out := make([]ModelServer, len(list))
	for i, m := range list {
		m.Models = append([]ModelInfo(nil), m.Models...)
		for j := range m.Models {
			for _, p := range prefer {
				if strings.EqualFold(m.Models[j].ID, p) {
					m.Models[j].Preferred = true
				}
			}
		}
		out[i] = m
	}
	return out
}
