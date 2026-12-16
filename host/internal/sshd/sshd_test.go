package sshd

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func dial(t *testing.T, hostKey ed25519.PrivateKey, allow ed25519.PublicKey, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &Server{HostKey: hostKey, Log: func(string, ...any) {}, Allow: func(p ed25519.PublicKey) (string, bool) { return "friend", p.Equal(allow) }}
	go func() {
		c, err := ln.Accept()
		if err == nil {
			s.Serve(context.Background(), c)
		}
	}()
	return ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{User: "any", Auth: auth, Timeout: 5 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			want, _ := ssh.NewPublicKey(hostKey.Public())
			if string(want.Marshal()) != string(k.Marshal()) {
				return errors.New("wrong host key")
			}
			return nil
		}})
}

func TestAccess(t *testing.T) {
	_, host, _ := ed25519.GenerateKey(nil)
	pub, good, _ := ed25519.GenerateKey(nil)
	_, bad, _ := ed25519.GenerateKey(nil)
	gs, _ := ssh.NewSignerFromKey(good)
	bs, _ := ssh.NewSignerFromKey(bad)
	if _, err := dial(t, host, pub, ssh.PublicKeys(bs)); err == nil {
		t.Fatal("a stranger's key got in")
	}
	if _, err := dial(t, host, pub, ssh.Password("x")); err == nil {
		t.Fatal("a password got in")
	}
	if _, err := dial(t, host, pub); err == nil {
		t.Fatal("no key got in")
	}
	c, err := dial(t, host, pub, ssh.PublicKeys(gs))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ses, _ := c.NewSession()
	if b, err := ses.Output("echo hi"); err != nil || len(b) < 2 || string(b[:2]) != "hi" {
		t.Fatalf("%v %q", err, b)
	}
	// with a terminal
	ses, _ = c.NewSession()
	ses.RequestPty("xterm", 24, 80, nil)
	if b, err := ses.Output("exit 5"); err == nil || err.(*ssh.ExitError).ExitStatus() != 5 {
		t.Fatalf("terminal exit code: %v %q", err, b)
	}
	// a script's terminal of size 0 x 0 works, and long output arrives whole
	ses, _ = c.NewSession()
	ses.RequestPty("xterm", 0, 0, nil)
	if b, err := ses.Output("stty size; seq 200000; echo the-end"); err != nil || !strings.HasPrefix(string(b), "24 80") || !strings.Contains(string(b), "the-end") || len(b) < 1400000 {
		t.Fatalf("0 x 0 terminal: %v, %d bytes", err, len(b))
	}
	// remote forwarding is not offered
	if _, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		t.Fatal("remote forwarding was accepted")
	}
}
