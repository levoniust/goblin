package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
)

// review (orchestrator v2, rec 3): a DIFFERENT model checks a worker's result: the task, the diff and the test output
// go in, a verdict comes out, forced into JSON by the model server's grammar (response_format json_schema):
//   {"verdict":"ok"|"fix","issues":["..."],"summary":"..."}
// Reviewer = --model M, else picked from what is on the network right now (reviewers()). "same_model": true in the
// answer means only the worker's own model was there: a fresh look, but not a second opinion. Exit 0 = ok, 4 = fix.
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

// sameModel: a and b name the same model ("Host/x", "goblin/x" and partial names count).
func sameModel(a, b string) bool {
	a, b = strings.ToLower(a[strings.LastIndex(a, "/")+1:]), strings.ToLower(b[strings.LastIndex(b, "/")+1:])
	return a != "" && b != "" && (strings.Contains(a, b) || strings.Contains(b, a))
}

// reviewers: who can review, best first, from the live network: the names in prefer (GOBLIN_REVIEWERS, optional; ones
// that are gone are skipped), then other models than the worker's (a house model first, then loaded and idle ones),
// then the worker's own model with a fresh context. Never a manual or stopped model.
func reviewers(all []candidate, not string, prefer []string) []candidate {
	rank := func(c candidate) int {
		if sameModel(c.Model, not) {
			return 1000
		}
		for i, p := range prefer {
			if sameModel(c.Model, p) {
				return i
			}
		}
		return 500
	}
	var out []candidate
	for _, c := range all {
		if c.Manual || !c.usable() || !c.Accepting {
			continue
		}
		c.Score = score(c, c.Model, false)
		if c.Preferred {
			c.Score += 200
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := rank(out[i]), rank(out[j]); a != b {
			return a < b
		}
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].host.ID < out[j].host.ID
	})
	return out
}

func pickReviewer(model, not string) []candidate {
	all := survey()
	if model == "" || model == "auto" {
		cs := reviewers(all, not, strings.FieldsFunc(os.Getenv("GOBLIN_REVIEWERS"), func(r rune) bool { return r == ',' || r == ' ' }))
		if len(cs) == 0 {
			die("no model on the network can review right now (goblin-agent nodes)")
		}
		return cs
	}
	pin := ""
	if i := strings.Index(model, "/"); i > 0 {
		pin, model = model[:i], model[i+1:]
	}
	cs, skipped := route(all, model, pin, true)
	cs = slices.DeleteFunc(cs, func(c candidate) bool { return c.Manual })
	if len(cs) == 0 {
		die("%v (leave --model out to let Goblin pick)", noRoute(model, skipped, all...))
	}
	return cs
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
	var v verdict
	var used candidate
	var err error
	for i, c := range fitting(cs, len(user)) { // a reviewer that fails, can't take the size or gives no verdict: the next one
		if i == 4 {
			break
		}
		if v, err = reviewWith(c, msgs); err == nil {
			used = c
			break
		}
		fmt.Fprintf(os.Stderr, "(%v)\n", err)
	}
	if err != nil {
		die("no reviewer gave a verdict")
	}
	b, _ := json.Marshal(map[string]any{"verdict": v.Verdict, "issues": v.Issues, "summary": v.Summary, "reviewer": used.Model + " on " + used.Host,
		"same_model": sameModel(used.Model, not)})
	fmt.Println(string(b))
	if v.Verdict == "fix" {
		os.Exit(4)
	}
}

func reviewWith(c candidate, msgs []map[string]string) (v verdict, err error) {
	resp, _, err := tryRoute(context.Background(), []candidate{c}, "chat/completions", func(c candidate) []byte {
		b, _ := json.Marshal(map[string]any{"model": c.Model, "messages": msgs, "stream": false, "temperature": 0.2,
			"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "review", "schema": reviewSchema}}})
		return b
	}, func(c candidate) { fmt.Fprintf(os.Stderr, "(review by %s on %s)\n", c.Model, c.Host) })
	if err != nil {
		return v, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return v, fmt.Errorf("%s on %s: %d %.300s", c.Model, c.Host, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	json.Unmarshal(data, &out)
	if len(out.Choices) == 0 {
		return v, fmt.Errorf("no answer from %s on %s", c.Model, c.Host)
	}
	if v, err = parseVerdict(out.Choices[0].Message.Content); err != nil {
		return v, fmt.Errorf("%s on %s did not return a verdict (%v): %.300s", c.Model, c.Host, err, out.Choices[0].Message.Content)
	}
	return v, nil
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(none given)"
	}
	return s
}
