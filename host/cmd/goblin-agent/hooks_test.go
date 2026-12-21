package main

import (
	"os"
	"strings"
	"testing"
)

// The rule that finds a paid agent in a command stands in three plugins: they must not drift apart.
func TestCloudRuleIsTheSameEverywhere(t *testing.T) {
	rule := func(f string) string {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		_, r, ok := strings.Cut(string(b), "const cloudCommand = ")
		_, r, ok2 := strings.Cut(r, "=>")
		r, _, ok3 := strings.Cut(r, ".test(c);\n")
		if !ok || !ok2 || !ok3 {
			t.Fatal("no rule in", f)
		}
		return r
	}
	want := rule("overlord_plugin.js")
	for _, f := range []string{"../../../deploy/hooks/kilo/goblin.ts", "../../../deploy/hooks/pi/goblin.ts"} {
		if rule(f) != want {
			t.Error("another rule in", f)
		}
	}
}
