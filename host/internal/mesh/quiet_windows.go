package mesh

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// quiet: a helper program the mesh runs (tailscale status) gets no console window. goblinw.exe has no console, so
// without CREATE_NO_WINDOW Windows opened a new one (a Windows Terminal flash every 60 s on the Surface, 2026-11-26).
func quiet(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}
