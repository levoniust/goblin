package main

import (
	"fmt"
	"testing"
)

func TestStepSizeAndPieces(t *testing.T) {
	for in, want := range map[string]struct {
		s string
		n int
	}{"Write the fix [big]": {"Write the fix", 3}, "Look [Small]": {"Look", 1}, "Plain": {"Plain", 0}, "[big]": {"[big]", 0}} {
		if s, n := stepSize(in); s != want.s || n != want.n {
			t.Errorf("%q: %q %d", in, s, n)
		}
	}
	got := fmt.Sprint(planSteps([]string{"Write it", "medium", "Test it", "[small]", "Look [big]", "Small fixes", ""}))
	if want := "[Write it Test it Look Small fixes] [2 1 3 0]"; got != want {
		t.Errorf("planSteps: %s", got)
	}
	for in, want := range map[string]bool{"2/5": true, "0/3": true, "6/5": false, "working": false, "1/0": false, "/2": false} {
		if _, _, ok := pieces(in); ok != want {
			t.Errorf("%q: %v", in, ok)
		}
	}
}

func TestOpenSteps(t *testing.T) {
	b := ownJob{Steps: []struct{ State, Title string }{{"done", "Look"}, {"todo", "Your approval"}, {"skipped", "X"}, {"failed", "Y"}, {"working", "Test"}}}
	if got := b.openSteps(); got != `2 "Your approval", 5 "Test"` {
		t.Error(got)
	}
	if b.Steps = b.Steps[:1]; b.openSteps() != "" {
		t.Error("nothing is open")
	}
}

func TestFileURL(t *testing.T) {
	for in, want := range map[string]string{"/home/x/a b.js": "file:///home/x/a%20b.js", "C:/AI/x.js": "file:///C:/AI/x.js"} {
		if got := fileURL(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
