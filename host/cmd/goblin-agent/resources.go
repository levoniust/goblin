package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The Overlord saw three free places on another computer and still gave a job of several parts to one helper
// (2026-12-13). So `plan` tells it, at the moment it decides, who has room now.

// inUse: somebody is using this computer's GPU for something else (a game): no request runs on its models, yet it is busy.
// Not asked of the Overlord's own computer: that also does other work of the house (pictures, speech).
func (n nodeInfo) inUse() bool {
	if n.Load == nil || n.Home {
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

// whoCanHelp: said when the Overlord makes its plan.
func whoCanHelp(ns []nodeInfo) string {
	next := whereNext(allPlaces(ns), "", 6)
	if next == "" {
		return ""
	}
	return "Goblin puts each agent where its task is expected to be done right soonest (chance of success and speed). The next ones for medium tasks go to:\n" + next +
		levelHelp + "\n" +
		"Parts that do not need each other's result: one step and one agent EACH, all started before you wait for any:\n" +
		"  goblin-agent new any \"Worker: <name>\" --level <level> --send <file or folder> --prompt \"<task>\"     (files go along)\n" +
		"  goblin-agent new any \"Worker: <name>\" --level <level> --repo <git project> --prompt \"<task>\"       (a project goes along, the work comes back on a branch)\n" +
		"Only a job of a minute or two, or parts that need the one before: one agent.\n"
}

// byName: "" = go ahead. The Overlord names a computer itself only with a reason: left to choose, it put every agent
// on its own computer (2026-12-13), and advice did not change that.
func byName(host string, ns []nodeInfo) string {
	ps := nextPlaces(allPlaces(ns), knowledgeFor(level), modelOrder(), 1)
	if len(ps) == 0 {
		return ""
	}
	return "Not started: Goblin chooses the computer, the one where the task is expected to be done right soonest (now: " + ps[0].Host + "). Use\n" +
		"  goblin-agent new any \"<name>\" --level <easy|medium|hard|very-hard> --send <file or folder> --prompt \"<task>\"   or, for a git project,   --repo <project folder>\n" +
		"Only when the work cannot leave " + host + " (it needs keys, notes, services or programs that are only there): the same command again with --why \"<what it needs there>\"."
}

// sendAll copies files to a computer and returns the lines for the helper's prompt.
func sendAll(h *hostRef, files []string, folder string) string {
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
	return s + "Work only with these and with what you make yourself. Put new files in a new folder of your own inside " + folder + ", nowhere else " +
		"(make it if it is not there). Write your full result to one file there (long messages get cut off on the way), and end with a message of two or three sentences and that file's full path."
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

// tooBig: a big step is several agents' work (2026-12-13: six files to review became one step "[big]" and one agent, while
// the fastest computer had nothing to do; that agent ran out of room). "" = fine.
func tooBig(steps []string, sizes []int) string {
	for i, n := range sizes {
		if n == 3 {
			return fmt.Sprintf("Plan not set: step %d (%q) is [big], so it is more than one agent's work. Divide it into parts that do not need each other's "+
				"result (one per file, topic, page, component, test group ...): one step and one agent for each, then a last step that puts the results together. "+
				"Then plan again, with no step [big].\nOnly when it really cannot be divided (each part needs the one before it): the same plan again with "+
				"--one-piece \"<why>\" before the goal.", i+1, steps[i])
		}
	}
	return ""
}

const sendLimit = 24 << 20

// canTravel: the first time a computer is named with a reason although its folder could simply go along ("the report has to
// be written here" was such a reason, 2026-12-13), Goblin shows the command that does that. The second time it goes ahead.
func canTravel(host, name, folder string, ns []nodeInfo) string {
	ps := nextPlaces(allPlaces(ns), knowledgeFor(level), modelOrder(), 1)
	if len(ps) == 0 || ps[0].Host == host {
		return ""
	}
	for _, n := range ns {
		if n.Name == host && !n.Home { // a folder on another computer: not seen from here
			return ""
		}
	}
	how := travels(folder)
	if how == "" {
		return ""
	}
	asked := filepath.Join(dir, "asked-"+slug(name))
	if fi, err := os.Stat(asked); err == nil && time.Since(fi.ModTime()) < 10*time.Minute {
		os.Remove(asked)
		return ""
	}
	os.WriteFile(asked, nil, 0o600)
	return "Not started: " + ps[0].Host + " is free and goes first, and these files can go along:\n" +
		"  goblin-agent new any \"" + name + "\" " + how + " --prompt \"<task>\"\n" +
		"The result comes back with goblin-agent get, or on a branch, and you put it where it belongs: that it has to end up on " + host + " is no reason. " +
		"Several parts that do not need each other: one agent each.\n" +
		"Only when the work needs keys, notes, services or programs of " + host + ": the same command once more."
}

// travels: how a folder goes to another computer, "" = it cannot (too big, too many files, not there).
func travels(folder string) string {
	if _, err := os.Stat(filepath.Join(folder, ".git")); err == nil {
		return "--repo " + folder
	}
	ents, err := os.ReadDir(folder)
	if err != nil {
		return ""
	}
	size, n := int64(0), 0
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() {
			size, n = size+fi.Size(), n+1
		}
	}
	if n == 0 || n > 50 || size > sendLimit {
		return ""
	}
	return "--send " + folder + "   (or only the files this part needs)"
}
