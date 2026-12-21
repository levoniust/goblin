package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

// A local OpenAI-compatible gateway to every model on the Goblin network (2026-11-18: the Overlord uses any
// model on the network, nothing hard-coded). Model ids are "<Host>:<model>"; requests go through that computer's
// Goblin (/api/llm), relayed when needed, streamed back.

// gatewayModels: the ids the gateway offers: "Host:model" for one computer, plus each bare model name, which goes
// to the best computer that has it (route.go).
func gatewayModels() []string {
	ids := []string{"auto"} // the best model for what the request carries (images, audio)
	seen := map[string]bool{"auto": true}
	for _, c := range survey() {
		for _, id := range []string{c.Host + ":" + c.Model, c.Model} {
			if c.Manual && id == c.Model {
				continue // only by computer and name
			}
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
		cs, skipped, swapped := routeGateway(all, model, pin, needs)
		if len(needs) == 0 && pin == "" {
			cs = fitting(cs, len(body))
		}
		if len(cs) == 0 {
			msg := noRoute(want, skipped, all...).Error()
			if len(needs) > 0 {
				msg += " that takes " + strings.Join(needs, " + ")
			}
			http.Error(w, msg, 404)
			return
		}
		if swapped != "" {
			w.Header().Set("X-Goblin-Swapped", swapped)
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

// harnessModels: the /model list for Kilo and OpenCode, with each model's context and inputs where known, and the
// model to start on: the best one right now, pinned to its computer so a long chat keeps that computer's prompt cache
// (the gateway moves it on when that model goes away).
func harnessModels(all []candidate) (models map[string]any, start string) {
	models = map[string]any{}
	for _, id := range gatewayModels() {
		pin, model := splitPin(all, id)
		name := id
		if pin == "" {
			name = id + " (best computer)"
		}
		e := map[string]any{"name": name}
		ctx, inputs := 0, []string{}
		if id == "auto" {
			if cs, _ := route(all, "auto", "", false); len(cs) > 0 {
				ctx, inputs = cs[0].Ctx, cs[0].Inputs
			}
		}
		for _, c := range all {
			if strings.EqualFold(c.Model, model) && (pin == "" || c.Host == pin) {
				ctx = max(ctx, c.Ctx)
				if len(c.Inputs) > len(inputs) {
					inputs = c.Inputs
				}
			}
		}
		if ctx > 0 {
			e["limit"] = map[string]any{"context": ctx, "output": min(32000, ctx/4)}
		}
		if slices.Contains(inputs, "image") {
			e["attachment"] = true
			e["modalities"] = map[string]any{"input": []string{"text", "image"}, "output": []string{"text"}}
		}
		models[id] = e
	}
	if cs, _ := route(all, "auto", "", false); len(cs) > 0 && cs[0].usable() {
		start = cs[0].Host + ":" + cs[0].Model
	}
	return models, start
}

// The guard that keeps the Overlord's screen true: no work without a plan, no silent stop.
//
//go:embed overlord_plugin.js
var overlordPlugin string

// overlord: the Overlord launcher. Starts the gateway, writes the harness's config in DIR so its /model lists every
// model on the network, then runs the harness in DIR (local only) and exits with it. The harness is OpenCode; Kilo Code
// (a fork of it, same config shape) only when asked for with GOBLIN_HARNESS=kilo, never as a silent fallback.
func overlord(dir string, args []string) {
	harness, file, schema, err := overlordHarness(os.Getenv("GOBLIN_HARNESS"))
	if err != nil {
		die("%v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		die("%v", err)
	}
	go http.Serve(ln, gatewayHandler())
	models, first := harnessModels(survey())
	abs, err := filepath.Abs(dir)
	if err != nil {
		die("%v", err)
	}
	guard := filepath.Join(abs, ".goblin", "overlord.js")
	os.Remove(filepath.Join(abs, ".goblin", "orchestrator.js")) // its name until 2026-12-21
	os.MkdirAll(filepath.Dir(guard), 0o755)
	if err := os.WriteFile(guard, []byte(overlordPlugin), 0o644); err != nil {
		die("%v", err)
	}
	cfg := map[string]any{
		"$schema": schema,
		"plugin":  []string{fileURL(filepath.ToSlash(guard))},
		"provider": map[string]any{"goblin": map[string]any{
			"npm":     "@ai-sdk/openai-compatible",
			"name":    "Goblin network (local models)",
			"options": map[string]any{"baseURL": "http://" + ln.Addr().String() + "/v1", "apiKey": "local", "timeout": false},
			"models":  models,
		}},
	}
	if first != "" { // the best model there is now, not a name in the harness's own settings that may be gone
		cfg["model"], cfg["small_model"] = "goblin/"+first, "goblin/"+first
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, file), b, 0o644); err != nil {
		die("%v", err)
	}
	k := exec.Command(harness, append(args, dir)...)
	k.Dir = dir
	k.Stdin, k.Stdout, k.Stderr = os.Stdin, os.Stdout, os.Stderr
	k.Env = append(os.Environ(), "GOBLIN_LOCAL_ONLY=1")
	if self, err := os.Executable(); err == nil {
		k.Env = append(k.Env, "GOBLIN_AGENT_BIN="+self)
	}
	if os.Getenv("GOBLIN_REVIEWERS") == "" { // DIR/reviewers.txt: reviewer models, best first, one per line
		if r := reviewersFile(filepath.Join(dir, "reviewers.txt")); r != "" {
			k.Env = append(k.Env, "GOBLIN_REVIEWERS="+r)
		}
	}
	if os.Getenv("GOBLIN_MODELS") == "" { // DIR/models.txt: the user's own order of models, strongest first
		if m := reviewersFile(filepath.Join(dir, "models.txt")); m != "" {
			k.Env = append(k.Env, "GOBLIN_MODELS="+m)
		}
	}
	go func() { // a computer or model that is new here: measured before the first job needs it
		if nv, err := tryNetwork(); err == nil {
			measureLater(allPlaces(gather(nv)))
		}
	}()
	start := time.Now()
	err = k.Run()
	if err != nil && time.Since(start) < 5*time.Second {
		die("%s: %v", harness, err)
	}
}

// overlordHarness: the program the Overlord runs on, its config file and that file's schema.
func overlordHarness(want string) (program, file, schema string, err error) {
	switch want {
	case "", "opencode":
		return "opencode", "opencode.json", "https://opencode.ai/config.json", nil
	case "kilo":
		return "kilo", "kilo.json", "https://app.kilo.ai/config.json", nil
	}
	return "", "", "", fmt.Errorf("GOBLIN_HARNESS=%s: only opencode or kilo can run the Overlord", want)
}

// fileURL: /x/y -> file:///x/y, C:/x/y -> file:///C:/x/y.
func fileURL(p string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(p, "/")}).String()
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
