// Package sshd is the small SSH server inside every Goblin host. It only ever gets connections that Goblin itself
// carried (never a network port of its own), and lets in the keys the caller accepts: Goblin's member hosts. Commands
// run as the user Goblin runs as. Shell, commands, scp/sftp and port forwarding (ssh -L) work with any SSH client.
package sshd

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// Server serves SSH on connections handed to it.
type Server struct {
	HostKey ed25519.PrivateKey
	// Allow names the caller behind a public key, ok=false = refused.
	Allow func(pub ed25519.PublicKey) (name string, ok bool)
	// Log is told who connected and what they ran.
	Log func(format string, a ...any)
	// Started is told the process id of every program started (Goblin lowers its priority).
	Started func(pid int)
}

const clientAlive = 30 * time.Second

// Serve handles one connection until it ends (or ctx does).
func (s *Server) Serve(ctx context.Context, nc net.Conn) error {
	defer nc.Close()
	key, err := ssh.NewSignerFromKey(s.HostKey)
	if err != nil {
		return err
	}
	cfg := &ssh.ServerConfig{MaxAuthTries: 3, ServerVersion: "SSH-2.0-Goblin",
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if ck, ok := k.(ssh.CryptoPublicKey); ok {
				if p, ok := ck.CryptoPublicKey().(ed25519.PublicKey); ok {
					if name, ok := s.Allow(p); ok {
						// a client may offer several keys; only these permissions belong to the one it proved to have
						return &ssh.Permissions{Extensions: map[string]string{"name": name, "key": string(p)}}, nil
					}
				}
			}
			return nil, errors.New("not a computer of this network")
		}}
	cfg.AddHostKey(key)
	nc.SetDeadline(time.Now().Add(30 * time.Second)) // the handshake must not hang
	c, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return err
	}
	nc.SetDeadline(time.Time{})
	defer c.Close()
	who, caller := c.Permissions.Extensions["name"], ed25519.PublicKey(c.Permissions.Extensions["key"])
	s.Log("ssh: %s connected", who)
	defer s.Log("ssh: %s disconnected", who)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-ctx.Done()
		c.Close()
	}()
	go ssh.DiscardRequests(reqs)
	go func() { // a computer that fell off the network must not leave its session behind
		t := time.NewTicker(clientAlive)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if _, ok := s.Allow(caller); !ok { // removed from the network meanwhile
				cancel()
				return
			}
			done := make(chan error, 1)
			go func() { _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); done <- err }()
			select {
			case err := <-done:
				if err != nil {
					cancel()
					return
				}
			case <-time.After(2 * clientAlive):
				cancel()
				return
			}
		}
	}()
	for nch := range chans {
		switch nch.ChannelType() {
		case "session":
			ch, rq, err := nch.Accept()
			if err != nil {
				return err
			}
			go s.session(ctx, who, ch, rq)
		case "direct-tcpip":
			go s.forward(ctx, who, nch)
		default:
			nch.Reject(ssh.UnknownChannelType, "not supported")
		}
	}
	return nil
}

func (s *Server) forward(ctx context.Context, who string, nch ssh.NewChannel) {
	var d struct {
		Host  string
		Port  uint32
		OHost string
		OPort uint32
	}
	if ssh.Unmarshal(nch.ExtraData(), &d) != nil {
		nch.Reject(ssh.ConnectionFailed, "bad request")
		return
	}
	addr := net.JoinHostPort(d.Host, strconv.Itoa(int(d.Port)))
	t, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		nch.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	defer t.Close()
	ch, rq, err := nch.Accept()
	if err != nil {
		return
	}
	s.Log("ssh: %s forwards to %s", who, addr)
	go ssh.DiscardRequests(rq)
	go func() {
		io.Copy(t, ch)
		if tc, ok := t.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()
	io.Copy(ch, t)
	ch.Close()
}

type ptyReq struct {
	Term          string
	Cols, Rows    uint32
	Width, Height uint32
	Modes         string
}

type proc interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
	Pid() int
	Wait() int // exit code
}

func (s *Server) session(ctx context.Context, who string, ch ssh.Channel, reqs <-chan *ssh.Request) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer ch.Close()
	var (
		mu      sync.Mutex
		p       proc
		pr      *ptyReq
		env     []string
		started bool
	)
	for r := range reqs {
		ok := false
		switch r.Type {
		case "pty-req":
			var q ptyReq
			if ssh.Unmarshal(r.Payload, &q) == nil {
				pr, ok = &q, true
			}
		case "env":
			var e struct{ K, V string }
			if ssh.Unmarshal(r.Payload, &e) == nil && (e.K == "LANG" || strings.HasPrefix(e.K, "LC_")) {
				env, ok = append(env, e.K+"="+e.V), true
			}
		case "window-change":
			if len(r.Payload) >= 8 {
				c, rw := binary.BigEndian.Uint32(r.Payload), binary.BigEndian.Uint32(r.Payload[4:])
				mu.Lock()
				if p != nil && c > 0 && rw > 0 {
					p.Resize(int(min(c, 1000)), int(min(rw, 1000)))
				}
				mu.Unlock()
				ok = true
			}
		case "shell", "exec":
			if started {
				break
			}
			cmd := ""
			if r.Type == "exec" {
				var e struct{ Cmd string }
				if ssh.Unmarshal(r.Payload, &e) != nil {
					break
				}
				cmd = e.Cmd
				s.Log("ssh: %s runs: %s", who, oneLine(cmd))
			} else {
				s.Log("ssh: %s opened a shell", who)
			}
			started, ok = true, true
			if pr != nil {
				q, e := *pr, env
				go func() {
					np, err := startPty(cmd, append(e, "TERM="+q.Term), size(q.Cols, 80), size(q.Rows, 24))
					if err != nil {
						fmt.Fprintf(ch, "goblin: %v\r\n", err)
						exit(ch, 127)
						return
					}
					mu.Lock()
					p = np
					mu.Unlock()
					s.startedPid(np.Pid())
					s.runPty(ctx, ch, np)
				}()
			} else {
				e := env
				go s.runPlain(ctx, ch, cmd, e)
			}
		case "subsystem":
			var e struct{ Name string }
			if started || ssh.Unmarshal(r.Payload, &e) != nil || e.Name != "sftp" {
				break
			}
			started, ok = true, true
			s.Log("ssh: %s copies files", who)
			go func() {
				h, _ := os.UserHomeDir()
				srv, err := sftp.NewServer(keepOpen{ch}, sftp.WithServerWorkingDirectory(h))
				if err != nil {
					exit(ch, 1)
					return
				}
				err = srv.Serve()
				srv.Close()
				if err != nil && !errors.Is(err, io.EOF) {
					exit(ch, 1)
					return
				}
				exit(ch, 0)
			}()
		}
		if r.WantReply {
			r.Reply(ok, nil)
		}
	}
}

// keepOpen: the sftp server closes its connection when done, but the exit status must still go out on it.
type keepOpen struct{ ssh.Channel }

func (keepOpen) Close() error { return nil }

func (s *Server) startedPid(pid int) {
	if s.Started != nil {
		s.Started(pid)
	}
}

func (s *Server) runPty(ctx context.Context, ch ssh.Channel, p proc) {
	stop := context.AfterFunc(ctx, func() { p.Close() })
	defer stop()
	go io.Copy(p, ch)
	out, w := make(chan struct{}), &lastWrite{w: ch}
	go func() { io.Copy(w, p); close(out) }()
	code := p.Wait()
	// Let the last output through, however slow the connection. A Windows terminal doesn't end by itself, so it is
	// finished when nothing came for a moment.
	for start := time.Now(); ; {
		select {
		case <-out:
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
			if !w.idle(start, 400*time.Millisecond) {
				continue
			}
		}
		break
	}
	p.Close()
	if ctx.Err() == nil {
		io.WriteString(w, ptyReset)
	}
	exit(ch, code)
}

// size: programs without a real window ask for a 0 x 0 terminal, which Windows refuses.
func size(n, def uint32) int {
	if n == 0 {
		return int(def)
	}
	return int(min(n, 1000))
}

// lastWrite remembers when output last went out, and whether some is going out right now.
type lastWrite struct {
	w    io.Writer
	one  sync.Mutex // an SSH channel takes one writer at a time
	mu   sync.Mutex
	busy bool
	at   time.Time
}

func (l *lastWrite) Write(b []byte) (int, error) {
	l.one.Lock()
	defer l.one.Unlock()
	l.mu.Lock()
	l.busy = true
	l.mu.Unlock()
	n, err := l.w.Write(b)
	l.mu.Lock()
	l.busy, l.at = false, time.Now()
	l.mu.Unlock()
	return n, err
}

func (l *lastWrite) idle(since time.Time, d time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.busy && time.Since(since) > d && time.Since(l.at) > d
}

func (s *Server) runPlain(ctx context.Context, ch ssh.Channel, cmd string, env []string) {
	c := shellCommand(cmd)
	c.Env = append(os.Environ(), env...)
	c.Dir, _ = os.UserHomeDir()
	c.Stdout, c.Stderr = ch, ch.Stderr()
	// a pipe of our own: with c.Stdin = ch, Wait would hang until the other side closes its input
	in, err := c.StdinPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		fmt.Fprintf(ch.Stderr(), "goblin: %v\n", err)
		exit(ch, 127)
		return
	}
	s.startedPid(c.Process.Pid)
	stop := context.AfterFunc(ctx, func() { killTree(c) })
	defer stop()
	go func() { io.Copy(in, ch); in.Close() }()
	c.WaitDelay = 2 * time.Second // a program left in the background keeps running, but doesn't hold the session
	c.Wait()
	exit(ch, exitCode(c))
}

func exitCode(c *exec.Cmd) int {
	if c.ProcessState == nil {
		return 127
	}
	if n := c.ProcessState.ExitCode(); n >= 0 {
		return n
	}
	return 255 // ended by a signal
}

func exit(ch ssh.Channel, code int) {
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{uint32(code)}))
	ch.Close()
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}
