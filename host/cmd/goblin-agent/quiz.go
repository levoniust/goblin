package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// A short test for a model nobody ranked yet (2026-12-13): the size in a name says little about what a model can do. Every
// model gets the same questions (fixed seed), of the kind an agent needs: follow code, keep books, apply several rules at
// once, call a tool exactly. The answers are worked out here, no model judges another.

const quizVersion = 2 // a new number = every model is tested again

const quizRounds = 2 // the same questions again: one unlucky answer should not decide who is stronger

type puzzle struct {
	text string
	ok   func(answer string) bool
}

var answerRE = regexp.MustCompile(`(?i)ANSWER:\**\s*(.+)`)

// finalAnswer: what follows the last "ANSWER:".
func finalAnswer(s string) string {
	m := answerRE.FindAllStringSubmatch(s, -1)
	if len(m) == 0 {
		return ""
	}
	return strings.Trim(strings.TrimSpace(m[len(m)-1][1]), "*` .")
}

var numberRE = regexp.MustCompile(`-?\d+`)

// exactly: the same words in the same order; when the answer is only numbers, the numbers count ("Ana 25, Ben 120" is fine).
func exactly(want string) func(string) bool {
	clean := func(s string) string {
		return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(s, ",", " ")), " "))
	}
	numbers := strings.Trim(want, "-0123456789 ") == ""
	return func(a string) bool {
		if numbers {
			a = strings.Join(numberRE.FindAllString(strings.ReplaceAll(a, "\u2212", "-"), -1), " ")
		}
		return clean(a) == clean(want)
	}
}

func quiz() []puzzle {
	r := rand.New(rand.NewSource(1))
	var qs []puzzle
	for i := range 3 { // follow code
		a, b, n := 3+r.Intn(9), 5+r.Intn(20), 9+3*i
		x, y, hits := a, b, 0
		for k := 1; k <= n; k++ {
			if (x+k)%3 == 0 {
				x, y = y+k, x-2
				hits++
			} else if y%2 == 0 {
				y = y/2 + x
			} else {
				x = (x*3 + k) % 47
			}
		}
		qs = append(qs, puzzle{fmt.Sprintf(`What does this Python program print?
x, y, hits = %d, %d, 0
for k in range(1, %d):
    if (x + k) %% 3 == 0:
        x, y = y + k, x - 2
        hits += 1
    elif y %% 2 == 0:
        y = y // 2 + x
    else:
        x = (x * 3 + k) %% 47
print(x, y, hits)`, a, b, n+1), exactly(fmt.Sprintf("%d %d %d", x, y, hits))})
	}
	for i := range 3 { // keep books
		names := []string{"Ana", "Ben", "Cho", "Dee"}
		bal := map[string]int{}
		for _, n := range names {
			bal[n] = 100
		}
		var l []string
		refused := 0
		for k := range 16 + 6*i {
			f, t, v := names[r.Intn(4)], names[r.Intn(4)], 10+5*r.Intn(14)
			if f == t {
				t = names[(slices.Index(names, f)+1)%4]
			}
			l = append(l, fmt.Sprintf("%d. %s pays %s %d", k+1, f, t, v))
			if bal[f] < v {
				refused++
				bal[f] -= 5
				continue
			}
			bal[f] -= v
			bal[t] += v
		}
		qs = append(qs, puzzle{"Ana, Ben, Cho and Dee each start with 100. Work through the payments in order. A payment larger than what the payer has at that moment " +
			"is refused: no money moves, but the payer loses a fee of 5 (a balance may become negative that way).\n" + strings.Join(l, "\n") +
			"\nGive the final balances of Ana, Ben, Cho and Dee and the number of refused payments: five numbers in that order.",
			exactly(fmt.Sprintf("%d %d %d %d %d", bal["Ana"], bal["Ben"], bal["Cho"], bal["Dee"], refused))})
	}
	for i := range 3 { // several rules at once
		type job struct {
			name      string
			size, age int
			urgent    bool
		}
		var js []job
		for k := range 9 + 2*i {
			js = append(js, job{string(rune('A'+k)) + fmt.Sprint(r.Intn(90)+10), 1 + r.Intn(9), r.Intn(6), r.Intn(3) == 0})
		}
		var l []string
		for _, j := range js {
			l = append(l, fmt.Sprintf("%s: size %d, age %d, %s", j.name, j.size, j.age, map[bool]string{true: "urgent", false: "normal"}[j.urgent]))
		}
		var keep []job
		for _, j := range js {
			if j.urgent || j.size >= 3 && j.size != 5 {
				keep = append(keep, j)
			}
		}
		sort.SliceStable(keep, func(a, b int) bool {
			x, y := keep[a], keep[b]
			if x.urgent != y.urgent {
				return x.urgent
			}
			if x.age != y.age {
				return x.age > y.age
			}
			if x.size != y.size {
				return x.size < y.size
			}
			return x.name > y.name
		})
		var out []string
		for _, j := range keep {
			out = append(out, j.name)
		}
		qs = append(qs, puzzle{"Jobs:\n" + strings.Join(l, "\n") + "\nLeave out every normal job with a size below 3 or of exactly 5. Order the rest: urgent ones first; then the higher age first; " +
			"then the smaller size first; still equal: names in reverse alphabetical order. List the names, separated by spaces.", exactly(strings.Join(out, " "))})
	}
	for i := range 3 { // call a tool
		h, m, days := 6+r.Intn(12), 5*r.Intn(12), []string{"mon", "thu"}
		rooms := [][]string{{"kitchen", "hall"}, {"study", "attic"}, {"garage", "porch"}}[i]
		lv := 10 + r.Intn(80)
		want := map[string]any{"tool": "set_schedule", "args": map[string]any{"rooms": rooms, "days": days, "start": fmt.Sprintf("%02d:%02d", h, m),
			"end": fmt.Sprintf("%02d:%02d", h+2, m), "level": lv, "dry_run": false}}
		w, _ := json.Marshal(want)
		qs = append(qs, puzzle{fmt.Sprintf(`You can call one tool: set_schedule(rooms: list of lower-case strings, days: list of "mon".."sun", start: "HH:MM", end: "HH:MM", level: integer percent, dry_run: boolean).
Request: "The %s and the %s, please, not the bedroom after all. Mondays and Wednesdays. No, wait: Mondays and Thursdays. Two hours starting at %d:%02d. I said %d percent before but make that %d. Do it for real."
Give the call as one line of JSON with exactly the keys "tool" and "args" (args with all six parameters, rooms and days in the order they were named).`, rooms[0], rooms[1], h, m, lv+7, lv),
			func(a string) bool {
				var got, exp any
				i, j := strings.Index(a, "{"), strings.LastIndex(a, "}")
				if i < 0 || j < i || json.Unmarshal([]byte(a[i:j+1]), &got) != nil {
					return false
				}
				json.Unmarshal(w, &exp)
				g, _ := json.Marshal(got)
				e, _ := json.Marshal(exp)
				return string(g) == string(e)
			}})
	}
	return qs
}

// quality of a model: percent right. Unanswered for a reason that is not the model's (server gone, out of time) = not counted.
type quality struct {
	At      int64    `json:"at"`
	Version int      `json:"version"`
	Right   int      `json:"right"`
	Asked   int      `json:"asked"`
	Percent float64  `json:"percent"`
	Wrong   []string `json:"wrong,omitempty"` // question number: what it answered
}

const quizTime = 10 * time.Minute

func examine(p place, h *hostRef) (quality, error) {
	qs := quiz()
	ctx, stop := context.WithTimeout(context.Background(), quizTime)
	defer stop()
	var mu sync.Mutex
	var wg sync.WaitGroup
	q := quality{Version: quizVersion}
	var last error
	todo := make(chan int, quizRounds*len(qs)) // in this order: a slow model gets at least through the first round
	for i := range cap(todo) {
		todo <- i
	}
	close(todo)
	one := func(i int) {
		x := qs[i%len(qs)]
		a, err := askOnce(ctx, p, h, x.text+"\n\nThink it through, then end with one line: ANSWER: <only the answer>", 8000)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			last = err
			return
		}
		q.Asked++
		if x.ok(finalAnswer(a)) {
			q.Right++
		} else {
			q.Wrong = append(q.Wrong, fmt.Sprintf("%d: %.80s", i%len(qs)+1, finalAnswer(a)))
		}
	}
	for range max(1, p.Slots) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range todo {
				one(i)
			}
		}()
	}
	wg.Wait()
	if q.Asked < len(qs)/2 {
		return q, fmt.Errorf("only %d of %d questions answered: %v", q.Asked, len(qs), last)
	}
	q.At, q.Percent = time.Now().UnixMilli(), 100*float64(q.Right)/float64(q.Asked)
	return q, nil
}

func askOnce(ctx context.Context, p place, h *hostRef, text string, tokens int) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": p.Model, "max_tokens": tokens, "temperature": 0.3, "messages": []map[string]string{{"role": "user", "content": text}}})
	resp, err := rawCall(ctx, h, "POST", "/api/llm/"+url.PathEscape(p.Server)+"/v1/chat/completions", body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			Message struct{ Content string }
		}
	}
	if resp.StatusCode != 200 || json.Unmarshal(b, &out) != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("%d %.200s", resp.StatusCode, b)
	}
	return out.Choices[0].Message.Content, nil
}
