package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

// A local OpenAI-compatible gateway to every model on the Goblin network (Tim 2026-11-18: the orchestrator uses any
// model on the network, nothing hard-coded). Model ids are "<Host>:<model>"; requests go through that computer's
// Goblin (/api/llm), relayed when needed, streamed back.

// gatewayModels: the ids the gateway offers: "Host:model" for one computer, plus each bare model name, which goes
// to the best computer that has it (route.go).
func gatewayModels() []string {
	ids := []string{"auto"} // the best model for what the request carries (images, audio)
	seen := map[string]bool{"auto": true}
	for _, c := range survey() {
		for _, id := range []string{c.Host + ":" + c.Model, c.Model} {
			if !seen[strings.ToLower(id)] {
				seen[strings.ToLower(id)] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// splitPin: "Host:model" → ("Host", "model") when Host is a computer on the network; otherwise ("", want).
func splitPin(all []candidate, want string) (string, string) {
	if i := strings.Index(want, ":"); i > 0 {
		for _, c := range all {
			if strings.EqualFold(c.Host, want[:i]) {
				return c.Host, want[i+1:]
			}
		}
	}
	return "", want
}

func gatewayHandler() http.Handler {
	mx := http.NewServeMux()
	mx.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		data := []map[string]any{}
		for _, id := range gatewayModels() {
			data = append(data, map[string]any{"id": id, "object": "model", "owned_by": "goblin"})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	})
	mx.HandleFunc("POST /v1/{rest...}", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 32<<20))
		var req map[string]any
		if json.Unmarshal(body, &req) != nil {
			http.Error(w, "bad json", 400)
			return
		}
		want, _ := req["model"].(string)
		all := survey()
		pin, model := splitPin(all, want)
		needs := needsOf(req)
		cs, skipped, swapped := routeFor(all, model, pin, false, needs)
		if len(cs) == 0 {
			msg := noRoute(want, skipped).Error()
			if len(needs) > 0 {
				msg += " that takes " + strings.Join(needs, " + ")
			}
			http.Error(w, msg, 404)
			return
		}
		if swapped {
			w.Header().Set("X-Goblin-Swapped", model+" takes no "+strings.Join(needs, "/"))
		}
		resp, used, err := tryRoute(r.Context(), cs, r.PathValue("rest"), func(c candidate) []byte {
			req["model"] = c.Model
			b, _ := json.Marshal(req)
			return b
		}, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for _, k := range []string{"Content-Type", "Cache-Control"} {
			if v := resp.Header.Get(k); v != "" {
				w.Header().Set(k, v)
			}
		}
		w.Header().Set("X-Goblin-Host", used.Host)
		w.Header().Set("X-Goblin-Model", used.Model)
		w.WriteHeader(resp.StatusCode)
		buf := make([]byte, 16<<10)
		f, _ := w.(http.Flusher)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				w.Write(buf[:n])
				if f != nil {
					f.Flush()
				}
			}
			if err != nil {
				return
			}
		}
	})
	return mx
}

// rawCall: a signed request whose response is streamed by the caller (no timeout: answers can take minutes).
// ctx ends the call: the gateway passes its client's context, so a client that gives up stops the model too
// (12-03: an eval answer stuck in a loop generated 253K tokens for 2 h after its client timed out).
func rawCall(ctx context.Context, h *hostRef, method, path string, body []byte) (*http.Response, error) {
	if h.addr == "" {
		answers(h)
	}
	addr, pin, u := h.addr, h.Pin, path
	if addr == "" {
		l := st.Local
		if !answers(&l) {
			return nil, fmt.Errorf("%s does not answer, nor does %s (the relay)", h.Name, l.Name)
		}
		addr, pin, u = l.addr, l.Pin, "/relay/"+h.ID+path
	}
	req, _ := http.NewRequestWithContext(ctx, method, "https://"+addr+u, bytes.NewReader(body))
	req.Header.Set(core.AuthHeader, id.SignRequest(h.ID, method, path))
	req.Header.Set("Content-Type", "application/json")
	return pinned(pin, 0).Do(req)
}

// gateway: serve the network's models on 127.0.0.1:PORT until killed.
func gateway(port int) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		die("%v", err)
	}
	fmt.Fprintf(os.Stderr, "goblin model gateway on http://%s/v1\n", ln.Addr())
	http.Serve(ln, gatewayHandler())
}

// orchestrate: the orchestrator launcher. Starts the gateway, writes DIR/kilo.json and DIR/opencode.json so the harness's
// /model lists every model on the network, then runs the harness in DIR (local only) and exits with it. The harness is
// Kilo Code, or OpenCode when GOBLIN_HARNESS=opencode (0.6.2+; OpenCode is the project Kilo forked, same config shape).
func orchestrate(dir string, kiloArgs []string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		die("%v", err)
	}
	go http.Serve(ln, gatewayHandler())
	models := map[string]any{}
	for _, id := range gatewayModels() {
		name := id
		if !strings.Contains(id, ":") {
			name = id + " (best computer)"
		}
		models[id] = map[string]any{"name": name}
	}
	cfg := map[string]any{
		"$schema": "https://app.kilo.ai/config.json",
		"provider": map[string]any{"goblin": map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    "Goblin network (local models)",
			"options": map[string]any{"baseURL": "http://" + ln.Addr().String() + "/v1", "apiKey": "local", "timeout": false},
			"models":  models,
		}},
	}
	harness := "kilo"
	if h := os.Getenv("GOBLIN_HARNESS"); h == "opencode" {
		harness = h
	}
	for file, schema := range map[string]string{"kilo.json": "https://app.kilo.ai/config.json", "opencode.json": "https://opencode.ai/config.json"} {
		cfg["$schema"] = schema
		b, _ := json.MarshalIndent(cfg, "", "  ")
		if err := os.WriteFile(filepath.Join(dir, file), b, 0o644); err != nil {
			die("%v", err)
		}
	}
	k := exec.Command(harness, append(kiloArgs, dir)...)
	k.Dir = dir
	k.Stdin, k.Stdout, k.Stderr = os.Stdin, os.Stdout, os.Stderr
	k.Env = append(os.Environ(), "GOBLIN_LOCAL_ONLY=1")
	if os.Getenv("GOBLIN_REVIEWERS") == "" { // DIR/reviewers.txt: reviewer models, best first, one per line
		if r := reviewersFile(filepath.Join(dir, "reviewers.txt")); r != "" {
			k.Env = append(k.Env, "GOBLIN_REVIEWERS="+r)
		}
	}
	start := time.Now()
	err = k.Run()
	if err != nil && time.Since(start) < 5*time.Second {
		die("%s: %v", harness, err)
	}
}

// reviewersFile: the models in a reviewers.txt (one per line, # comments) as a comma list.
func reviewersFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var ms []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			ms = append(ms, l)
		}
	}
	return strings.Join(ms, ",")
}
