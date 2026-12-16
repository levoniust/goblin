package vnet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"tailscale.com/envknob"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/netns"
	"tailscale.com/tsnet"
)

// Suffix marks a private-network address ("100-64-0-3.goblin-net:8200"). It is a name on purpose: a normal Tailscale
// on the same computer uses the same 100.x range, so a bare IP would not say which network it belongs to.
const Suffix = ".goblin-net"

// HostName turns a private IP into its Goblin name.
func HostName(ip string) string { return strings.ReplaceAll(ip, ".", "-") + Suffix }

// IPOf turns "100-64-0-3.goblin-net[:port]" into "100.64.0.3"; "" when addr is not a private-network address.
func IPOf(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		h = addr
	}
	b, ok := strings.CutSuffix(h, Suffix)
	if !ok {
		return ""
	}
	ip := net.ParseIP(strings.ReplaceAll(b, "-", "."))
	if ip == nil || ip.To4() == nil {
		return ""
	}
	return ip.String()
}

// State is remembered between runs (private-net.json).
type State struct {
	URL  string `json:"url"`
	Key  string `json:"key,omitempty"` // an invite's sign-in key, kept until the first connection worked
	Home string `json:"home"`          // host id of the home computer (it hands out sign-in keys and may open SSH here)
}

// Net is this host's private-network node.
type Net struct {
	home string // data folder
	name string
	port int

	// GetKey asks for a sign-in key: from Headscale itself (home computer) or from the home computer.
	GetKey func(ctx context.Context) (url, key string, err error)
	// OnListen serves Goblin's API on the private network.
	OnListen func(ln net.Listener)
	// OnPeers is told the addresses ("name:port") of the computers online on the private network.
	OnPeers func(addrs []string)

	mu     sync.Mutex
	st     State
	srv    *tsnet.Server
	ip     string
	phase  string
	kick   chan struct{}
	fresh  bool // an invite just came in
	detail *log.Logger
}

func New(home, name string, port int) *Net {
	// Goblin's network is private: no client logs to Tailscale's log service
	envknob.SetNoLogsNoSupport()
	// Use the computer's normal routes. The library would tie its connections to the Wi-Fi or cable directly, to keep a
	// VPN out of its own tunnel; Goblin makes no tunnel interface, and a normal Tailscale with an exit node (or another
	// VPN) blocks connections that go around it (seen on a Windows laptop, 2026-12-16).
	netns.SetEnabled(false)
	// Going through that other VPN, our packets must fit inside its packets (1280 for Tailscale); the library's 1280 becomes
	// up to 1360 on the wire, which gets cut up and made copies over mobile data more than ten times slower.
	if os.Getenv("TS_DEBUG_MTU") == "" {
		envknob.Setenv("TS_DEBUG_MTU", "1200")
	}
	n := &Net{home: home, name: name, port: port, phase: "off", kick: make(chan struct{}, 1)}
	core.ReadJSON(n.statePath(), &n.st)
	if f, err := core.OpenLogFile(home, "private-net.log"); err == nil {
		n.detail = log.New(f, "", log.LstdFlags)
	}
	return n
}

func (n *Net) statePath() string { return filepath.Join(n.home, "private-net.json") }
func (n *Net) dir() string       { return filepath.Join(n.home, "private-net") }

// State returns the remembered server and home computer.
func (n *Net) State() State {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

// SetHome remembers the home computer.
func (n *Net) SetHome(id string) {
	n.mu.Lock()
	n.st.Home = id
	st := n.st
	n.mu.Unlock()
	core.WriteJSON(n.statePath(), st)
}

// UseInvite signs in with an invite's key (a new computer away from home).
func (n *Net) UseInvite(url, key, home string) {
	n.mu.Lock()
	n.st = State{URL: url, Key: key, Home: home}
	n.fresh = true
	st := n.st
	n.mu.Unlock()
	core.WriteJSON(n.statePath(), st)
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

// Addr is this host's private address ("100-64-0-3.goblin-net:8200"), "" while not connected.
func (n *Net) Addr() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ip == "" {
		return ""
	}
	return net.JoinHostPort(HostName(n.ip), strconv.Itoa(n.port))
}

// Phase is for people: off, waiting for a key, connecting, connected.
func (n *Net) Phase() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.phase
}

func (n *Net) setPhase(p string) {
	n.mu.Lock()
	old := n.phase
	n.phase = p
	n.mu.Unlock()
	if old != p {
		log.Printf("private network: %s", p)
	}
}

// Dial opens a connection to a private-network address.
func (n *Net) Dial(ctx context.Context, addr string) (net.Conn, error) {
	ip := IPOf(addr)
	_, port, err := net.SplitHostPort(addr)
	if ip == "" || err != nil {
		return nil, fmt.Errorf("not a private-network address: %s", addr)
	}
	n.mu.Lock()
	s, up := n.srv, n.ip != ""
	n.mu.Unlock()
	if s == nil || !up {
		return nil, errors.New("the private network is not connected")
	}
	return s.Dial(ctx, "tcp", net.JoinHostPort(ip, port))
}

// Run keeps the node signed in until ctx ends. It never blocks the rest of Goblin: without Headscale or the
// internet, hosts on the same LAN still find each other as before.
func (n *Net) Run(ctx context.Context) {
	defer n.stop()
	var lastKey, loginSince time.Time
	wait := time.Duration(0)
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		n.mu.Lock()
		srv, st, fresh := n.srv, n.st, n.fresh
		n.fresh = false
		n.mu.Unlock()
		switch {
		case fresh || srv == nil && st.Key != "":
			n.start(st.URL, st.Key)
			loginSince = time.Time{}
		case srv == nil && st.URL != "" && signedIn(n.dir()):
			n.start(st.URL, "")
		case srv == nil:
			if time.Since(lastKey) > wait {
				lastKey = time.Now()
				if n.fetchAndStart(ctx) { // nobody to ask yet: look again soon (a host that was just approved)
					wait = 20 * time.Second
				} else {
					wait = 3 * time.Second
				}
			}
		default:
			s := n.status(ctx, srv)
			if s == nil {
				break
			}
			if s.BackendState == "NeedsLogin" {
				if loginSince.IsZero() {
					loginSince = time.Now()
				}
				// the server does not know this node (any more): ask for a new key
				if time.Since(loginSince) > 20*time.Second && time.Since(lastKey) > time.Minute {
					lastKey = time.Now()
					n.fetchAndStart(ctx)
				}
			} else {
				loginSince = time.Time{}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-n.kick:
		case <-t.C:
		}
	}
}

func signedIn(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "tailscaled.state"))
	return err == nil
}

// fetchAndStart reports whether there was someone to ask for a key.
func (n *Net) fetchAndStart(ctx context.Context) bool {
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u, key, err := n.GetKey(c)
	if err != nil {
		n.setPhase("waiting for a sign-in key: " + err.Error())
		return true
	}
	if u == "" {
		return false // nobody in this network runs a private network
	}
	n.mu.Lock()
	changed := n.st.URL != u
	n.st.URL = u
	st := n.st
	n.mu.Unlock()
	if changed {
		n.stop()
		os.RemoveAll(n.dir()) // another server: the old sign-in means nothing there
		core.WriteJSON(n.statePath(), st)
	}
	n.start(u, key)
	return true
}

func (n *Net) stop() {
	n.mu.Lock()
	s := n.srv
	n.srv, n.ip = nil, ""
	n.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

func (n *Net) start(url, key string) {
	n.stop()
	n.setPhase("connecting")
	os.MkdirAll(n.dir(), 0o700)
	// the library's own messages go to private-net.log, for when a connection does not come up
	quiet := func(f string, a ...any) {
		if l := n.detail; l != nil && !strings.HasPrefix(f, "[v") {
			l.Printf(f, a...)
		}
	}
	s := &tsnet.Server{Dir: n.dir(), Hostname: Slug(n.name), ControlURL: url, AuthKey: key, Logf: quiet, UserLogf: quiet}
	if err := s.Start(); err != nil {
		n.setPhase("not available: " + err.Error())
		return
	}
	ln, err := s.Listen("tcp", ":"+strconv.Itoa(n.port))
	if err != nil {
		s.Close()
		n.setPhase("not available: " + err.Error())
		return
	}
	n.mu.Lock()
	n.srv = s
	n.mu.Unlock()
	if n.OnListen != nil {
		go n.OnListen(ln)
	}
}

func (n *Net) status(ctx context.Context, s *tsnet.Server) *ipnstate.Status {
	lc, err := s.LocalClient()
	if err != nil {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	st, err := lc.Status(c)
	if err != nil {
		return nil
	}
	ip := ""
	if st.BackendState == "Running" {
		for _, a := range st.TailscaleIPs {
			if a.Is4() {
				ip = a.String()
			}
		}
	}
	n.mu.Lock()
	n.ip = ip
	used := ip != "" && n.st.Key != ""
	if used {
		n.st.Key = ""
	}
	save := n.st
	n.mu.Unlock()
	if used {
		core.WriteJSON(n.statePath(), save)
	}
	if ip == "" {
		n.setPhase("connecting")
		return st
	}
	n.setPhase("connected as " + ip)
	var addrs []string
	for _, p := range st.Peer {
		if !p.Online {
			continue
		}
		for _, a := range p.TailscaleIPs {
			if a.Is4() {
				addrs = append(addrs, net.JoinHostPort(HostName(a.String()), strconv.Itoa(n.port)))
			}
		}
	}
	if n.OnPeers != nil {
		n.OnPeers(addrs)
	}
	return st
}
