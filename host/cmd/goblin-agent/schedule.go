package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Where the next agent goes (2026-12-13). Since the Overlord (2026-12-21): where the task is expected to be done right soonest, see elo.go.
// Without a model ranking: the strongest model first, the fastest place among equals,
// then down to weaker ones, over every computer on the network. Nothing about models, computers or counts is written down
// here: strength comes from the model's size (or the user's own list), speed is measured on each server with 1, 2, 4 ...
// agents at once, and places come from the server. A new computer takes part as soon as it has been measured.

// place: one model on one computer that an agent can be started on.
type place struct {
	Host, Kind, Server, Model string
	Used, Slots               int
	Home                      bool              // the Overlord's own computer
	Sig                       map[string]string // what the server says about itself: another program behind the same name shows here
}

func (p place) key() string { return p.Host + "|" + p.Server + "|" + p.Model }

// places: what agents can run on at this computer now (none: offline, on battery, paused, or somebody plays on it).
func (n nodeInfo) places() []place {
	if !n.Online || n.inUse() || (!n.Power.AC && n.Power.Battery >= 0) || (n.Load != nil && !n.Load.Accepting) {
		return nil
	}
	var out []place
	for _, r := range n.Room {
		for _, l := range n.Launchers {
			if l.Orchestrator || isCloud(l) || !strings.EqualFold(l.ModelID(), r.Model) || missing(l, n.Models) != "" {
				continue
			}
			p := place{Host: n.Name, Kind: l.Kind, Model: r.Model, Used: r.Used, Slots: max(r.Slots, 1), Home: n.Home}
			for _, m := range n.Models {
				for _, x := range m.Models {
					if p.Server == "" && !m.Manual && m.AliasOf == "" && strings.EqualFold(x.ID, r.Model) {
						p.Server = m.Name
						p.Sig = map[string]string{"kind": m.Kind, "file": x.File, "ctx": num(x.Ctx), "slots": num(x.Slots)}
					}
				}
			}
			out = append(out, p)
			break
		}
	}
	return out
}

func num(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// changed: not the server that was measured. A field one of them does not know (a sleeping server says less) proves nothing.
func changed(was, is map[string]string) bool {
	for k, v := range is {
		if w := was[k]; w != "" && v != "" && w != v {
			return true
		}
	}
	return false
}

func allPlaces(ns []nodeInfo) []place {
	var out []place
	for _, n := range ns {
		out = append(out, n.places()...)
	}
	return out
}

var sizeRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9.])(\d+(?:\.\d+)?)b(?:[^a-z0-9]|$)`)

// clearlyWorse: so many points below the best score on the short test that it is not luck any more (12 to 24 questions: two
// equal models easily end up 10 to 20 points apart).
const clearlyWorse = 25

// strength: higher is stronger. The user's own order (models.txt, best first) wins. Then come the models that did about as
// well as the best one on the short test (quiz.go), then the clearly worse ones, then those not tested yet; inside each of
// these groups the bigger one by name goes first (the same model on several computers is equal: speed decides there).
func strength(model string, order []string, k knowledge) float64 {
	for i, w := range order {
		if strings.EqualFold(w, model) {
			return 1e6 - float64(i)
		}
	}
	right, asked := map[string]int{}, map[string]int{}
	for key, q := range k.Quality {
		if q.Version == quizVersion {
			m := strings.ToLower(key[strings.LastIndex(key, "|")+1:])
			right[m], asked[m] = right[m]+q.Right, asked[m]+q.Asked
		}
	}
	percent := func(m string) float64 { return 100 * float64(right[m]) / float64(max(1, asked[m])) }
	best := 0.0
	for m := range asked {
		best = max(best, percent(m))
	}
	m := strings.ToLower(model)
	switch {
	case asked[m] == 0:
		return nameSize(model)
	case percent(m) < best-clearlyWorse:
		return 1e4 + nameSize(model)
	}
	return 2e4 + nameSize(model)
}

// nameSize: "35b" in a model's name = 35 (the active part "a3b" does not count), 0 = it does not say.
func nameSize(model string) float64 {
	v := 0.0
	for _, m := range sizeRE.FindAllStringSubmatch(model, -1) {
		if x, err := strconv.ParseFloat(m[1], 64); err == nil {
			v = max(v, x)
		}
	}
	return v
}

// speed: tokens a second that ONE agent gets when N work at the same time, as measured (N -> speed).
type speed struct {
	At    int64             `json:"at"`
	Curve map[int]float64   `json:"curve"`
	Sig   map[string]string `json:"sig,omitempty"`
}

// each: one agent's speed when n work here (0 = not measured).
func (s speed) each(n int) float64 {
	lo, hi := 0, 0
	for k := range s.Curve {
		if k <= n && k > lo {
			lo = k
		}
		if k >= n && (hi == 0 || k < hi) {
			hi = k
		}
	}
	switch {
	case lo == 0:
		return s.Curve[hi]
	case hi == 0: // more than measured: they share what there is
		return s.Curve[lo] * float64(lo) / float64(n)
	case lo == hi:
		return s.Curve[lo]
	}
	return s.Curve[lo] + (s.Curve[hi]-s.Curve[lo])*float64(n-lo)/float64(hi-lo)
}

// limit: fewer agents than the server says, learned from one that broke down there (a computer short of memory).
type limit struct {
	Max   int   `json:"max"`
	Until int64 `json:"until"`
}

type knowledge struct {
	Speeds  map[string]speed   `json:"speeds"`
	Limits  map[string]limit   `json:"limits"`
	Quality map[string]quality `json:"quality"`
	elo     eloView            // the model ranking for the task at hand (elo.go); not saved
}

func knowledgeFile() string { return filepath.Join(dir, "network.json") }

func loadKnowledge() knowledge {
	k := knowledge{}
	if b, err := os.ReadFile(knowledgeFile()); err == nil {
		json.Unmarshal(b, &k)
	}
	if k.Speeds == nil {
		k.Speeds = map[string]speed{}
	}
	if k.Quality == nil {
		k.Quality = map[string]quality{}
	}
	if k.Limits == nil {
		k.Limits = map[string]limit{}
	}
	return k
}

func changeKnowledge(f func(*knowledge)) {
	defer lock("network", 10*time.Second)()
	k := loadKnowledge()
	f(&k)
	b, _ := json.MarshalIndent(k, "", "  ")
	if tmp := knowledgeFile() + ".new"; os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, knowledgeFile())
	}
}

var held sync.Map // the lock files of this process

// lock: one goblin-agent at a time (an Overlord starts several agents at once, and each has to see the others).
func lock(name string, wait time.Duration) func() {
	p := filepath.Join(dir, name+".lock")
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
			f.Close()
			held.Store(p, true)
			done := make(chan bool)
			go func() { // a long one (measuring) shows that it is still there
				for {
					select {
					case <-done:
						return
					case <-time.After(20 * time.Second):
						os.Chtimes(p, time.Now(), time.Now())
					}
				}
			}()
			return func() {
				if _, mine := held.LoadAndDelete(p); mine {
					close(done)
					os.Remove(p)
				}
			}
		}
		if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > 60*time.Second {
			os.Remove(p) // left behind by one that died
		}
	}
	return func() {}
}

func modelOrder() []string {
	var out []string
	for _, x := range strings.Split(os.Getenv("GOBLIN_MODELS"), ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// nextPlace: the index of the place the next agent gets, -1 = everything is full. The primary computer's last place goes
// only when nothing else is left: the Overlord itself and the house use that model too. With a model ranking (elo.go) the
// place that is expected to finish the task first wins; without one, or with the user's own order of models, the strongest.
func nextPlace(ps []place, k knowledge, order []string, now time.Time) int {
	best := -1
	var top [4]float64
	byElo, slow := k.elo.ok && len(order) == 0, slowest(ps, k)
	for i, p := range ps {
		slots := p.Slots
		if l, ok := k.Limits[p.key()]; ok && now.UnixMilli() < l.Until {
			slots = min(slots, l.Max)
		}
		if p.Used >= slots {
			continue
		}
		v := [4]float64{1, strength(p.Model, order, k), k.Speeds[p.key()].each(p.Used + 1), 1}
		if byElo {
			each := v[2]
			if each <= 0 {
				each = slow
			}
			v[1], v[2] = 1, -k.elo.expected(p, each)
			if k.elo.lastResort(p, ps) {
				v[1], v[2] = 0, k.elo.chance(p) // among these the better one, however fast the other is
			}
		}
		if p.Home {
			v[3] = 0 // equally fast: the other computer, so the primary one stays free
		}
		if p.Home && p.Used == slots-1 {
			v[0] = 0
		}
		if best < 0 || slices.Compare(v[:], top[:]) > 0 {
			best, top = i, v
		}
	}
	return best
}

// nextPlaces: where the next n agents would go, one after the other.
func nextPlaces(ps []place, k knowledge, order []string, n int) []place {
	ps = slices.Clone(ps)
	var out []place
	for ; n > 0; n-- {
		i := nextPlace(ps, k, order, time.Now())
		if i < 0 {
			break
		}
		ps[i].Used++
		out = append(out, ps[i])
	}
	return out
}

// whereNext: for people and for the Overlord.
func whereNext(ps []place, level string, n int) string {
	k := knowledgeFor(level)
	s := ""
	for i, p := range nextPlaces(ps, k, modelOrder(), n) {
		if k.elo.ok && len(modelOrder()) == 0 {
			s += fmt.Sprintf("  %d. %s, %s: %s\n", i+1, p.Host, p.Model, k.elo.explain(p, ps, k.Speeds[p.key()].each(p.Used)))
			continue
		}
		sp := "speed not measured yet"
		if v := k.Speeds[p.key()].each(p.Used); v > 0 {
			sp = fmt.Sprintf("about %.0f tokens/s each with %d at work", v, p.Used)
		}
		s += fmt.Sprintf("  %d. %s, %s: %s\n", i+1, p.Host, p.Model, sp)
	}
	return s
}

// stale: the places to look at: unknown, another program than before, or a week old; only idle ones (a busy one would be
// measured too slow).
func stale(ps []place, k knowledge) []place {
	var out []place
	for _, p := range ps {
		s, ok := k.Speeds[p.key()]
		old := !ok || changed(s.Sig, p.Sig) || time.Since(time.UnixMilli(s.At)) > 7*24*time.Hour
		if (old || k.Quality[p.key()].Version != quizVersion) && (p.Used == 0 || p.Home && p.Used == 1) {
			out = append(out, p)
		}
	}
	return out
}

// measureLater: in the background, so that nobody waits for it.
func measureLater(ps []place) {
	if len(stale(ps, loadKnowledge())) == 0 {
		return
	}
	if self, err := os.Executable(); err == nil {
		c := exec.Command(self, "speeds")
		if c.Start() == nil {
			c.Process.Release()
		}
	}
}

// measure: what one agent gets with 1, 2, 4 ... agents at once, up to all places.
func measure(p place, h *hostRef) (speed, error) {
	one := func(i int) (float64, error) {
		body, _ := json.Marshal(map[string]any{"model": p.Model, "max_tokens": 400, "messages": []map[string]string{{"role": "user",
			"content": fmt.Sprintf("Task %d-%d. Explain, then write a Python program with tests that reads a log file, groups the lines by hour and reports unusual hours.", time.Now().UnixNano(), i)}}})
		ctx, stop := context.WithTimeout(context.Background(), 4*time.Minute)
		defer stop()
		t := time.Now()
		resp, err := rawCall(ctx, h, "POST", "/api/llm/"+url.PathEscape(p.Server)+"/v1/chat/completions", body)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var out struct {
			Usage struct {
				N int `json:"completion_tokens"`
			}
		}
		if resp.StatusCode != 200 || json.Unmarshal(b, &out) != nil || out.Usage.N < 50 {
			return 0, fmt.Errorf("%d %.200s", resp.StatusCode, b)
		}
		return float64(out.Usage.N) / time.Since(t).Seconds(), nil
	}
	if _, err := one(0); err != nil { // loads the model
		return speed{}, err
	}
	s := speed{At: time.Now().UnixMilli(), Curve: map[int]float64{}}
	for n := 1; ; n = min(n*2, p.Slots) {
		v := make([]float64, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() { defer wg.Done(); v[i], errs[i] = one(i) }()
		}
		wg.Wait()
		sum := 0.0
		for i := range n {
			if errs[i] != nil {
				return s, errs[i]
			}
			sum += v[i]
		}
		s.Curve[n] = sum / float64(n)
		if n >= p.Slots {
			return s, nil
		}
	}
}

// speeds [--force]: measure what is unknown, then print where the next agents would go.
func speedsCmd(all bool) {
	ps := allPlaces(gather(network()))
	todo := ps
	if !all {
		todo = stale(ps, loadKnowledge())
	}
	if len(todo) > 0 {
		unlock := lock("measure", 20*time.Minute)
		if !all {
			todo = stale(todo, loadKnowledge()) // another one may have done it meanwhile
		}
		var wg sync.WaitGroup
		for _, p := range todo {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if k := loadKnowledge(); changed(k.Speeds[p.key()].Sig, p.Sig) { // what was known is about another program
					fmt.Fprintf(os.Stderr, "%s on %s: the program behind it has changed, measuring again\n", p.Model, p.Host)
					changeKnowledge(func(k *knowledge) {
						delete(k.Speeds, p.key())
						delete(k.Quality, p.key())
						delete(k.Limits, p.key())
					})
				}
				s, err := measure(p, findHost(p.Host))
				s.Sig = p.Sig
				for _, now := range allPlaces(gather(network())) {
					if now.key() == p.key() && now.Used > p.Used {
						fmt.Fprintf(os.Stderr, "%s on %s: agents started meanwhile, measuring another time\n", p.Model, p.Host)
						return
					}
				}
				if len(s.Curve) == 0 {
					fmt.Fprintf(os.Stderr, "%s on %s: %v\n", p.Model, p.Host, err)
					return
				}
				changeKnowledge(func(k *knowledge) { k.Speeds[p.key()] = s })
				if loadKnowledge().Quality[p.key()].Version == quizVersion && !all {
					return // a model does not get better or worse by itself
				}
				q, err := examine(p, findHost(p.Host))
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s on %s: test not finished: %v\n", p.Model, p.Host, err)
					return
				}
				changeKnowledge(func(k *knowledge) { k.Quality[p.key()] = q })
			}()
		}
		wg.Wait()
		unlock()
	}
	k := loadKnowledge()
	for _, p := range ps {
		if q, ok := k.Quality[p.key()]; ok {
			fmt.Printf("test: %s on %s %d of %d right\n", p.Model, p.Host, q.Right, q.Asked)
		}
	}
	if level != "" || !knowledgeFor("").elo.ok {
		fmt.Print("The next agents would go to:\n" + whereNext(ps, level, 16))
		return
	}
	for _, l := range []string{"easy", "medium", "hard", "very-hard"} {
		fmt.Printf("The next agents for %s tasks would go to:\n%s", l, whereNext(ps, l, 6))
	}
}

// brokeDown: an agent was cut off there: for some hours not that many again.
func brokeDown(host string, id string) {
	for _, n := range gather(network()) {
		if n.Name != host {
			continue
		}
		cs, _ := chats(findHost(host))
		for _, c := range cs {
			if c.ID != id && c.Pane != id {
				continue
			}
			for _, p := range n.places2() {
				if p.Kind == c.Kind {
					changeKnowledge(func(k *knowledge) {
						m := max(p.Used-1, 0)
						if l, ok := k.Limits[p.key()]; ok && time.Now().UnixMilli() < l.Until {
							m = min(m, l.Max)
						}
						k.Limits[p.key()] = limit{Max: m, Until: time.Now().Add(6 * time.Hour).UnixMilli()}
					})
				}
			}
		}
	}
}

// places2: the same, also when its GPU looks busy with something else.
func (n nodeInfo) places2() []place {
	n.Load = nil
	return n.places()
}

// workFolder: where an agent puts its files on that computer: a folder the owner set apart for it (a root called "work"),
// else goblin-work in the home folder. cwd = where the chat starts ("" = the home folder).
func workFolder(roots []string) (cwd, folder string) {
	for _, r := range roots {
		if b := r[strings.LastIndexAny(r, `/\\`)+1:]; strings.EqualFold(b, "work") {
			return r, r
		}
	}
	if len(roots) == 0 {
		return "", "goblin-work in your home folder"
	}
	sep := "/"
	if strings.Contains(roots[0], `\`) {
		sep = `\`
	}
	return "", strings.TrimRight(roots[0], `/\\`) + sep + "goblin-work"
}

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

func slug(name string) string {
	s := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "worker:")
	s = strings.Trim(slugRE.ReplaceAllString(s, "-"), "-")
	if len(s) > 30 {
		s = strings.Trim(s[:30], "-")
	}
	if s == "" {
		s = "work"
	}
	return s
}

// bundle: a git project as one file, to take along to another computer.
func bundle(repo string) (data []byte, branch string) {
	git := func(a ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo}, a...)...).CombinedOutput()
		if err != nil {
			die("--repo %s: git %s: %s", repo, a[0], strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out))
	}
	branch = git("rev-parse", "--abbrev-ref", "HEAD")
	if branch == "HEAD" {
		die("--repo %s: not on a branch", repo)
	}
	if d := git("status", "--porcelain"); d != "" {
		fmt.Fprintln(os.Stderr, "goblin-agent: the project has changes that are not committed; the helper does not get those")
	}
	f, err := os.CreateTemp("", "goblin-*.bundle")
	if err != nil {
		die("%v", err)
	}
	f.Close()
	defer os.Remove(f.Name())
	git("bundle", "create", f.Name(), "HEAD", branch)
	data, err = os.ReadFile(f.Name())
	if err != nil {
		die("%v", err)
	}
	if len(data) > sendLimit {
		die("--repo %s is %d MB, too big to send (24 at most): start the helper where the project is: goblin-agent new HOST KIND ... FOLDER --why \"the project is too big to send\"", repo, len(data)>>20)
	}
	return data, branch
}

// sendRepo copies a git project to the helper's computer; the text for its prompt and how the work comes back.
func sendRepo(h *hostRef, repo, name, folder string) (text, back string) {
	data, branch := bundle(repo)
	var up struct{ Path string }
	if err := callRaw(h, "POST", "/api/upload?name="+url.QueryEscape(slug(name)+".bundle"), data, &up); err != nil {
		die("--repo %s: %v", repo, err)
	}
	s := slug(name)
	text = fmt.Sprintf(`

(From Goblin) The project is a git bundle on this computer: %s
Get it: git clone -b %s "%s" into a new folder %s (if that exists, add a number), then git checkout -b goblin/%s there. Work and test only in that folder, commit on that branch (set user.name and user.email in that folder if git asks).
When it is finished, in that folder: git bundle create ../%s.bundle %s..goblin/%s
End with a message of two or three sentences: what you did, the test result, and the full path of that new bundle file.`,
		up.Path, branch, up.Path, "goblin-"+s+" in "+folder, s, s, branch, s)
	back = fmt.Sprintf("Its work comes back like this: goblin-agent get %s \"<bundle path from its last message>\" /tmp/%s.bundle && git -C %s fetch /tmp/%s.bundle goblin/%s:goblin/%s   (then look at it, review, and merge)",
		h.Name, s, repo, s, s, s)
	return text, back
}
