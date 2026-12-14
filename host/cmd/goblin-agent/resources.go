package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The orchestrator saw three free places on another computer and still gave a job of several parts to one helper
// (2026-12-13). So `plan` tells it, at the moment it decides, who has room now.

// inUse: somebody is using this computer's GPU for something else (a game): no request runs on its models, yet it is busy.
// Not asked of the hub: that is the primary computer, which also does other work of the house (pictures, speech).
func (n nodeInfo) inUse() bool {
	if n.Load == nil || n.Hub {
		return false
	}
	for _, s := range n.Load.Servers {
		if s.Busy > 0 {
			return false
		}
	}
	for _, g := range n.Load.GPUs {
		if g.Util >= 50 {
			return true
		}
	}
	return false
}

// place: what a helper started on this computer now would run on (kind "" = no room, or leave it alone).
type place struct {
	Host, Kind, Model string
	Used, Free        int
	Hub               bool
}

func (n nodeInfo) place() place {
	if !n.Online || n.inUse() || (!n.Power.AC && n.Power.Battery >= 0) || (n.Load != nil && !n.Load.Accepting) {
		return place{}
	}
	for _, r := range n.Room {
		for _, l := range n.Launchers {
			if r.Free > 0 && !l.Orchestrator && strings.EqualFold(l.ModelID(), r.Model) && missing(l, n.Models) == "" {
				return place{n.Name, l.Kind, r.Model, r.Used, r.Free, n.Hub}
			}
		}
	}
	return place{}
}

// pickPlace: the computer with the fewest agents at work, another one before the primary when they are equal. Only
// computers with the primary's model, and none where a helper of this job broke down (avoid), so a job is not quietly done by a weaker one (a small model is for who names it).
func pickPlace(ns []nodeInfo, avoid []string) (host, kind string) {
	house := ""
	for _, n := range ns {
		if n.Hub && len(n.Room) > 0 {
			house = n.Room[0].Model
		}
	}
	var best place
	for _, n := range ns {
		p := n.place()
		if p.Kind == "" || slices.Contains(avoid, p.Host) || (house != "" && !strings.EqualFold(p.Model, house)) {
			continue
		}
		if best.Kind == "" || p.Used < best.Used || (p.Used == best.Used && best.Hub) {
			best = p
		}
	}
	return best.Host, best.Kind
}

func whoCanHelp(ns []nodeInfo) string {
	var l []string
	for _, n := range ns {
		if p := n.place(); p.Kind != "" {
			l = append(l, fmt.Sprintf("%s (%s, %s): %d", p.Host, p.Kind, p.Model, p.Free))
		}
	}
	if len(l) == 0 {
		return ""
	}
	return "Room for helpers now: " + strings.Join(l, "; ") + ".\n" +
		"Does a step cover several big things that can be done apart? Then run plan again with one step for each, " +
		"and start one helper for each at the same time:\n" +
		"  goblin-agent new any \"<name>\" --send <file it needs> --prompt \"<task>\"   (Goblin picks the computer, the files go with it)\n" +
		"One helper for a small job, or when each part needs the one before it. Changing a project's code: new HOST KIND ... where the project is.\n"
}

// moreHelpers: one helper is at work on this job. Is there more that could start now?
func moreHelpers() {
	if b := job(); os.Getenv("GOBLIN_KIND") != "orchestrator" || b == nil || b.openSteps() == "" || boardState().Helpers != 1 {
		return
	}
	if host, _ := pickPlace(gather(network()), troubled()); host != "" {
		fmt.Fprintf(os.Stderr, "There is room for more (next: %s). If another part does not need this one's result, start it now too, before you wait: goblin-agent new any ...\n", host)
	}
}

// onePiece: "" = go ahead. The orchestrator's first helper of a job, started by name while another computer has room, needs
// a reason. Advice did not work: with the same text as a hint it gave three separate files to one helper (2026-12-13).
func onePiece(host string, helpers int, ns []nodeInfo) string {
	var others []string
	for _, n := range ns {
		if p := n.place(); p.Kind != "" && p.Host != host {
			others = append(others, fmt.Sprintf("%s: %d", p.Host, p.Free))
		}
	}
	if helpers > 0 || len(others) == 0 {
		return ""
	}
	return "Not started yet: is this really one piece? Other computers have room too (" + strings.Join(others, "; ") + ").\n" +
		"- It has parts that can be done apart and are each real work (five minutes or more): split it. Run plan again with one step for each, then one " +
		"`goblin-agent new any \"<name>\" --send <file> --prompt \"<task>\"` for each, all before you wait. At the end you or one more helper put the parts together.\n" +
		"- It is small (all of it in a few minutes: splitting would only make it slower), or one change in one project, or each part needs the one before it, or it must run here: the same command again with --why \"<reason>\"."
}

// troubled: the computers where a helper of this job broke down.
func troubled() []string {
	if job() == nil {
		return nil
	}
	h, path := ownBoard()
	var b struct {
		Updates []struct{ Text string }
	}
	call(h, "GET", path, nil, &b)
	var out []string
	for _, u := range b.Updates { // the helper's own state is gone once it is stopped, the news stays
		if x, ok := strings.CutPrefix(u.Text, "The helper on "); ok {
			if host, _, ok := strings.Cut(x, " ran into trouble"); ok {
				out = append(out, host)
			}
		}
	}
	return out
}

// boardHelpers: how many helpers this job has had.
func boardHelpers() int {
	h, path := ownBoard()
	var b struct{ Helpers []jobHelper }
	if call(h, "GET", path, nil, &b) != nil {
		return 1 // can't tell: never in the way
	}
	return len(b.Helpers)
}

// sendAll copies files to a computer and returns the lines for the helper's prompt.
func sendAll(h *hostRef, files []string) string {
	s := "\n\n(From Goblin) "
	if len(files) > 0 {
		s += "Your files on this computer:"
		for _, f := range filesIn(files) {
			b, err := os.ReadFile(f)
			if err != nil {
				die("--send: %v", err)
			}
			var up struct{ Path string }
			if err := callRaw(h, "POST", "/api/upload?name="+url.QueryEscape(filepath.Base(f)), b, &up); err != nil {
				die("--send %s: %v", f, err)
			}
			s += "\n- " + filepath.Base(f) + ": " + up.Path
		}
		s += "\n"
	}
	return s + "Work only with these and with what you make yourself: put new files in a new folder of your own under goblin-work in your home folder, " +
		"nowhere else. Write your full result to one file there (long messages get cut off on the way), and end with a message of two or three sentences and that file's full path."
}

// filesIn: a folder stands for the files in it (not deeper).
func filesIn(in []string) []string {
	var out []string
	for _, f := range in {
		ents, err := os.ReadDir(f)
		if err != nil { // a file
			out = append(out, f)
			continue
		}
		for _, e := range ents {
			if e.Type().IsRegular() {
				out = append(out, filepath.Join(f, e.Name()))
			}
		}
	}
	if len(out) > 50 {
		die("--send: %d files is too many (50 at most)", len(out))
	}
	return out
}

func fetchFile(h *hostRef, from, to string) {
	var b []byte
	if err := callRaw(h, "GET", "/api/file?path="+url.QueryEscape(from), nil, &b); err != nil {
		die("get: %v", err)
	}
	if st, err := os.Stat(to); err == nil && st.IsDir() {
		to = filepath.Join(to, from[strings.LastIndexAny(from, `/\`)+1:])
	}
	if err := os.WriteFile(to, b, 0o644); err != nil {
		die("get: %v", err)
	}
	fmt.Printf("%s (%d bytes)\n", to, len(b))
}
