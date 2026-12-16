package itest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/vnet"
)

// The private network needs a real Headscale server, so this test only runs when asked:
//
//	GOBLIN_TEST_HEADSCALE=https://headscale.example.com GOBLIN_TEST_HEADSCALE_KEYFILE=/path/key go test ./itest -run Private -v
func TestPrivateNetwork(t *testing.T) {
	url, kf := os.Getenv("GOBLIN_TEST_HEADSCALE"), os.Getenv("GOBLIN_TEST_HEADSCALE_KEYFILE")
	if url == "" || kf == "" {
		t.Skip("no Headscale server given")
	}
	key, err := os.ReadFile(kf)
	if err != nil {
		t.Fatal(err)
	}
	A := newHost(t, "itest-home", 18411, map[string]any{"prefer_hub": true, "private_network": url})
	os.WriteFile(filepath.Join(A.home, vnet.KeyFile), key, 0o600)
	// beta: no LAN address, no LAN discovery, so only the private network connects it (a laptop away from home)
	B := newHost(t, "itest-away", 18412, map[string]any{"test_private_only": true, "ui_port": 18612, "keeper_port": 18712})
	run := func(h *host, in string, args ...string) (string, error) {
		c := exec.Command(bin, args...)
		c.Env = append(os.Environ(), "GOBLIN_HOME="+h.home)
		c.Stdin = strings.NewReader(in)
		b, err := c.CombinedOutput()
		return string(b), err
	}
	status := func(h *host) string { s, _ := run(h, "", "status"); return s }
	defer func() {
		if t.Failed() {
			for _, h := range []*host{A, B} {
				t.Logf("---- %s\n%s\n%s", h.name, status(h), h.out)
			}
		}
	}()
	A.start(t)
	waitFor(t, "home on the private network", 60*time.Second, func() bool { return strings.Contains(status(A), "connected as") })
	out, err := run(A, "4821\n", "invite")
	if err != nil {
		t.Fatalf("invite: %v %s", err, out)
	}
	link := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "goblin join ") {
			link = strings.Fields(l)[2]
		}
	}
	B.start(t)
	time.Sleep(3 * time.Second)
	if out, err := run(B, "", "join", link); err != nil {
		t.Fatalf("join: %v %s", err, out)
	}
	waitFor(t, "the join request at home", 60*time.Second, func() bool { return strings.Contains(status(A), B.id+"  host") })
	run(A, "", "ssh") // writes the list for plain ssh, still without the new computer
	inList := func() bool {
		b, _ := os.ReadFile(filepath.Join(A.home, "ssh", "config"))
		return strings.Contains(string(b), "itest-away.goblin")
	}
	if inList() {
		t.Fatal("a computer that is not approved is in the ssh list")
	}
	if out, err := run(A, "y\n4821\n", "approve", B.id); err != nil {
		t.Fatalf("approve: %v %s", err, out)
	}
	waitFor(t, "both online over the private network", 60*time.Second, func() bool {
		return strings.Contains(status(B), "itest-home       online") && strings.Contains(status(A), "(over the private network)")
	})

	waitFor(t, "the new computer in the ssh list", 5*time.Second, inList)
	for _, p := range [][2]*host{{A, B}, {B, A}} {
		to := p[1].name
		out, err := run(p[0], "", "ssh", to, "echo hello from $GOBLIN_HOME")
		if err != nil || !strings.Contains(out, "hello from "+p[1].home) {
			t.Fatalf("ssh %s -> %s: %v %q", p[0].name, to, err, out)
		}
		if out, err := run(p[0], "piped text", "ssh", to, "cat; exit 7"); err == nil || !strings.Contains(out, "piped text") || err.(*exec.ExitError).ExitCode() != 7 {
			t.Fatalf("input and exit code: %v %q", err, out)
		}
	}
	// files: 5 MB there with scp, checksum over ssh
	src := filepath.Join(A.home, "big")
	os.WriteFile(src, []byte(strings.Repeat("0123456789abcdef", 5<<16)), 0o600)
	cp := exec.Command("scp", "-q", "-F", filepath.Join(A.home, "ssh", "config"), src, "itest-away.goblin:"+filepath.Join(B.home, "copy"))
	if b, err := cp.CombinedOutput(); err != nil {
		t.Fatalf("scp: %v %s", err, b)
	}
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(filepath.Join(B.home, "copy"))
	if string(a) != string(b) {
		t.Fatalf("scp copy differs: %d / %d bytes", len(a), len(b))
	}
	// off switch, live
	cfgp := filepath.Join(B.home, "goblin.yaml")
	y, _ := os.ReadFile(cfgp)
	os.WriteFile(cfgp, []byte(strings.Replace(string(y), `ssh: "on"`, `ssh: "off"`, 1)), 0o600)
	waitFor(t, "ssh off", 15*time.Second, func() bool {
		out, err := run(A, "", "ssh", B.name, "echo no")
		return err != nil && strings.Contains(out, "switched off")
	})
	l, _ := os.ReadFile(filepath.Join(B.home, "ssh.log"))
	if !strings.Contains(string(l), "itest-home runs: echo hello") {
		t.Fatalf("ssh.log: %s", l)
	}
	// removal ends the access: Goblin and Headscale
	if out, err := run(A, "y\n4821\n", "remove", B.id); err != nil {
		t.Fatalf("remove: %v %s", err, out)
	}
	waitFor(t, "removed from Headscale", 60*time.Second, func() bool { return strings.Contains(A.out.String(), ": removed ") })
	waitFor(t, "removed from the ssh list", 5*time.Second, func() bool { return !inList() })
	if out, err := run(A, "", "ssh", B.name, "echo no"); err == nil {
		t.Fatalf("ssh after removal: %s", out)
	}
	fmt.Println("private network ok")
}
