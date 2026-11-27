//go:build !windows

package mesh

import "os/exec"

// quiet: no-op off Windows (see quiet_windows.go).
func quiet(c *exec.Cmd) {}
