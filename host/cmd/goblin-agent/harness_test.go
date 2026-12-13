package main

import "testing"

func TestOrchestratorHarness(t *testing.T) {
	for want, exp := range map[string]string{"": "opencode", "opencode": "opencode", "kilo": "kilo"} {
		p, f, _, err := orchestratorHarness(want)
		if err != nil || p != exp || f != exp+".json" {
			t.Errorf("%q: got %s %s %v, want %s", want, p, f, err, exp)
		}
	}
	if _, _, _, err := orchestratorHarness("opencod"); err == nil {
		t.Error("a misspelled harness was accepted")
	}
}
