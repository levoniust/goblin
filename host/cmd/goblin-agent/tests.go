package main

import "fmt"

// tests [pause | resume | again ID]: what the automatic model tests do, and their buttons (the same as in Switchboard).
func tests(a []string) {
	var h *hostRef
	var out struct {
		Running, Paused bool
		Now             *struct{ Model, PC, Task string }
		Bench           struct{ Problem string }
		Items           []struct {
			ID, Model, PC, State, Note string
			Done, Total                int
		}
	}
	for _, x := range network().Hosts {
		if r := x.hostRef; x.Online && call(&r, "GET", "/api/ranking/tests", nil, &out) == nil {
			h = &r
			break
		}
	}
	if h == nil {
		die("no computer on the network runs the model tests")
	}
	var b map[string]any
	switch {
	case len(a) == 1 && (a[0] == "pause" || a[0] == "resume"):
		b = map[string]any{"paused": a[0] == "pause"}
	case len(a) == 2 && a[0] == "again":
		b = map[string]any{"again": a[1]}
	case len(a) > 0:
		die("usage: goblin-agent tests [pause | resume | again ID]")
	}
	if b != nil {
		if err := call(h, "POST", "/api/ranking/tests", b, nil); err != nil {
			die("%v", err)
		}
		fmt.Println("ok")
		return
	}
	switch {
	case !out.Running:
		fmt.Println("The test service is not running.")
	case out.Paused:
		fmt.Println("Paused.")
	case out.Now != nil:
		fmt.Printf("Testing now: %s on %s, %s\n", out.Now.Model, out.Now.PC, out.Now.Task)
	default:
		fmt.Println("Nothing is being tested now.")
	}
	if out.Bench.Problem != "" {
		fmt.Println("Tests cannot run:", out.Bench.Problem)
	}
	for _, i := range out.Items {
		fmt.Printf("  %s on %s (%s): %s, %d of %d tries  %s\n", i.Model, i.PC, i.ID, i.State, i.Done, i.Total, i.Note)
	}
}
