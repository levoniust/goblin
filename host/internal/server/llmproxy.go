package server

import (
	"context"
	"log"
	"os/exec"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/term"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// llmProxy: /api/llm/<server>/v1/... forwards a client's model request (chat completions, models, …) to one of this
// node's model servers from the registry, streaming the answer back. With the relay, any paired client or agent
// can use any model on the Goblin network (Tim 2026-11-18: the orchestrator uses any model, nothing hard-coded).
func (s *Server) llmProxy(w http.ResponseWriter, r *http.Request) {
	name, rest := r.PathValue("server"), r.PathValue("rest")
	if !strings.HasPrefix(rest, "v1/") || strings.Contains(rest, "..") {
		http.Error(w, "only the model API (/v1/...) is forwarded", http.StatusBadRequest)
		return
	}
	var base string
	for _, m := range s.modelServers(r.Context()) {
		if m.Name == name {
			if !m.Up && !s.startModelServer(r.Context(), name) {
				http.Error(w, "model server "+name+" is not running on this computer", http.StatusServiceUnavailable)
				return
			}
			base = m.URL
		}
	}
	if base == "" {
		http.Error(w, "no model server "+name+" on this computer (goblin-agent models HOST)", http.StatusNotFound)
		return
	}
	target, err := url.Parse(base)
	if err != nil {
		http.Error(w, "bad server url", 500)
		return
	}
	defer s.load.begin(name)()
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: strings.TrimRight(target.Path, "/") + "/" + rest, RawQuery: r.URL.RawQuery}
			pr.Out.Host = target.Host
			pr.Out.Header.Del("X-Goblin-Auth")
			pr.Out.Header.Del(RouteHeader)
		},
		FlushInterval: -1, // stream tokens as they come
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, name+": "+err.Error(), http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}

// startModelServer runs the `start:` command of a listed model server (hidden, low priority) and waits until the
// server answers. One start at a time per server.
func (s *Server) startModelServer(ctx context.Context, name string) bool {
	var ep core.ModelEndpoint
	for _, m := range s.cfg.Live().Models {
		if m.Name == name {
			ep = m
		}
	}
	f := strings.Fields(ep.Start)
	if len(f) == 0 {
		return false
	}
	s.startMu.Lock()
	defer s.startMu.Unlock()
	if probeModels(ctx, name, ep.URL).Up {
		return true
	}
	log.Printf("models: starting %s (%s)", name, ep.Start)
	cmd := exec.Command(f[0], f[1:]...)
	term.Background(cmd)
	if err := cmd.Start(); err != nil {
		log.Printf("models: start %s: %v", name, err)
		return false
	}
	go cmd.Wait()
	for i := 0; i < 90; i++ {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
		if probeModels(ctx, name, ep.URL).Up {
			s.models.mu.Lock()
			s.models.at = time.Time{} // re-probe on the next list
			s.models.mu.Unlock()
			return true
		}
	}
	return false
}
