package server

import (
	"context"
	"crypto/ed25519"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/sshd"
	"github.com/levoniust/goblin/host/internal/term"
	"github.com/levoniust/goblin/host/internal/vnet"
)

// StartPrivate brings up the private network (unless it is off) and the SSH service inside Goblin.
func (s *Server) StartPrivate(ctx context.Context) {
	s.sshLog = openSSHLog(s.home)
	if s.cfg.PrivateNetwork == "off" {
		return
	}
	s.net = vnet.New(s.home, s.cfg.Name, s.cfg.Port)
	s.admin = vnet.LoadAdmin(s.home, s.cfg.PrivateNetwork)
	if s.cfg.PrivateNetwork != "" && s.admin == nil {
		log.Printf("private network: private_network is set but there is no %s in the data folder; this is not the home computer", vnet.KeyFile)
	}
	s.mesh.UsePrivate(s.net, s.admin != nil)
	s.net.GetKey = s.mesh.NetKey
	if s.admin != nil {
		s.net.GetKey = func(ctx context.Context) (string, string, error) {
			k, err := s.admin.HostKey(ctx, s.cfg.Name, s.id.ID)
			return s.admin.URL, k, err
		}
		go s.sweepPrivate(ctx)
	}
	s.net.OnListen = func(ln net.Listener) {
		srv := s.httpServer()
		stop := context.AfterFunc(ctx, func() { srv.Close() })
		defer stop()
		srv.ServeTLS(ln, "", "")
	}
	go s.net.Run(ctx)
}

// Private describes the private network for the status file and the local page.
func (s *Server) Private() map[string]any {
	if s.net == nil {
		return map[string]any{"phase": "off"}
	}
	return map[string]any{"phase": s.net.Phase(), "addr": s.net.Addr(), "home": s.mesh.HomeID(), "url": s.net.State().URL}
}

func (s *Server) sweepPrivate(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	last := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.sweepNow: // the member list changed: a removed host goes at once
			time.Sleep(time.Second)
		case <-t.C:
		}
		did, err := s.admin.Sweep(ctx, s.mesh.HostAtPrivate, s.log.RemovedPrefix)
		for _, d := range did {
			log.Printf("private network: %s", d)
		}
		if e := errText(err); e != last {
			if last = e; e != "" {
				log.Printf("private network: %s", e)
			}
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// netKey (home computer): a sign-in key for the host that asks, under its own Headscale user. Signed calls from
// approved hosts only. The join answer never carries a key: that call is open to anyone who can reach the port.
func (s *Server) netKey(w http.ResponseWriter, r *http.Request) {
	m, err := s.verify.Check(r, core.URIWithoutAuth(r))
	if err != nil || m.Kind != "host" {
		http.Error(w, "hosts only", http.StatusUnauthorized)
		return
	}
	if s.admin == nil {
		http.Error(w, "this computer hands out no keys", http.StatusNotFound)
		return
	}
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if time.Since(s.keyAt[m.ID]) < 10*time.Second {
		http.Error(w, "too soon", http.StatusTooManyRequests)
		return
	}
	s.keyAt[m.ID] = time.Now()
	k, err := s.admin.HostKey(r.Context(), m.Name, m.ID)
	if err != nil {
		log.Printf("private network: key for %s: %v", m.Name, err)
		http.Error(w, "headscale did not give a key", http.StatusBadGateway)
		return
	}
	log.Printf("private network: gave %s a sign-in key", m.Name)
	writeJSON(w, map[string]string{"url": s.admin.URL, "key": k})
}

// ---- SSH between hosts. The bytes travel as a websocket between Goblin hosts, always with the home computer at one
// end or in the middle. Inside is a normal SSH session, encrypted end to end between the two hosts; the key is the
// host's own Goblin key, so a removed host is out at once.

// meshSSH: another host opens SSH to this host, or (home computer) to a third one.
func (s *Server) meshSSH(w http.ResponseWriter, r *http.Request) {
	m, err := s.verify.Check(r, core.URIWithoutAuth(r))
	if err != nil || m.Kind != "host" {
		http.Error(w, "hosts only", http.StatusUnauthorized)
		return
	}
	if !s.mesh.IsHome() && m.ID != s.mesh.HomeID() {
		http.Error(w, "SSH comes through the home computer", http.StatusForbidden)
		return
	}
	to := r.URL.Query().Get("to")
	if to == "" || to == s.id.ID {
		s.acceptSSH(w, r)
		return
	}
	if !s.mesh.IsHome() {
		http.Error(w, "only the home computer passes SSH on", http.StatusForbidden)
		return
	}
	out, err := s.dialSSH(r.Context(), to)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer out.CloseNow()
	s.sshLogf("ssh: %s goes through here to %s", m.Name, s.memberName(to))
	in, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer in.CloseNow()
	s.pipe(r.Context(), in, out, m.ID, to)
}

func (s *Server) acceptSSH(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Live().SSH {
		http.Error(w, "SSH is switched off on "+s.cfg.Name+" (ssh: off in goblin.yaml)", http.StatusForbidden)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(-1)
	srv := &sshd.Server{HostKey: s.id.Priv, Log: s.sshLogf,
		Started: func(pid int) { term.LowerPriority(pid, s.cfg.ChatPriority) },
		Allow: func(pub ed25519.PublicKey) (string, bool) {
			mem, ok := s.log.Get(core.MemberID(pub))
			return mem.Name, ok && mem.Kind == "host" && mem.Pub == core.B64(pub)
		}}
	if err := srv.Serve(r.Context(), websocket.NetConn(r.Context(), c, websocket.MessageBinary)); err != nil {
		s.sshLogf("ssh: refused: %v", err)
	}
}

// dialSSH opens the SSH path to a host: straight to it from the home computer, else by way of the home computer.
func (s *Server) dialSSH(ctx context.Context, to string) (*websocket.Conn, error) {
	mem, ok := s.log.Get(to)
	if !ok || mem.Kind != "host" {
		return nil, errors.New("no such computer in this network")
	}
	hop := to
	if !s.mesh.IsHome() {
		if hop = s.mesh.HomeID(); hop == "" {
			return nil, errors.New("this network has no home computer yet (docs/PRIVATE-NETWORK.md)")
		}
	}
	addr, pin, ok := s.mesh.PeerTarget(hop)
	if !ok {
		return nil, errors.New(s.memberName(hop) + " is not reachable from " + s.cfg.Name + " right now")
	}
	path := "/mesh/ssh?to=" + url.QueryEscape(to)
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(c, "wss://"+addr+path, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: s.mesh.Transport(pin).(http.RoundTripper)},
		HTTPHeader: http.Header{core.AuthHeader: {s.id.SignRequest(hop, "GET", path)}}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			b := make([]byte, 300)
			n, _ := resp.Body.Read(b)
			if t := strings.TrimSpace(string(b[:n])); t != "" {
				return nil, errors.New(t)
			}
		}
		return nil, err
	}
	ws.SetReadLimit(-1)
	return ws, nil
}

// uiSSH: `goblin ssh-proxy` on this computer (the local page's token proves it is this computer's user).
func (s *Server) uiSSH(w http.ResponseWriter, r *http.Request) {
	out, err := s.dialSSH(r.Context(), r.URL.Query().Get("to"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer out.CloseNow()
	in, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer in.CloseNow()
	s.pipe(r.Context(), in, out, r.URL.Query().Get("to"))
}

// pipe carries a session until either side ends, or one of these hosts is removed from the network.
func (s *Server) pipe(ctx context.Context, a, b *websocket.Conn, hosts ...string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.SetReadLimit(-1)
	b.SetReadLimit(-1)
	x, y := websocket.NetConn(ctx, a, websocket.MessageBinary), websocket.NetConn(ctx, b, websocket.MessageBinary)
	var once sync.Once
	done := make(chan struct{})
	cp := func(dst, src net.Conn) {
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				if _, e := dst.Write(buf[:n]); e != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		once.Do(func() { close(done) })
	}
	go cp(x, y)
	go cp(y, x)
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for open := true; open; {
		select {
		case <-done:
			open = false
		case <-t.C:
			for _, id := range hosts {
				if _, ok := s.log.Get(id); !ok {
					a.CloseNow() // at once: a removed host gets no say in it
					b.CloseNow()
					return
				}
			}
		}
	}
	x.Close()
	y.Close()
}

func (s *Server) memberName(id string) string {
	if m, ok := s.log.Get(id); ok {
		return m.Name
	}
	return id
}

// ssh.log in the data folder: who connected to this computer over SSH, when, and what they ran.
func openSSHLog(home string) *log.Logger {
	f, err := core.OpenLogFile(home, "ssh.log")
	if err != nil {
		return log.Default()
	}
	return log.New(f, "", log.LstdFlags)
}

func (s *Server) sshLogf(f string, a ...any) {
	if s.sshLog != nil {
		s.sshLog.Printf(f, a...)
	}
}

// SSHLogPath is where `goblin ssh` connections are written down.
func SSHLogPath(home string) string { return filepath.Join(home, "ssh.log") }
