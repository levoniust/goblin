package core

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Power: on mains (AC) or battery, and the battery level (-1 = no battery). Desktops report AC true.
func Power() (ac bool, battery int) {
	ac, battery = true, -1
	ms, _ := filepath.Glob("/sys/class/power_supply/*")
	sawAC := false
	for _, d := range ms {
		t, _ := os.ReadFile(filepath.Join(d, "type"))
		switch strings.TrimSpace(string(t)) {
		case "Mains":
			on, _ := os.ReadFile(filepath.Join(d, "online"))
			if !sawAC || strings.TrimSpace(string(on)) == "1" {
				ac = strings.TrimSpace(string(on)) == "1"
			}
			sawAC = true
		case "Battery":
			c, _ := os.ReadFile(filepath.Join(d, "capacity"))
			if n, err := strconv.Atoi(strings.TrimSpace(string(c))); err == nil {
				battery = n
			}
		}
	}
	return ac, battery
}
