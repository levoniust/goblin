package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
)

// The orchestrator's helper chats end with its job. Telling a model to stop them is not enough: it ended a job and forgot
// the helper, whose chat stayed open all day (2026-12-13). So `finish` closes them, and `new` needs an open job.

type jobHelper struct{ Host, Chat, State string }

// noJob: this chat has no open job for sure (a board that can't be read is not "no job").
func noJob() bool {
	h, path := ownBoard()
	var b ownJob
	if err := call(h, "GET", path, nil, &b); err != nil {
		return strings.HasPrefix(err.Error(), "404")
	}
	return b.Closed || len(b.Steps) == 0
}

// helpersOf picks the chats on one computer that the orchestrator `by` started as helpers: the ones on its board, and
// ones left over from before that carry the helper name. `by` must always match: chat and pane ids are used again after
// a restart, so neither an id nor `by` alone is proof.
func helpersOf(cs []chat, host, by string, known []jobHelper) []chat {
	var out []chat
	for _, c := range cs {
		if by == "" || c.By != by {
			continue
		}
		mine := strings.HasPrefix(strings.ToLower(c.Name), "worker")
		for _, k := range known {
			mine = mine || k.Host == host && k.State != "stopped" && (k.Chat == c.ID || k.Chat == c.Pane)
		}
		if mine {
			out = append(out, c)
		}
	}
	return out
}

// closeHelpers ends this job's chats on every computer. A busy one stops `finish`, unless the job ends unfinished anyway.
func closeHelpers(evenBusy bool) {
	h, path := ownBoard()
	var b struct{ Helpers []jobHelper }
	call(h, "GET", path, nil, &b)
	nv, err := tryNetwork()
	if err != nil {
		fmt.Fprintf(os.Stderr, "goblin-agent: could not look for helper chats to close: %v\n", err)
		return
	}
	type found struct {
		chats []chat
		err   error
	}
	all := make([]found, len(nv.Hosts))
	var wg sync.WaitGroup
	for i := range nv.Hosts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cs, err := chats(&nv.Hosts[i].hostRef)
			all[i] = found{helpersOf(cs, nv.Hosts[i].Name, me(), b.Helpers), err}
		}()
	}
	wg.Wait()
	var busy []string
	for i, f := range all {
		for _, c := range f.chats {
			if c.Status == "working" {
				busy = append(busy, fmt.Sprintf("%s %s %q", nv.Hosts[i].Name, c.ID, c.Name))
			}
		}
	}
	if len(busy) > 0 && !evenBusy {
		die("not finished yet, still working: %s. Wait for it (goblin-agent wait HOST ID), or stop it if it is not needed (goblin-agent stop HOST ID)", strings.Join(busy, ", "))
	}
	n := 0
	for i, f := range all {
		host := &nv.Hosts[i].hostRef
		if f.err != nil {
			for _, k := range b.Helpers {
				if k.Host == host.Name && k.State != "stopped" {
					fmt.Fprintf(os.Stderr, "goblin-agent: %s does not answer, the helper chat %s there may still be open\n", k.Host, k.Chat)
				}
			}
			continue
		}
		for _, c := range f.chats {
			if err := call(host, "DELETE", "/api/sessions/"+url.PathEscape(c.ID), nil, nil); err != nil && !strings.HasPrefix(err.Error(), "404") {
				fmt.Fprintf(os.Stderr, "goblin-agent: could not close %s on %s: %v\n", c.ID, host.Name, err)
				continue
			}
			reportHelper(host, c.ID, "", "stopped")
			n++
		}
	}
	if n > 0 {
		fmt.Printf("closed %d helper chat(s)\n", n)
	}
}
