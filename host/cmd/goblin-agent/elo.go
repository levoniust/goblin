package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Elo-aware placement (Overlord, 2026-12-21). The user's rule: an agent goes where its task is expected to be FINISHED soonest:
// the time one try takes there, divided by the chance that the model gets this kind of task right. The chance comes from the
// model ranking (the Elo test rates models and its tasks on one scale); how hard the task is, the Overlord says (--level).
// Nothing about computers or models is written here: every place the network offers takes part, and a place whose chance is
// very low gets work only when every better place is full.

// levels: how hard a task is, mapped onto the ranking's own task ratings (a share of the way from its easiest to its hardest).
var levels = map[string]float64{"easy": 0, "medium": 0.5, "hard": 0.75, "very-hard": 1}

// levelHelp: said to the Overlord, which rates every task.
const levelHelp = "--level easy (one small, clear change), medium (a normal task: several steps, some searching), " +
	"hard (precise rules, or bugs nobody has pointed at) or very-hard (a real puzzle, or many parts that must all fit)."

const (
	lowChance  = 0.3   // below this a place is a last resort
	eloScale   = 400.0 // the ranking's scale (Bradley-Terry, base 10)
	rankingAge = 10 * time.Minute
)

type eloTask struct {
	Task    string  `json:"task"`
	Rating  float64 `json:"rating"`
	Passed  int     `json:"passed"`
	Tries   int     `json:"tries"`
	Minutes float64 `json:"minutes"`
}

type eloEntry struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	PC        string    `json:"pc"`
	ModelID   string    `json:"model_id"`
	ProgramID string    `json:"program_id"`
	Rating    float64   `json:"rating"`
	TPS       float64   `json:"tokens_per_second"`
	Tested    int64     `json:"tested"`
	Tasks     []eloTask `json:"tasks"`
}

type ranking struct {
	Models []eloEntry `json:"models"`
	Tasks  []eloTask  `json:"tasks"`
}

// eloView: the ranking as the scheduler uses it for one task. ok = there is a ranking with tasks to compare with.
type eloView struct {
	ok     bool
	level  string
	target float64 // the task rating this task is compared with
	r      ranking
	quiz   map[string]float64 // model (lower case) -> share of the short quiz it got right
}

// loadRanking: from the computer that keeps it (any one that answers /api/ranking), kept for a few minutes; an old copy
// when none answers.
func loadRanking() (ranking, bool) {
	cache := filepath.Join(dir, "ranking-cache.json")
	var r ranking
	if fi, err := os.Stat(cache); err == nil && time.Since(fi.ModTime()) < rankingAge {
		if b, err := os.ReadFile(cache); err == nil && json.Unmarshal(b, &r) == nil && len(r.Tasks) > 0 {
			return r, true
		}
	}
	if nv, err := tryNetwork(); err == nil {
		for _, x := range nv.Hosts {
			var got ranking
			if h := x.hostRef; x.Online && call(&h, "GET", "/api/ranking", nil, &got) == nil && len(got.Tasks) > 0 {
				if b, err := json.Marshal(got); err == nil {
					os.WriteFile(cache, b, 0o600)
				}
				return got, true
			}
		}
	}
	if b, err := os.ReadFile(cache); err == nil && json.Unmarshal(b, &r) == nil && len(r.Tasks) > 0 {
		return r, true
	}
	return ranking{}, false
}

// knowledgeFor: what is known about the network, with the ranking as seen from a task of this level ("" = medium).
func knowledgeFor(level string) knowledge {
	k := loadKnowledge()
	r, ok := loadRanking()
	k.elo = viewOf(r, ok, level)
	k.elo.quiz = quizShares(k)
	return k
}

func quizShares(k knowledge) map[string]float64 {
	right, asked := map[string]int{}, map[string]int{}
	for key, q := range k.Quality {
		if q.Version == quizVersion && q.Asked > 0 {
			m := strings.ToLower(key[strings.LastIndex(key, "|")+1:])
			right[m], asked[m] = right[m]+q.Right, asked[m]+q.Asked
		}
	}
	out := map[string]float64{}
	for m, n := range asked {
		out[m] = float64(right[m]) / float64(n)
	}
	return out
}

// levelOf: the level as typed, in its one spelling; "" = not a level.
func levelOf(s string) string {
	s = strings.NewReplacer(" ", "-", "_", "-").Replace(strings.ToLower(strings.TrimSpace(s)))
	if s == "veryhard" {
		s = "very-hard"
	}
	if _, ok := levels[s]; ok {
		return s
	}
	return ""
}

func viewOf(r ranking, ok bool, level string) eloView {
	if level == "" {
		level = "medium"
	}
	v := eloView{ok: ok && len(r.Tasks) > 0, level: level, r: r}
	if !v.ok {
		return v
	}
	var ts []float64
	for _, t := range r.Tasks {
		ts = append(ts, t.Rating)
	}
	slices.Sort(ts)
	q := levels[level]
	pos := q * float64(len(ts)-1) // the level's spot between the easiest and the hardest task, rated on the same scale
	lo := int(math.Floor(pos))
	hi := min(lo+1, len(ts)-1)
	v.target = ts[lo] + (ts[hi]-ts[lo])*(pos-float64(lo))
	return v
}

// usable: entries that stand for a model on a computer of this network (not old settings, not cloud comparisons).
func (e eloEntry) usable() bool { return e.ModelID != "" && e.Kind != "old" && e.Kind != "comparison" }

// matches: the entries that best stand for this place: the same model and program on the same computer; else the same model
// on that computer; else the same model anywhere (a model is about as good on another computer; speed is measured apart).
// Entries that did every task go before those still being tested.
func (v eloView) matches(p place) []eloEntry {
	var in [6][]eloEntry
	for _, e := range v.r.Models {
		if !e.usable() || !strings.EqualFold(e.ModelID, p.Model) {
			continue
		}
		n := 2
		if strings.EqualFold(e.PC, p.Host) {
			n = 1
			if strings.EqualFold(e.ProgramID, p.Kind) {
				n = 0
			}
		}
		if len(e.Tasks) < len(v.r.Tasks) {
			n += 3
		}
		in[n] = append(in[n], e)
	}
	for _, m := range in {
		if len(m) > 0 {
			return m
		}
	}
	return nil
}

func mean(es []eloEntry) float64 {
	sum := 0.0
	for _, e := range es {
		sum += e.Rating
	}
	return sum / float64(len(es))
}

// rating: the place's Elo. Not tested yet: the rating of the tested model that did about as well on the short quiz every
// new model gets (quiz.go), so a new computer is used at once; no quiz either: the lowest rating there is.
func (v eloView) rating(p place) (float64, bool) {
	if m := v.matches(p); len(m) > 0 {
		return mean(m), true
	}
	low, near, dist := math.Inf(1), 0.0, math.Inf(1)
	mine, asked := v.quiz[strings.ToLower(p.Model)]
	for _, e := range v.r.Models {
		if !e.usable() {
			continue
		}
		low = min(low, e.Rating)
		if q, ok := v.quiz[strings.ToLower(e.ModelID)]; ok && asked {
			if d := math.Abs(q - mine); d < dist || d == dist && e.Rating < near {
				near, dist = e.Rating, d
			}
		}
	}
	switch {
	case !math.IsInf(dist, 1):
		return near, false
	case !math.IsInf(low, 1):
		return low, false
	}
	return v.target, false // nothing tested at all: every place equal, speed decides
}

// chance: of getting a task of this level right (Elo against the task's rating).
func (v eloView) chance(p place) float64 {
	r, _ := v.rating(p)
	return 1 / (1 + math.Pow(10, (v.target-r)/eloScale))
}

func median(w []float64) float64 {
	slices.Sort(w)
	if n := len(w); n%2 == 0 {
		return (w[n/2-1] + w[n/2]) / 2
	}
	return w[len(w)/2]
}

// tokens: what one try at this task took (0 = it never got it right: a try that ran into the time limit says nothing).
func (e eloEntry) tokens(task string) float64 {
	for _, t := range e.Tasks {
		if t.Task == task && t.Passed > 0 {
			return t.Minutes * 60 * e.TPS
		}
	}
	return 0
}

// work: tokens one try takes with this model. What such a task usually takes, times how wordy this model is compared with
// the others on the SAME tasks (one that only passed the easy ones must not look quick because of that).
func (v eloView) work(p place) float64 {
	typical, near, dist := map[string]float64{}, 10000.0, math.Inf(1)
	for _, t := range v.r.Tasks {
		var w []float64
		for _, e := range v.r.Models {
			if x := e.tokens(t.Task); x > 0 && e.usable() {
				w = append(w, x)
			}
		}
		if len(w) == 0 {
			continue
		}
		typical[t.Task] = median(w)
		if d := math.Abs(t.Rating - v.target); d < dist {
			near, dist = typical[t.Task], d
		}
	}
	var wordy []float64
	for _, e := range v.matches(p) {
		for task, usual := range typical {
			if x := e.tokens(task); x > 0 {
				wordy = append(wordy, x/usual)
			}
		}
	}
	if len(wordy) == 0 {
		return near
	}
	return near * median(wordy)
}

// expected: seconds until the task is expected to be done right at this place with one more agent there (each = that
// agent's tokens a second; 0 = not measured).
func (v eloView) expected(p place, each float64) float64 {
	return v.work(p) / each / max(v.chance(p), 0.01)
}

// lastResort: a place that will probably fail this task, while others on the network have a real chance (idle or not).
func (v eloView) lastResort(p place, ps []place) bool {
	best := 0.0
	for _, x := range ps {
		best = max(best, v.chance(x))
	}
	c := v.chance(p)
	return c < lowChance && c < best/2
}

// slowest: the lowest measured speed, taken for a place that is not measured yet.
func slowest(ps []place, k knowledge) float64 {
	low := math.Inf(1)
	for _, p := range ps {
		if e := k.Speeds[p.key()].each(p.Used + 1); e > 0 {
			low = min(low, e)
		}
	}
	if math.IsInf(low, 1) {
		return 1
	}
	return low
}

// explain: one line about a place that just got an agent, for people and the Overlord.
func (v eloView) explain(p place, ps []place, each float64) string {
	r, tested := v.rating(p)
	s := fmt.Sprintf("Elo %.0f", r)
	if !tested {
		s = fmt.Sprintf("not tested yet, counted as Elo %.0f", r)
	}
	s += fmt.Sprintf(", %.0f%% chance", 100*v.chance(p))
	if each > 0 {
		s += fmt.Sprintf(", about %.0f tokens/s each with %d at work, right after about %s", each, p.Used, dur(v.expected(p, each)))
	} else {
		s += ", speed not measured yet"
	}
	if v.lastResort(p, ps) {
		s += " (last resort)"
	}
	return s
}

func dur(secs float64) string {
	switch {
	case secs < 90:
		return fmt.Sprintf("%.0f s", secs)
	case secs < 5400:
		return fmt.Sprintf("%.0f min", secs/60)
	}
	return fmt.Sprintf("%.1f h", secs/3600)
}
