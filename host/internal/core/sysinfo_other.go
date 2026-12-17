//go:build !linux && !windows

package core

func Memory() (free, total int) { return 0, 0 }
func FullScreen() *bool         { return nil }
