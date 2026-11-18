//go:build !linux && !windows

package core

// Power: not known on this system; assume a desktop on mains.
func Power() (ac bool, battery int) { return true, -1 }
