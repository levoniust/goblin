//go:build windows

package sshd

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"

	"github.com/UserExistsError/conpty"
	"golang.org/x/sys/windows"
)

// A Windows terminal switches special keyboard and focus modes on in the caller's terminal. Its own reset at the end can
// get lost when the command is over, so it is always sent once more.
const ptyReset = "\x1b[?9001l\x1b[?1004l\x1b[?25h"

// Commands go through cmd.exe, like Windows' own SSH server, so the same command lines work.
func comspec() string {
	if s := os.Getenv("ComSpec"); s != "" {
		return s
	}
	return `C:\Windows\System32\cmd.exe`
}

func cmdLine(cmd string) string {
	if cmd == "" {
		return `"` + comspec() + `"`
	}
	return `"` + comspec() + `" /d /s /c "` + cmd + `"`
}

func shellCommand(cmd string) *exec.Cmd {
	c := exec.Command(comspec())
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: cmdLine(cmd), HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return c
}

func killTree(c *exec.Cmd) {
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	k.Run()
	c.Process.Kill()
}

// winPty closes its ConPTY exactly once (a second close could free someone else's handles; see term/pty_windows.go).
type winPty struct {
	c    *conpty.ConPty
	once sync.Once
}

func startPty(cmd string, env []string, cols, rows int) (proc, error) {
	h, _ := os.UserHomeDir()
	c, err := conpty.Start(cmdLine(cmd), conpty.ConPtyDimensions(cols, rows), conpty.ConPtyEnv(append(os.Environ(), env...)),
		conpty.ConPtyWorkDir(h))
	if err != nil {
		return nil, err
	}
	return &winPty{c: c}, nil
}

func (p *winPty) Read(b []byte) (int, error)  { return p.c.Read(b) }
func (p *winPty) Write(b []byte) (int, error) { return p.c.Write(b) }
func (p *winPty) Pid() int                    { return p.c.Pid() }
func (p *winPty) Resize(c, r int) error       { return p.c.Resize(c, r) }
func (p *winPty) Close() error                { p.once.Do(func() { p.c.Close() }); return nil }
func (p *winPty) Wait() int {
	code, err := p.c.Wait(context.Background())
	if err != nil {
		return 255
	}
	return int(code)
}
