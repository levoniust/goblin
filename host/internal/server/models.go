package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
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
	// 0.7.0. AliasOf: a listed LAN address that only forwards to this computer's own server of that name (the same
	// engine, so it adds no room). Manual: used only when a person asks for it by computer and model name, never by
	// automatic routing or review. Startable: stopped, but a request starts it (`start:` in goblin.yaml).
	AliasOf   string `json:"alias_of,omitempty"`
	Manual    bool   `json:"manual,omitempty"`
	Startable bool   `json:"startable,omitempty"`

	path string // llama.cpp: full model path (tells two addresses of one engine)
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
	// Slots: how many requests it runs at once, when the server says so (0.7.0+); 0 = unknown
	Slots int `json:"slots,omitempty"`
}

// autoPorts: where local model servers usually listen.
var autoPorts = []int{8080, 8081, 8082, 8083, 8084, 8085, 8086, 8087, 8088, 11434}

type modelCache struct {
	mu   sync.Mutex
	at   time.Time
	list []ModelServer
	seen map[string]seenServer // url -> as it was when last up
}

type seenServer struct {
	ModelServer
	at time.Time
}

// keepStopped: a server that went away keeps its models (state "stopped") this long, so a restart doesn't make them
// vanish; after that they are gone from the registry. Servers with a `start:` command keep them: they can come back
// on request. (12-12: models deleted days ago were still offered to the orchestrator.)
const keepStopped = 10 * time.Minute

func (s *Server) modelServers(ctx context.Context) []ModelServer {
	s.models.mu.Lock()
	defer s.models.mu.Unlock()
	if time.Since(s.models.at) < 15*time.Second && s.models.list != nil {
		return s.models.list
	}
	type ep struct {
		name, url         string
		manual, startable bool
	}
	var eps []ep
	seen := map[string]bool{}
	for _, m := range s.cfg.Live().Models {
		u := strings.TrimRight(m.URL, "/")
		if u != "" && !seen[u] {
			seen[u] = true
			eps = append(eps, ep{m.Name, u, m.Manual, strings.TrimSpace(m.Start) != ""})
		}
	}
	for _, p := range autoPorts {
		if p == s.cfg.Port || p == s.cfg.UIPort || p == s.cfg.KeeperPort {
			continue
		}
		u := fmt.Sprintf("http://127.0.0.1:%d", p)
		if !seen[u] {
			eps = append(eps, ep{url: u})
		}
	}
	out := make([]ModelServer, len(eps))
	var wg sync.WaitGroup
	for i, e := range eps {
		wg.Add(1)
		go func(i int, e ep) {
			defer wg.Done()
			out[i] = probeModels(ctx, e.name, e.url)
			out[i].Manual, out[i].Startable = e.manual, e.startable
		}(i, e)
	}
	wg.Wait()
	list := []ModelServer{}
	if s.models.seen == nil {
		s.models.seen = map[string]seenServer{}
	}
	for i, m := range out {
		if m.Up {
			s.models.seen[m.URL] = seenServer{m, time.Now()}
		} else if was, ok := s.models.seen[m.URL]; ok && !m.Startable && time.Since(was.at) > keepStopped {
			delete(s.models.seen, m.URL)
		} else if ok {
			// was up before (e.g. a router that stops when idle): keep its name and models, marked stopped
			old := was.ModelServer
			old.Up, old.Error, old.Manual, old.Startable = false, m.Error, m.Manual, m.Startable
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
	markAliases(list)
	s.models.list, s.models.at = list, time.Now()
	return list
}

// markAliases: a listed address on another machine that serves exactly what a server on this computer serves (same
// model file, context, slots and ids) forwards here: one engine, not two.
func markAliases(list []ModelServer) {
	for i := range list {
		a := &list[i]
		if !a.Up || a.path == "" || isLoopback(a.URL) {
			continue
		}
		for _, b := range list {
			if b.Up && isLoopback(b.URL) && a.path == b.path && slices.EqualFunc(a.Models, b.Models, func(x, y ModelInfo) bool {
				return x.ID == y.ID && x.Ctx == y.Ctx && x.Slots == y.Slots
			}) {
				a.AliasOf = b.Name
				break
			}
		}
	}
}

func isLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
}

// argInt: the value of a numeric option in a llama.cpp command line (a router lists each model's).
func argInt(args []string, names ...string) int {
	for i := 0; i+1 < len(args); i++ {
		if slices.Contains(names, args[i]) {
			n, _ := strconv.Atoi(args[i+1])
			return max(n, 0)
		}
	}
	return 0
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
			Owner  string `json:"owned_by"`
			Status *struct {
				Value string   `json:"value"`
				Args  []string `json:"args"`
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
	router, basalt := false, len(list.Data) == 1 && list.Data[0].Owner == "basalt"
	for _, d := range list.Data {
		mi := ModelInfo{ID: d.ID}
		if d.Arch != nil {
			mi.Inputs = d.Arch.Inputs
		}
		if d.Status != nil {
			router, mi.State = true, d.Status.Value
			// from the model's command line, not /slots: that could wake a sleeping model
			mi.Ctx, mi.Slots = argInt(d.Status.Args, "--ctx-size", "-c"), argInt(d.Status.Args, "--parallel", "-np")
		}
		m.Models = append(m.Models, mi)
	}
	var props struct {
		ModelPath string `json:"model_path"`
		Settings  struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
		Sleeping bool `json:"is_sleeping"`
		Slots    int  `json:"total_slots"`
	}
	switch {
	case basalt: // gives a status like the router, but no command line; /props and /slots answer without loading the model
		m.Kind = "basalt"
		if getJSON(ctx, base+"/props", &props) == nil {
			m.Models[0].Ctx, m.Models[0].Slots = props.Settings.NCtx, props.Slots
		}
	case router:
		m.Kind = "llama.cpp-router"
	case getJSON(ctx, base+"/props", &props) == nil && props.ModelPath != "":
		m.Kind, m.path = "llama.cpp", props.ModelPath
		for i := range m.Models {
			m.Models[i].Ctx, m.Models[i].File = props.Settings.NCtx, filepath.Base(props.ModelPath)
			m.Models[i].State, m.Models[i].Slots = "loaded", props.Slots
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

// withPreferred marks the auto_prefer models (by model id, or every model of a server by its name, so the setting
// survives a model change) on a copy (the cached list is shared, and auto_prefer reloads live).
func withPreferred(list []ModelServer, prefer []string) []ModelServer {
	if len(prefer) == 0 {
		return list
	}
	out := make([]ModelServer, len(list))
	for i, m := range list {
		m.Models = append([]ModelInfo(nil), m.Models...)
		for j := range m.Models {
			for _, p := range prefer {
				if strings.EqualFold(m.Models[j].ID, p) || strings.EqualFold(m.Name, p) {
					m.Models[j].Preferred = true
				}
			}
		}
		out[i] = m
	}
	return out
}

// houseModel: the model a launcher with `model: auto` runs on: the first running auto_prefer model, else the first
// running one that isn't manual; "" when none runs.
func houseModel(list []ModelServer, prefer []string) string {
	first := ""
	for _, m := range withPreferred(list, prefer) {
		if !m.Up || m.Manual || m.AliasOf != "" {
			continue
		}
		for _, x := range m.Models {
			if x.Preferred {
				return x.ID
			}
			if first == "" {
				first = x.ID
			}
		}
	}
	return first
}
