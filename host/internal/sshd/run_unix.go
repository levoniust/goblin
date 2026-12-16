//go:build !windows

package sshd

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
)

func shell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	for _, s := range []string{"/bin/bash", "/bin/zsh"} {
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	return "/bin/sh"
}

func shellCommand(cmd string) *exec.Cmd {
	c := exec.Command(shell())
	if cmd != "" {
		c.Args = append(c.Args, "-c", cmd)
	}
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c
}

func killTree(c *exec.Cmd) { syscall.Kill(-c.Process.Pid, syscall.SIGHUP); c.Process.Kill() }

type unixPty struct {
	f *os.File
	c *exec.Cmd
}

func startPty(cmd string, env []string, cols, rows int) (proc, error) {
	c := exec.Command(shell(), "-l")
	if cmd != "" {
		c = exec.Command(shell(), "-c", cmd)
	}
	c.Dir, _ = os.UserHomeDir()
	c.Env = append(os.Environ(), env...)
	f, err := pty.StartWithSize(c, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, err
	}
	return &unixPty{f: f, c: c}, nil
}

func (p *unixPty) Read(b []byte) (int, error)  { return p.f.Read(b) }
func (p *unixPty) Write(b []byte) (int, error) { return p.f.Write(b) }
func (p *unixPty) Pid() int                    { return p.c.Process.Pid }
func (p *unixPty) Wait() int                   { p.c.Wait(); return exitCode(p.c) }
func (p *unixPty) Resize(c, r int) error {
	return pty.Setsize(p.f, &pty.Winsize{Cols: uint16(c), Rows: uint16(r)})
}

// Close hangs up: the shell and its jobs get SIGHUP, as when a terminal window closes.
func (p *unixPty) Close() error { return p.f.Close() }

const ptyReset = ""
