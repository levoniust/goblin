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

// eloFor: the view for a task of this level ("" = medium).
func eloFor(level string) eloView {
	r, ok := loadRanking()
	return viewOf(r, ok, level)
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
func (v eloView) matches(p place) []eloEntry {
	var exact, samePC, anywhere []eloEntry
	for _, e := range v.r.Models {
		if !e.usable() || !strings.EqualFold(e.ModelID, p.Model) {
			continue
		}
		switch {
		case strings.EqualFold(e.PC, p.Host) && strings.EqualFold(e.ProgramID, p.Kind):
			exact = append(exact, e)
		case strings.EqualFold(e.PC, p.Host):
			samePC = append(samePC, e)
		default:
			anywhere = append(anywhere, e)
		}
	}
	for _, m := range [][]eloEntry{exact, samePC, anywhere} {
		if len(m) > 0 {
			return m
		}
	}
	return nil
}

// rating: the place's Elo; not rated yet = as low as the lowest rated model of the network (cautious until the
// automatic tests have rated it; then it takes its real place).
func (v eloView) rating(p place) (float64, bool) {
	if m := v.matches(p); len(m) > 0 {
		sum := 0.0
		for _, e := range m {
			sum += e.Rating
		}
		return sum / float64(len(m)), true
	}
	low, any := 0.0, false
	for _, e := range v.r.Models {
		if e.usable() && (!any || e.Rating < low) {
			low, any = e.Rating, true
		}
	}
	if !any {
		return v.target, false // nothing rated: every place equal, speed decides
	}
	return low, false
}

// chance: of getting a task of this level right (Elo against the task's rating).
func (v eloView) chance(p place) float64 {
	r, _ := v.rating(p)
	return 1 / (1 + math.Pow(10, (v.target-r)/eloScale))
}

// work: tokens one try takes with this model (it thinks a lot or little: from its own test runs), else the network's median.
func (v eloView) work(p place) float64 {
	of := func(es []eloEntry) []float64 {
		var w []float64
		for _, e := range es {
			for _, t := range e.Tasks {
				if t.Passed > 0 && t.Minutes > 0 && e.TPS > 0 {
					w = append(w, t.Minutes*60*e.TPS)
				}
			}
		}
		return w
	}
	w := of(v.matches(p))
	if len(w) == 0 {
		var all []eloEntry
		for _, e := range v.r.Models {
			if e.usable() {
				all = append(all, e)
			}
		}
		w = of(all)
	}
	if len(w) == 0 {
		return 10000
	}
	slices.Sort(w)
	return w[len(w)/2]
}

// expected: seconds until the task is expected to be done right at this place with one more agent there (each = that
// agent's tokens a second; 0 = not measured).
func (v eloView) expected(p place, each float64) float64 {
	return v.work(p) / each / max(v.chance(p), 0.01)
}

// pick: the index of the best free place by the Elo rule, -1 = none. free(i) says whether place i can take one more agent
// and what one agent would get there; lastHome marks the primary computer's last place (only when nothing else is left).
func (v eloView) pick(ps []place, each func(int) (float64, bool), lastHome func(int) bool) int {
	measured := []float64{}
	for i := range ps {
		if e, free := each(i); free && e > 0 {
			measured = append(measured, e)
		}
	}
	slowest := 1.0
	if len(measured) > 0 {
		slowest = slices.Min(measured)
	}
	best := -1
	var top [4]float64
	for i, p := range ps {
		e, free := each(i)
		if !free {
			continue
		}
		if e <= 0 {
			e = slowest // not measured yet: as slow as the slowest one
		}
		x := [4]float64{1, 1, -v.expected(p, e), 1}
		if lastHome(i) {
			x[0] = 0
		}
		if v.chance(p) < lowChance {
			x[1] = 0
		}
		if p.Home {
			x[3] = 0
		}
		if best < 0 || slices.Compare(x[:], top[:]) > 0 {
			best, top = i, x
		}
	}
	return best
}

// explain: one line about a place for people and the Overlord.
func (v eloView) explain(p place, each float64) string {
	r, rated := v.rating(p)
	how := fmt.Sprintf("Elo %.0f", r)
	if !rated {
		how = fmt.Sprintf("not rated yet (counted as %.0f)", r)
	}
	s := fmt.Sprintf("%s, %.0f%% chance on a %s task", how, 100*v.chance(p), v.level)
	if each > 0 {
		s += fmt.Sprintf(", about %.0f tokens/s each with %d at work, done in about %s", each, p.Used, dur(v.expected(p, each)))
	}
	if v.chance(p) < lowChance {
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
