package core

import (
	"runtime"
	"testing"
)

func TestMemory(t *testing.T) {
	free, total := Memory()
	if (runtime.GOOS == "linux" || runtime.GOOS == "windows") && (free <= 0 || total < free) {
		t.Fatalf("free %d of %d MiB", free, total)
	}
	FullScreen() // must not crash without a desktop
}
