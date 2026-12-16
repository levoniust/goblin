package mesh

import (
	"context"
	"errors"
	"log"
	"net"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/vnet"
)

// The private network (internal/vnet): a second way to reach every host, on any network. Its addresses are kept
// apart from the normal ones, because only Goblin itself can open them (the app can't).

// UsePrivate connects the mesh to the private network. isHome: this host is the one that hands out sign-in keys.
func (m *Mesh) UsePrivate(n *vnet.Net, isHome bool) {
	m.priv, m.isHome = n, isHome
	d := &net.Dialer{Timeout: 4 * time.Second, KeepAlive: 20 * time.Second}
	m.clients.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if vnet.IPOf(addr) != "" {
			return n.Dial(ctx, addr)
		}
		return d.DialContext(ctx, network, addr)
	}
	n.OnPeers = m.privatePeers
}

func (m *Mesh) privateAddr() string {
	if m.priv == nil {
		return ""
	}
	return m.priv.Addr()
}

// privatePeers: addresses online on the private network. Ones that belong to no known host yet are asked who they are.
func (m *Mesh) privatePeers(addrs []string) {
	for _, a := range addrs {
		m.mu.Lock()
		known := false
		for _, p := range m.peers {
			if p.Priv == a {
				known = true
				if time.Since(p.LastOK) > m.beat()+5*time.Second {
					select {
					case m.kick <- p.ID:
					default:
					}
				}
			}
		}
		m.mu.Unlock()
		if !known {
			m.addCandidate(a)
		}
	}
}

// HostAtPrivate tells which host uses this private IP: a member with its name, or name "" for one that was removed.
func (m *Mesh) HostAtPrivate(ip string) (name, id string) {
	m.mu.Lock()
	id = m.privSeen[ip]
	m.mu.Unlock()
	if mem, ok := m.Log.Get(id); ok {
		return mem.Name, id
	}
	if m.Log.Removed(id) {
		return "", id
	}
	return "", ""
}

// IsHome: this host hands out the private network's keys, and SSH between hosts goes through it.
func (m *Mesh) IsHome() bool { return m.isHome }

// HomeID is the home computer as this host knows it: the first one it met, for as long as that one is a member.
func (m *Mesh) HomeID() string {
	if m.isHome {
		return m.id.ID
	}
	if m.priv == nil {
		return ""
	}
	if h := m.priv.State().Home; h != "" {
		if mem, ok := m.Log.Get(h); ok && mem.Kind == "host" {
			return h
		}
		if !m.Log.Removed(h) {
			return "" // invited, not approved yet
		}
	}
	m.mu.Lock()
	found := ""
	for id, p := range m.peers {
		if p.Hello.NetHome && time.Since(p.LastOK) < m.failover() && (found == "" || id < found) {
			found = id
		}
	}
	m.mu.Unlock()
	if found != "" {
		log.Printf("private network: %s is the home computer", found)
		m.priv.SetHome(found)
	}
	return found
}

// NetKey asks the home computer for a sign-in key (a signed call: only an approved host gets one).
func (m *Mesh) NetKey(ctx context.Context) (url, key string, err error) {
	h := m.HomeID()
	if h == "" {
		return "", "", nil
	}
	addr, pin, ok := m.PeerTarget(h)
	if !ok {
		return "", "", errors.New("the home computer is not reachable from here")
	}
	var r struct{ URL, Key string }
	if err := m.call(ctx, addr, pin, h, "POST", "/mesh/netkey", map[string]any{}, &r); err != nil {
		return "", "", err
	}
	return r.URL, r.Key, nil
}

func (m *Mesh) privHome() string {
	if m.priv == nil {
		return ""
	}
	return m.priv.State().Home
}

func isPrivate(addr string) bool { return strings.Contains(addr, vnet.Suffix) }
