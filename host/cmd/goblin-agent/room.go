package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/levoniust/goblin/host/internal/core"
)

// Agent places (0.7.0): how many agents a computer's model takes is read from its server (parallel slots) each time,
// and a launcher only counts when the model it runs on is there. No numbers or model names to keep up to date.

// room: places on one model of one computer.
type room struct {
	Model string `json:"model"`
	Slots int    `json:"slots"` // 0 = the server does not say: counted as 1
	Used  int    `json:"used"`  // working chats and unfinished workers on it, or requests running, whichever is more
	Free  int    `json:"free"`
}

func (r room) String() string {
	of := fmt.Sprintf("%d of %d", r.Used, r.Slots)
	if r.Slots == 0 {
		of = fmt.Sprintf("%d of 1 (its server does not say how many it takes)", r.Used)
	}
	return fmt.Sprintf("%d more now (%s in use)", r.Free, of)
}

// rooms: the models of one computer that its launchers use and that can run now.
func rooms(ms []modelServer, ld *nodeLoad, ls []core.Launcher, cs []chat) []room {
	modelOf := map[string]string{}
	var used []string
	for _, l := range ls {
		if m := l.ModelID(); m != "" {
			modelOf[l.Kind] = strings.ToLower(m)
			used = append(used, strings.ToLower(m))
		}
	}
	var out []room
	for _, m := range ms {
		if m.AliasOf != "" || !(m.Up || m.Startable) {
			continue
		}
		for _, x := range m.Models {
			id := strings.ToLower(x.ID)
			if !slices.Contains(used, id) || slices.ContainsFunc(out, func(r room) bool { return strings.EqualFold(r.Model, x.ID) }) {
				continue
			}
			r := room{Model: x.ID, Slots: x.Slots}
			if ld != nil {
				for _, s := range ld.Servers {
					if s.Name == m.Name {
						r.Used = s.Busy
						if r.Slots == 0 {
							r.Slots = s.Slots
						}
					}
				}
			}
			n := 0
			for _, c := range cs {
				active := c.Status == "working" || c.Status == "permission" || c.Status == "question"
				if modelOf[c.Kind] == id && (active || c.By != "") { // a worker keeps its place until it is stopped
					n++
				}
			}
			r.Used = max(r.Used, n)
			r.Free = max(max(r.Slots, 1)-r.Used, 0)
			out = append(out, r)
		}
	}
	return out
}

// unseen: a server that starts on request and has not run yet, so its models are not known.
func (m modelServer) unseen() bool { return !m.Up && m.Startable && !m.Manual && len(m.Models) == 0 }

// missing: why the launcher's model can't run on this computer now ("" = it can, or the launcher names no model).
func missing(l core.Launcher, ms []modelServer) string {
	id := l.ModelID()
	if id == "" {
		return ""
	}
	var here []string
	stopped, manual, asleep := false, false, false
	for _, m := range ms {
		asleep = asleep || m.unseen()
		for _, x := range m.Models {
			if strings.EqualFold(x.ID, id) {
				if m.Manual { // starting an agent on it would have the side effect the setting guards against
					manual = true
					continue
				}
				if m.Up || m.Startable {
					return ""
				}
				stopped = true
			} else if m.Up && !m.Manual && !slices.Contains(here, x.ID) {
				here = append(here, x.ID)
			}
		}
	}
	why := "its model " + id + " is not on this computer now"
	if manual {
		return "its model " + id + " is manual: only for a person who asks for it"
	}
	if stopped {
		why = "its model " + id + " is stopped"
	}
	if asleep && !stopped {
		return "" // not started since this computer's Goblin did: what it has shows once a request starts it
	}
	if len(here) > 0 {
		why += " (there is: " + strings.Join(here, ", ") + ")"
	}
	return why
}

// blocked: why a chat of this kind should not be started on h now, and the exit code (6 = model gone, 7 = full).
func blocked(h *hostRef, ls []core.Launcher, kind string) (string, int) {
	i := slices.IndexFunc(ls, func(l core.Launcher) bool { return l.Kind == kind })
	if i < 0 || ls[i].ModelID() == "" {
		return "", 0
	}
	var ms []modelServer
	if call(h, "GET", "/api/models", nil, &ms) != nil {
		return "", 0 // an old node: nothing to check against
	}
	if why := missing(ls[i], ms); why != "" {
		return why, 6
	}
	var ld nodeLoad
	call(h, "GET", "/api/load", nil, &ld)
	cs, err := chats(h)
	if err != nil {
		return "", 0
	}
	for _, r := range rooms(ms, &ld, ls, cs) {
		if r.Free == 0 && strings.EqualFold(r.Model, ls[i].ModelID()) {
			return fmt.Sprintf("no free place on %s (%d of %d in use): wait, stop a finished worker or use another computer", r.Model, r.Used, max(r.Slots, 1)), 7
		}
	}
	return "", 0
}
