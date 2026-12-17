package core

import (
	"fmt"
	"os"
	"strings"
)

// Memory: free and total RAM in MiB (free = what programs can still get), 0 = unknown.
func Memory() (free, total int) {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		var kb int
		if n, _ := fmt.Sscanf(l, "MemAvailable: %d kB", &kb); n == 1 {
			free = kb / 1024
		}
		if n, _ := fmt.Sscanf(l, "MemTotal: %d kB", &kb); n == 1 {
			total = kb / 1024
		}
	}
	return free, total
}

// FullScreen: does a program fill the screen? nil = cannot tell.
func FullScreen() *bool { return nil }
