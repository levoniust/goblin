package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Routing (ideas from NVIDIA PAIR, 2026-11-29): a request for a model goes to the best computer that has it, and
// to the next one when that fails before answering. "HOST/model" (ask) or "Host:model" (gateway) pins one computer;
// a bare model name lets Goblin choose. Computers whose routed work is paused (goblin-agent pause HOST) are skipped
// unless pinned.

type candidate struct {
	host      hostRef
	Host      string   `json:"host"`
	Server    string   `json:"server"`
	Model     string   `json:"model"`
	Up        bool     `json:"up"`
	State     string   `json:"state,omitempty"`
	Accepting bool     `json:"accepting"`
	AC        bool     `json:"ac"`
	Busy      int      `json:"busy"`
	Slots     int      `json:"slots,omitempty"`
	GPUUtil   int      `json:"gpu_util"`            // busiest GPU on that computer, percent
	Inputs    []string `json:"inputs,omitempty"`    // text, image, audio, video (nil = unknown)
	Preferred bool     `json:"preferred,omitempty"` // in its node's auto_prefer
	Score     int      `json:"score"`
}

type nodeLoad struct {
	Accepting bool `json:"accepting"`
	AC        bool `json:"ac"`
	GPUs      []struct {
		Name    string `json:"name"`
		Util    int    `json:"util"`
		MemUsed int    `json:"mem_used"`
		MemTot  int    `json:"mem_total"`
	} `json:"gpus"`
	Servers []struct {
		Name  string `json:"name"`
		Busy  int    `json:"busy"`
		Slots int    `json:"slots"`
	} `json:"servers"`
}

type modelServer struct {
	Name   string
	Up     bool
	Models []struct {
		ID, State string
		Inputs    []string
		Preferred bool
	}
}

// surveyCache: the gateway runs for hours; the network is asked again at most every 10 s (or after a failure).
var surveyCache struct {
	mu   sync.Mutex
	at   time.Time
	list []candidate
}

func forgetSurvey() {
	surveyCache.mu.Lock()
	surveyCache.at = time.Time{}
	surveyCache.mu.Unlock()
}

// survey: every model on every online computer, with that computer's load (asked in parallel).
func survey() []candidate {
	surveyCache.mu.Lock()
	defer surveyCache.mu.Unlock()
	if time.Since(surveyCache.at) < 10*time.Second && surveyCache.list != nil {
		return surveyCache.list
	}
	nv, err := tryNetwork()
	if err != nil {
		// this computer's Goblin is restarting (an update): keep the last list; the call itself retries or fails.
		// (12-03: network() exited here and took the eval's gateway, and so an orchestrator, down with it)
		fmt.Fprintf(os.Stderr, "(%v; using the last list of models)\n", err)
		return surveyCache.list
	}
	hosts := nv.Hosts
	per := make([][]candidate, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		if !h.Online {
			continue
		}
		wg.Add(1)
		go func(i int, r hostRef) {
			defer wg.Done()
			var ms []modelServer
			if call(&r, "GET", "/api/models", nil, &ms) != nil {
				return
			}
			ld := nodeLoad{Accepting: true, AC: true}
			call(&r, "GET", "/api/load", nil, &ld) // older nodes: no load, counted as idle and accepting
			per[i] = candidatesOf(r, ms, ld)
		}(i, h.hostRef)
	}
	wg.Wait()
	var out []candidate
	for _, c := range per {
		out = append(out, c...)
	}
	surveyCache.list, surveyCache.at = out, time.Now()
	return out
}

func candidatesOf(r hostRef, ms []modelServer, ld nodeLoad) []candidate {
	gpu := 0
	for _, g := range ld.GPUs {
		gpu = max(gpu, g.Util)
	}
	var out []candidate
	for _, m := range ms {
		busy, slots := 0, 0
		for _, s := range ld.Servers {
			if s.Name == m.Name {
				busy, slots = s.Busy, s.Slots
			}
		}
		for _, x := range m.Models {
			out = append(out, candidate{host: r, Host: r.Name, Server: m.Name, Model: x.ID, Up: m.Up, State: x.State,
				Accepting: ld.Accepting, AC: ld.AC, Busy: busy, Slots: slots, GPUUtil: gpu, Inputs: x.Inputs, Preferred: x.Preferred})
		}
	}
	return out
}

// score: higher is better; <0 means "no match". Exact names beat partial ones (fuzzy, for ask); then a running,
// loaded, idle computer on mains power with a quiet GPU.
func score(c candidate, model string, fuzzy bool) int {
	s := 0
	switch {
	case model == "auto": // any model that takes what the request carries (route needs); only models whose inputs are known
		if c.Inputs == nil {
			return -1
		}
		s = 1000
		if c.Preferred {
			s += 200 // the house model (auto_prefer) wins while it has a free slot; full (-220 at 2 busy of 2) or stopped, others win
		}
	case strings.EqualFold(c.Model, model):
		s = 1000
	case fuzzy && strings.Contains(strings.ToLower(c.Model), strings.ToLower(model)):
		s = 500
	default:
		return -1
	}
	if !c.Up {
		s -= 300 // stopped: it can start on demand, but only when nothing else has the model
	} else if c.State == "loaded" || c.State == "" {
		s += 50
	}
	if !c.AC {
		s -= 200 // a laptop on battery
	}
	s -= 60 * c.Busy
	if c.Slots > 0 && c.Busy >= c.Slots {
		s -= 100 // every slot taken: this request would wait
	}
	s -= c.GPUUtil / 2
	return s
}

// route: the computers to try for model, best first. pin = a host name or id ("" = any). Paused computers are
// left out unless pinned; skipped says which (for the error message).
func route(all []candidate, model, pin string, fuzzy bool, needs ...string) (out []candidate, skipped []string) {
	seen := map[string]bool{}
	for _, c := range all {
		if !takes(c, needs) {
			continue
		}
		if pin != "" && !strings.EqualFold(c.Host, pin) && c.host.ID != pin {
			continue
		}
		sc := score(c, model, fuzzy)
		if sc < 0 {
			continue
		}
		if pin == "" && !c.Accepting {
			if !seen[c.Host] {
				skipped = append(skipped, c.Host)
				seen[c.Host] = true
			}
			continue
		}
		c.Score = sc
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].host.ID < out[j].host.ID // stable tie-break, like PAIR
	})
	return out, skipped
}

func noRoute(model string, skipped []string) error {
	msg := fmt.Sprintf("no model %q on the Goblin network", model)
	if len(skipped) > 0 {
		msg += fmt.Sprintf(" that takes routed work (paused: %s; ask HOST/%s to use one anyway)", strings.Join(skipped, ", "), model)
	}
	return fmt.Errorf("%s", msg)
}

// retryable: the computer failed before answering, so the next one may try (PAIR retries the next owner too).
func retryable(code int) bool {
	return code == http.StatusNotFound || code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

// tryRoute sends body to each candidate in turn (at most 3) until one answers; the caller reads and closes resp.
func tryRoute(ctx context.Context, cs []candidate, path string, body func(c candidate) []byte, onTry func(c candidate)) (*http.Response, candidate, error) {
	var last error
	for i, c := range cs {
		if i == 3 {
			break
		}
		if onTry != nil {
			onTry(c)
		}
		h := c.host
		resp, err := rawCall(ctx, &h, "POST", "/api/llm/"+url.PathEscape(c.Server)+"/v1/"+path, body(c))
		if err == nil && !retryable(resp.StatusCode) {
			return resp, c, nil
		}
		if err == nil {
			b := make([]byte, 512)
			n, _ := resp.Body.Read(b)
			resp.Body.Close()
			err = fmt.Errorf("%d %s", resp.StatusCode, strings.TrimSpace(string(b[:n])))
		}
		last = fmt.Errorf("%s on %s: %v", c.Model, c.Host, err)
		if i+1 < len(cs) && i < 2 {
			fmt.Fprintf(os.Stderr, "(%v; trying the next computer)\n", last)
		}
		forgetSurvey()
	}
	return nil, candidate{}, last
}

// takes: the model accepts every input in needs (text always; unknown inputs = text only).
func takes(c candidate, needs []string) bool {
	for _, n := range needs {
		if n == "text" {
			continue
		}
		ok := false
		for _, i := range c.Inputs {
			ok = ok || i == n
		}
		if !ok {
			return false
		}
	}
	return true
}

// needsOf: what a chat request carries besides text (OpenAI image_url / input_audio parts, Anthropic image blocks).
func needsOf(req map[string]any) []string {
	seen := map[string]bool{}
	msgs, _ := req["messages"].([]any)
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		parts, _ := mm["content"].([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			switch pm["type"] {
			case "image_url", "image":
				seen["image"] = true
			case "input_audio", "audio":
				seen["audio"] = true
			case "video_url", "video":
				seen["video"] = true
			}
		}
	}
	var out []string
	for _, k := range []string{"image", "audio", "video"} {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out
}

// routeFor: the computers for a request; a bare model that cannot take the request's images/audio is replaced by the
// best model that can (route by need). A pinned model is never replaced.
func routeFor(all []candidate, model, pin string, fuzzy bool, needs []string) ([]candidate, []string, bool) {
	cs, skipped := route(all, model, pin, fuzzy, needs...)
	if len(cs) > 0 || len(needs) == 0 || pin != "" || model == "auto" {
		return cs, skipped, false
	}
	cs, skipped = route(all, "auto", "", false, needs...)
	return cs, skipped, len(cs) > 0
}
