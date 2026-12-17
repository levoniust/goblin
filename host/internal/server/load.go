package server

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
)

// Load (ideas from NVIDIA PAIR, 2026-11-29): each node says how busy its model servers and GPUs are and whether it
// takes routed work, so goblin-agent can send a request for "any node with model X" to the least busy one.
// GET /api/load → NodeLoad. POST /api/load/accepting {"on": bool} switches routed work on or off (kept across restarts).

type NodeLoad struct {
	Accepting bool         `json:"accepting"` // false: automatic routing skips this node (asking it by name still works)
	AC        bool         `json:"ac"`
	Battery   int          `json:"battery"` // percent, -1 = none
	GPUs      []GPULoad    `json:"gpus"`
	Servers   []ServerLoad `json:"servers"`
	// 0.12.0, for the model tests: free memory (a model server that runs out of it stops its requests), and whether a
	// program fills the screen (a game, a film; Windows only, nil = this computer cannot tell)
	RAMFree    int   `json:"ram_free,omitempty"` // MiB
	RAMTotal   int   `json:"ram_total,omitempty"`
	FullScreen *bool `json:"full_screen,omitempty"`
}

type GPULoad struct {
	Name    string `json:"name"`
	Util    int    `json:"util"`     // percent
	MemUsed int    `json:"mem_used"` // MiB
	MemTot  int    `json:"mem_total"`
}

type ServerLoad struct {
	Name     string `json:"name"`
	Busy     int    `json:"busy"`                // requests running now (Goblin's own + llama.cpp slots in use)
	Slots    int    `json:"slots,omitempty"`     // llama.cpp parallel slots, 0 = unknown
	InFlight int    `json:"in_flight,omitempty"` // of those, through /api/llm
}

// loadState: in-flight /api/llm requests per model server, the accepting switch, a short GPU cache.
type loadState struct {
	mu       sync.Mutex
	inflight map[string]int
	gpuAt    time.Time
	gpus     []GPULoad
}

func (l *loadState) begin(name string) func() {
	l.mu.Lock()
	if l.inflight == nil {
		l.inflight = map[string]int{}
	}
	l.inflight[name]++
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.inflight[name]--
		l.mu.Unlock()
	}
}

func (l *loadState) count(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inflight[name]
}

func pausedPath(home string) string { return filepath.Join(home, "routing-paused") }

func (s *Server) accepting() bool {
	_, err := os.Stat(pausedPath(s.home))
	return err != nil
}

func (s *Server) setAccepting(on bool) error {
	if on {
		err := os.Remove(pausedPath(s.home))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return os.WriteFile(pausedPath(s.home), []byte("routed model work paused "+time.Now().Format(time.RFC3339)+"\n"), 0o644)
}

// gpuLoad: NVIDIA GPUs via nvidia-smi (cached 5 s). Other GPUs are not listed.
func (s *Server) gpuLoad(ctx context.Context) []GPULoad {
	s.load.mu.Lock()
	defer s.load.mu.Unlock()
	if time.Since(s.load.gpuAt) < 5*time.Second {
		return s.load.gpus
	}
	s.load.gpuAt = time.Now()
	s.load.gpus = []GPULoad{}
	exe, err := exec.LookPath("nvidia-smi")
	if err != nil {
		return s.load.gpus
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, exe, "--query-gpu=name,utilization.gpu,memory.used,memory.total", "--format=csv,noheader,nounits")
	term.Quiet(cmd)
	out, err := cmd.Output()
	if err != nil {
		return s.load.gpus
	}
	s.load.gpus = parseNvidiaSMI(string(out))
	return s.load.gpus
}

func parseNvidiaSMI(out string) []GPULoad {
	gs := []GPULoad{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, ",")
		if len(f) != 4 {
			continue
		}
		n := func(i int) int { v, _ := strconv.Atoi(strings.TrimSpace(f[i])); return v }
		gs = append(gs, GPULoad{Name: strings.TrimSpace(f[0]), Util: n(1), MemUsed: n(2), MemTot: n(3)})
	}
	return gs
}

// slotsBusy: llama.cpp's /slots (busy, total); ok=false when the server has none (routers, Ollama, others).
func slotsBusy(ctx context.Context, base string) (busy, total int, ok bool) {
	var slots []struct {
		Processing bool `json:"is_processing"`
	}
	if getJSON(ctx, base+"/slots", &slots) != nil || len(slots) == 0 {
		return 0, 0, false
	}
	for _, x := range slots {
		if x.Processing {
			busy++
		}
	}
	return busy, len(slots), true
}

func (s *Server) nodeLoad(ctx context.Context) NodeLoad {
	ac, bat := core.Power()
	nl := NodeLoad{Accepting: s.accepting(), AC: ac, Battery: bat, Servers: []ServerLoad{}, FullScreen: core.FullScreen()}
	nl.RAMFree, nl.RAMTotal = core.Memory()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); nl.GPUs = s.gpuLoad(ctx) }()
	ms := s.modelServers(ctx)
	nl.Servers = make([]ServerLoad, len(ms))
	for i, m := range ms {
		nl.Servers[i] = ServerLoad{Name: m.Name, InFlight: s.load.count(m.Name)}
		if !m.Up || (m.Kind != "llama.cpp" && m.Kind != "basalt") {
			nl.Servers[i].Busy = nl.Servers[i].InFlight
			continue
		}
		wg.Add(1)
		go func(i int, url string) {
			defer wg.Done()
			sl := &nl.Servers[i]
			b, t, ok := slotsBusy(ctx, url)
			sl.Busy, sl.Slots = max(b, sl.InFlight), t
			if !ok {
				sl.Busy = sl.InFlight
			}
		}(i, m.URL)
	}
	wg.Wait()
	return nl
}

func (s *Server) getLoad(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.nodeLoad(r.Context()))
}

func (s *Server) postAccepting(w http.ResponseWriter, r *http.Request) {
	var in struct {
		On *bool `json:"on"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.On == nil {
		http.Error(w, `send {"on": true|false}`, http.StatusBadRequest)
		return
	}
	if err := s.setAccepting(*in.On); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	log.Printf("models: routed work %s", map[bool]string{true: "accepted", false: "paused"}[*in.On])
	writeJSON(w, map[string]any{"accepting": s.accepting()})
}
