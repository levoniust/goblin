//go:build !windows

package term

import (
	"os/exec"
	"syscall"
)

// Background: a helper program (e.g. a model server's start command) runs in its own session, niced.
func Background(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if p, err := exec.LookPath("nice"); err == nil {
		c.Args = append([]string{"nice", "-n", "10"}, c.Args...)
		c.Path = p
	}
}

// Quiet: a short helper command (e.g. nvidia-smi); nothing to hide outside Windows.
func Quiet(c *exec.Cmd) {}
