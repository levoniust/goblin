package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// review (orchestrator v2, rec 3): a DIFFERENT model checks a worker's result: the task, the diff and the test output
// go in, a verdict comes out, forced into JSON by the model server's grammar (response_format json_schema):
//   {"verdict":"ok"|"fix","issues":["..."],"summary":"..."}
// Reviewer = --model M, else the first of GOBLIN_REVIEWERS (comma list, best first) that is not --not MODEL and is on
// the network. Exit 0 = ok, 4 = fix.
//   goblin-agent review --task "..." [--diff FILE|-] [--tests FILE] [--not WORKER_MODEL] [--model M]

var reviewSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"verdict": map[string]any{"type": "string", "enum": []string{"ok", "fix"}},
		"issues":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 10},
		"summary": map[string]any{"type": "string"},
	},
	"required": []string{"verdict", "issues", "summary"},
}

const reviewSystem = `You review another AI's work before it is accepted. Be strict but fair: only report real problems that ` +
	`matter (bugs, missed requirements, broken or missing tests, unsafe changes, things that contradict the task). ` +
	`Do not report style nits. verdict "ok" when the work does what the task asks and the tests pass; "fix" otherwise, ` +
	`with each issue as one short, concrete sentence (file and what to change). summary: one sentence.`

func readArg(path string, limit int) string {
	if path == "" {
		return ""
	}
	var b []byte
	var err error
	if path == "-" {
		b, err = io.ReadAll(io.LimitReader(os.Stdin, int64(limit)+1))
	} else {
		var f *os.File
		if f, err = os.Open(path); err == nil {
			b, err = io.ReadAll(io.LimitReader(f, int64(limit)+1))
			f.Close()
		}
	}
	if err != nil {
		die("%s: %v", path, err)
	}
	s := string(b)
	if len(s) > limit {
		s = s[:limit] + "\n[... cut: too long ...]"
	}
	return s
}

func pickReviewer(model, not string) []candidate {
	all := survey()
	if model != "" {
		pin := ""
		if i := strings.Index(model, "/"); i > 0 {
			pin, model = model[:i], model[i+1:]
		}
		cs, skipped := route(all, model, pin, true)
		if len(cs) == 0 {
			die("%v", noRoute(model, skipped))
		}
		return cs
	}
	list := os.Getenv("GOBLIN_REVIEWERS")
	if list == "" {
		die("no reviewer: pass --model M or set GOBLIN_REVIEWERS (best first, comma separated)")
	}
	for _, m := range strings.Split(list, ",") {
		m = strings.TrimSpace(m)
		if m == "" || (not != "" && (strings.EqualFold(m, not) || strings.Contains(strings.ToLower(not), strings.ToLower(m)))) {
			continue
		}
		if cs, _ := route(all, m, "", true); len(cs) > 0 {
			return cs
		}
	}
	die("no reviewer from GOBLIN_REVIEWERS (%s) other than %q is on the network", list, not)
	return nil
}

type verdict struct {
	Verdict string   `json:"verdict"`
	Issues  []string `json:"issues"`
	Summary string   `json:"summary"`
}

func parseVerdict(content string) (verdict, error) {
	var v verdict
	c := strings.TrimSpace(content)
	if i := strings.Index(c, "{"); i > 0 { // a model that still wrote something first
		c = c[i:]
	}
	if j := strings.LastIndex(c, "}"); j >= 0 {
		c = c[:j+1]
	}
	if err := json.Unmarshal([]byte(c), &v); err != nil {
		return v, err
	}
	if v.Verdict != "ok" && v.Verdict != "fix" {
		return v, fmt.Errorf("verdict %q", v.Verdict)
	}
	return v, nil
}

func review(task, diffPath, testsPath, not, model string) {
	if strings.TrimSpace(task) == "" {
		die(`review --task "what the worker was asked to do" [--diff FILE|-] [--tests FILE] [--not MODEL] [--model M]`)
	}
	user := "TASK:\n" + task + "\n\nDIFF:\n" + orNone(readArg(diffPath, 60000)) + "\n\nTEST OUTPUT:\n" + orNone(readArg(testsPath, 12000))
	cs := pickReviewer(model, not)
	msgs := []map[string]string{{"role": "system", "content": reviewSystem}, {"role": "user", "content": user}}
	resp, used, err := tryRoute(context.Background(), cs, "chat/completions", func(c candidate) []byte {
		b, _ := json.Marshal(map[string]any{"model": c.Model, "messages": msgs, "stream": false, "temperature": 0.2,
			"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "review", "schema": reviewSchema}}})
		return b
	}, func(c candidate) { fmt.Fprintf(os.Stderr, "(review by %s on %s)\n", c.Model, c.Host) })
	if err != nil {
		die("%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		die("%s on %s: %d %s", used.Model, used.Host, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	json.Unmarshal(data, &out)
	if len(out.Choices) == 0 {
		die("no answer from %s", used.Model)
	}
	v, err := parseVerdict(out.Choices[0].Message.Content)
	if err != nil {
		die("%s did not return a verdict (%v): %.300s", used.Model, err, out.Choices[0].Message.Content)
	}
	b, _ := json.Marshal(map[string]any{"verdict": v.Verdict, "issues": v.Issues, "summary": v.Summary, "reviewer": used.Model + " on " + used.Host})
	fmt.Println(string(b))
	if v.Verdict == "fix" {
		os.Exit(4)
	}
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none given)"
	}
	return s
}
