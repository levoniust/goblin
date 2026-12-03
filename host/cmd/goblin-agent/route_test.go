package main

import (
	"os"
	"path/filepath"
	"testing"
)

func cand(host, id, model string, f func(*candidate)) candidate {
	c := candidate{host: hostRef{ID: id, Name: host}, Host: host, Server: "8080", Model: model, Up: true, State: "loaded", Accepting: true, AC: true}
	if f != nil {
		f(&c)
	}
	return c
}

func hosts(cs []candidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Host)
	}
	return out
}

func TestRouteLeastBusyFirst(t *testing.T) {
	all := []candidate{
		cand("Desktop", "a1", "qwen", func(c *candidate) { c.Busy, c.Slots, c.GPUUtil = 1, 1, 90 }),
		cand("Gamer", "b2", "qwen", nil),
		cand("Laptop", "c3", "qwen", func(c *candidate) { c.AC = false }),
		cand("Gamer", "b2", "flint", nil),
	}
	cs, skipped := route(all, "qwen", "", false)
	if got := hosts(cs); len(got) != 3 || got[0] != "Gamer" || got[1] != "Laptop" || got[2] != "Desktop" || len(skipped) != 0 {
		t.Fatalf("order %v skipped %v", got, skipped)
	}
}

func TestRoutePausedAndPinned(t *testing.T) {
	all := []candidate{
		cand("Desktop", "a1", "qwen", nil),
		cand("Gamer", "b2", "qwen", func(c *candidate) { c.Accepting = false }),
	}
	cs, skipped := route(all, "qwen", "", false)
	if got := hosts(cs); len(got) != 1 || got[0] != "Desktop" || len(skipped) != 1 || skipped[0] != "Gamer" {
		t.Fatalf("paused: %v %v", got, skipped)
	}
	// pinned: a paused computer still answers when asked by name
	cs, _ = route(all, "qwen", "gamer", false)
	if got := hosts(cs); len(got) != 1 || got[0] != "Gamer" {
		t.Fatalf("pinned: %v", got)
	}
	if err := noRoute("qwen", []string{"Gamer"}); err == nil || err.Error() == "" {
		t.Fatal("noRoute")
	}
}

func TestRouteStoppedLastAndFuzzy(t *testing.T) {
	all := []candidate{
		cand("Desktop", "a1", "qwen3.8-flash-next", func(c *candidate) { c.Up, c.State = false, "stopped" }),
		cand("Gamer", "b2", "qwen3.8-flash-next", func(c *candidate) { c.Busy = 2 }),
		cand("NAS", "v9", "qwen3.8-flash", nil),
	}
	// exact names only for the gateway
	cs, _ := route(all, "qwen3.8-flash-next", "", false)
	if got := hosts(cs); len(got) != 2 || got[0] != "Gamer" || got[1] != "Desktop" {
		t.Fatalf("stopped last: %v", got)
	}
	// ask is fuzzy: an exact match beats a partial one
	cs, _ = route(all, "qwen3.8-flash", "", true)
	if got := hosts(cs); len(got) != 3 || got[0] != "NAS" {
		t.Fatalf("fuzzy: %v", got)
	}
	if cs, _ := route(all, "nope", "", true); len(cs) != 0 {
		t.Fatalf("no match: %v", cs)
	}
}

func TestRouteTieBreakStable(t *testing.T) {
	all := []candidate{cand("Zed", "z", "m", nil), cand("Amy", "b", "m", nil), cand("Bob", "a", "m", nil)}
	cs, _ := route(all, "m", "", false)
	if got := hosts(cs); got[0] != "Bob" || got[1] != "Amy" || got[2] != "Zed" {
		t.Fatalf("tie-break by host id: %v", got)
	}
}

func TestCandidatesOfAndSplitPin(t *testing.T) {
	ms := []modelServer{{Name: "8080", Up: true, Models: []struct{ ID, State string }{{"qwen", "loaded"}, {"llama3:8b", ""}}}}
	ld := nodeLoad{Accepting: true, AC: true}
	ld.GPUs = append(ld.GPUs, struct {
		Name    string `json:"name"`
		Util    int    `json:"util"`
		MemUsed int    `json:"mem_used"`
		MemTot  int    `json:"mem_total"`
	}{"3090", 40, 1, 2})
	ld.Servers = append(ld.Servers, struct {
		Name  string `json:"name"`
		Busy  int    `json:"busy"`
		Slots int    `json:"slots"`
	}{"8080", 1, 4})
	cs := candidatesOf(hostRef{ID: "x", Name: "Desktop"}, ms, ld)
	if len(cs) != 2 || cs[0].Busy != 1 || cs[0].Slots != 4 || cs[0].GPUUtil != 40 {
		t.Fatalf("candidates %+v", cs)
	}
	if h, m := splitPin(cs, "desktop:llama3:8b"); h != "Desktop" || m != "llama3:8b" {
		t.Fatalf("pin %q %q", h, m)
	}
	if h, m := splitPin(cs, "llama3:8b"); h != "" || m != "llama3:8b" { // an Ollama tag is not a host
		t.Fatalf("bare %q %q", h, m)
	}
	for _, code := range []int{404, 502, 503, 504} {
		if !retryable(code) {
			t.Fatal(code)
		}
	}
	if retryable(400) || retryable(200) {
		t.Fatal("400/200 must not retry")
	}
}

func TestParseVerdict(t *testing.T) {
	v, err := parseVerdict(`{"verdict":"fix","issues":["main.go: nil check missing"],"summary":"one bug"}`)
	if err != nil || v.Verdict != "fix" || len(v.Issues) != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	if v, err := parseVerdict("Sure!\n{\"verdict\":\"ok\",\"issues\":[],\"summary\":\"fine\"}\nThanks"); err != nil || v.Verdict != "ok" {
		t.Fatalf("wrapped: %+v %v", v, err)
	}
	if _, err := parseVerdict(`{"verdict":"maybe","issues":[],"summary":""}`); err == nil {
		t.Fatal("bad verdict accepted")
	}
	if _, err := parseVerdict("no json"); err == nil {
		t.Fatal("no json accepted")
	}
}

func TestReviewersFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "reviewers.txt")
	os.WriteFile(p, []byte("# best first\nqwen\n\n flint \nomni\n"), 0o644)
	if got := reviewersFile(p); got != "qwen,flint,omni" {
		t.Fatalf("%q", got)
	}
	if reviewersFile(p+".missing") != "" {
		t.Fatal("missing file")
	}
}
