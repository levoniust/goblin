package term

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// Background: a helper program (e.g. a model server's start command) runs with no window, at below-normal priority.
func Background(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.BELOW_NORMAL_PRIORITY_CLASS}
}

// Quiet: a short helper command (e.g. nvidia-smi) runs with no window at normal priority.
func Quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
