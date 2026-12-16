package mesh

import (
	"net"
	"slices"
	"testing"
)

func TestPrivateAddresses(t *testing.T) {
	_, home, _ := net.ParseCIDR("192.168.1.0/24")
	got := nearAddrs([]string{"10.0.1.91:8200", "192.168.1.45:8200", "name:8200", "100.64.0.3:8200"}, []*net.IPNet{home})
	if !slices.Equal(got, []string{"192.168.1.45:8200"}) {
		t.Fatalf("near: %v", got)
	}
	// an address moves to the host that has it now, and is remembered for a host that gets removed
	a, b := &Peer{ID: "a", Priv: "100-64-0-3.goblin-net:8200"}, &Peer{ID: "b"}
	m := &Mesh{peers: map[string]*Peer{"a": a, "b": b}, privSeen: map[string]string{}}
	m.setPrivLocked(b, "100-64-0-3.goblin-net:8200")
	if a.Priv != "" || b.Priv == "" || m.privSeen["100.64.0.3"] != "b" {
		t.Fatalf("%+v %+v %v", a, b, m.privSeen)
	}
}
