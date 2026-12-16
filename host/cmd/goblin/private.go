package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/mesh"
	"github.com/levoniust/goblin/host/internal/server"
	"github.com/levoniust/goblin/host/internal/vnet"
	"golang.org/x/crypto/ssh"
)

const invitePrefix = "goblin://invite/"

// cmdInvite makes the link a new computer needs to join while it is on another network than this one.
func cmdInvite(home string) error {
	cfg, id, lg, err := setup(home)
	if err != nil {
		return err
	}
	a := vnet.LoadAdmin(home, cfg.PrivateNetwork)
	if a == nil {
		return fmt.Errorf("only the home computer (private_network + %s) can invite", vnet.KeyFile)
	}
	st, err := readStatus(home)
	if err != nil {
		return err
	}
	if st.Private.Addr == "" {
		return fmt.Errorf("the private network is not connected (%s)", st.Private.Phase)
	}
	if err := checkPIN(home); err != nil {
		return err
	}
	if cfg.AddComputer != "" {
		l, err := server.NewAddCode(home, cfg.AddComputer)
		if err != nil {
			return err
		}
		fmt.Printf("On the new computer, type one line. It downloads Goblin, installs it and asks to join. Works once, for an hour.\n\n")
		fmt.Printf("Windows (PowerShell):  %s\nLinux:                 %s\n\nThen approve the computer in Switchboard.\n\n", l.Windows, l.Linux)
	}
	k, err := a.InviteKey(context.Background(), 24*time.Hour)
	if err != nil {
		return err
	}
	b, _ := json.Marshal(server.Invite{URL: a.URL, Key: k, Addr: st.Private.Addr, Home: id.ID, Pin: id.Pin, Net: lg.NetID()})
	fmt.Println("If Goblin is already installed and running there, this works too (once, for 24 hours; treat it like a password):")
	fmt.Println()
	fmt.Println("goblin join " + invitePrefix + base64.RawURLEncoding.EncodeToString(b))
	fmt.Println()
	fmt.Println("The computer then waits for your approval, as usual.")
	return nil
}

// joinSetup: the last step of the one-line setup. It trades the address for the invite (which uses the code up), and
// stays until the computer is in the network.
func joinSetup(home, u string, id *core.Identity) error {
	var err error
	for i := 0; i < 30; i++ { // Goblin was started a moment ago
		if _, err = readStatus(home); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	in, err := server.FetchInvite(ctx, u)
	if err != nil {
		return err
	}
	if err := server.WriteControl(home, server.ControlOp{Op: "invite", Invite: in}); err != nil {
		return err
	}
	fmt.Printf("\nNow approve this computer in Switchboard. Its check code: %s\n\n", mesh.CheckCode(id.Pub))
	for end, connected := time.Now().Add(time.Hour), false; time.Now().Before(end); time.Sleep(2 * time.Second) {
		st, err := readStatus(home)
		if err != nil {
			continue
		}
		if !connected && strings.HasPrefix(st.Private.Phase, "connected") {
			connected = true
			fmt.Println("Connected. Waiting for your approval...")
		}
		if len(st.Network.Hosts) > 1 {
			fmt.Printf("Done: %s is in your Goblin network.\n", st.Name)
			return nil
		}
	}
	fmt.Println("Not approved yet. It keeps asking for a day; you can close this window and approve it later.")
	return nil
}

func joinInvite(home, link string, id *core.Identity) error {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(link, invitePrefix))
	if err != nil {
		return errors.New("that invite link is damaged: copy it again")
	}
	in, err := server.ParseInvite(b)
	if err != nil {
		return err
	}
	if err := server.WriteControl(home, server.ControlOp{Op: "invite", Invite: in}); err != nil {
		return err
	}
	fmt.Printf("connecting to the private network, then asking to join. Approve it on your phone; check code %s.\n", mesh.CheckCode(id.Pub))
	fmt.Println("(Goblin must be running here; `goblin status` shows progress)")
	return nil
}

// ---- SSH client side: the computer's own ssh program does the work, Goblin carries the connection.

func sshDir(home string) string { return filepath.Join(home, "ssh") }

// hostAlias is the name a computer has for ssh: its Goblin name in small letters + ".goblin".
func hostAlias(m core.Member, all []core.Member) string {
	n := vnet.Slug(m.Name)
	for _, o := range all {
		if o.Kind == "host" && o.ID != m.ID && vnet.Slug(o.Name) == n {
			return n + "-" + m.ID[:4] + ".goblin"
		}
	}
	return n + ".goblin"
}

var sshMu sync.Mutex

// refreshSSH keeps plain ssh's list of computers right when one joins or leaves, once `goblin ssh` has been used here.
func refreshSSH(home string, id *core.Identity, lg *core.Log) {
	sshMu.Lock()
	defer sshMu.Unlock()
	if _, err := os.Stat(filepath.Join(sshDir(home), "config")); err != nil {
		return
	}
	if _, err := writeSSH(home, id, lg); err != nil {
		log.Printf("ssh list: %v", err)
	}
}

// writeSSH makes the key, known-hosts and config files ssh needs. The host keys come from the signed member list, so
// there is no "are you sure" question and no one in between can pretend to be another computer.
func writeSSH(home string, id *core.Identity, lg *core.Log) (string, error) {
	d := sshDir(home)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	key := filepath.Join(d, "id_goblin")
	if _, err := os.Stat(key); err != nil {
		blk, err := ssh.MarshalPrivateKey(id.Priv, "goblin")
		if err != nil {
			return "", err
		}
		if err := core.WritePrivate(key, pem.EncodeToMemory(blk)); err != nil {
			return "", err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if b := filepath.Base(exe); strings.EqualFold(b, "goblinw.exe") {
		exe = filepath.Join(filepath.Dir(exe), "goblin.exe")
	}
	q := func(s string) string { return `"` + filepath.ToSlash(s) + `"` }
	var kh, cf strings.Builder
	cf.WriteString("# Written by Goblin (goblin ssh); changes here are lost.\n")
	all := lg.Members()
	for _, m := range all {
		if m.Kind != "host" || m.ID == id.ID {
			continue
		}
		p, err := core.UnB64(m.Pub)
		if err != nil {
			continue
		}
		pk, err := ssh.NewPublicKey(ed25519.PublicKey(p))
		if err != nil {
			continue
		}
		fmt.Fprintf(&kh, "%s.goblin %s", m.ID, ssh.MarshalAuthorizedKey(pk))
		fmt.Fprintf(&cf, "\nHost %s %s.goblin\n  HostName %s.goblin\n  HostKeyAlias %s.goblin\n  User goblin\n  IdentityFile %s\n  IdentitiesOnly yes\n"+
			"  UserKnownHostsFile %s\n  StrictHostKeyChecking yes\n  CheckHostIP no\n  ServerAliveInterval 30\n  ProxyCommand %s ssh-proxy --home %s %s\n",
			hostAlias(m, all), m.ID, m.ID, m.ID, q(key), q(filepath.Join(d, "known_hosts")), q(exe), q(home), m.ID)
	}
	if err := core.WritePrivate(filepath.Join(d, "known_hosts"), []byte(kh.String())); err != nil {
		return "", err
	}
	path := filepath.Join(d, "config")
	return path, core.WritePrivate(path, []byte(cf.String()))
}

func cmdSSH(home string, args []string) error {
	_, id, lg, err := setup(home)
	if err != nil {
		return err
	}
	conf, err := writeSSH(home, id, lg)
	if err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "--setup" {
		return sshSetup(conf)
	}
	all := lg.Members()
	if len(args) == 0 {
		fmt.Println("usage: goblin ssh NAME [COMMAND]. Computers:")
		for _, m := range all {
			if m.Kind == "host" && m.ID != id.ID {
				fmt.Printf("  %-24s %s\n", m.Name, hostAlias(m, all))
			}
		}
		return nil
	}
	// ssh's own options may come first: goblin ssh -L 8080:127.0.0.1:8080 NAME
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if len(args[i]) == 2 && strings.ContainsAny(args[i][1:], "BbcDEeFIiJLlmOoPpRSWw") {
			i++
		}
		i++
	}
	if i >= len(args) {
		return errors.New("usage: goblin ssh NAME [COMMAND]")
	}
	want, alias := strings.ToLower(strings.TrimSuffix(args[i], ".goblin")), ""
	for _, m := range all {
		a := hostAlias(m, all)
		if m.Kind == "host" && m.ID != id.ID && (strings.ToLower(m.Name) == want || a == want+".goblin" || m.ID == want) {
			alias = a
		}
	}
	if alias == "" {
		return fmt.Errorf("no other computer called %q (run `goblin ssh` for the list)", args[i])
	}
	args[i] = alias
	c := exec.Command("ssh", append([]string{"-F", conf}, args...)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	}
	return err
}

// sshSetup adds one Include line to the user's own ssh config, so ssh, scp, sftp, git and rsync know NAME.goblin.
func sshSetup(conf string) error {
	h, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	p := filepath.Join(h, ".ssh", "config")
	old, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	line := `Include "` + filepath.ToSlash(conf) + `"`
	if strings.Contains(string(old), line) {
		fmt.Println("already set up: ssh NAME.goblin")
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	// Include must come first: after a Host block it would only apply to that host
	if err := os.WriteFile(p, []byte(line+"\n\n"+string(old)), 0o600); err != nil {
		return err
	}
	fmt.Printf("added one line to %s. Now `ssh NAME.goblin`, scp and sftp work.\n", p)
	return nil
}

// cmdSSHProxy connects ssh's input and output to the running Goblin on this computer (ssh starts it: ProxyCommand).
func cmdSSHProxy(home string, args []string) error {
	if len(args) == 3 && args[0] == "--home" {
		home, args = filepath.FromSlash(args[1]), args[2:]
	}
	if len(args) != 1 {
		return errors.New("usage: goblin ssh-proxy ID")
	}
	cfg, err := core.LoadConfig(home)
	if err != nil {
		return err
	}
	tok, err := server.UIToken(home)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dc, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	ws, resp, err := websocket.Dial(dc, "ws://127.0.0.1:"+strconv.Itoa(cfg.UIPort)+"/ui/api/ssh?to="+args[0],
		&websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {"goblin_ui=" + tok}}})
	if err != nil {
		if resp != nil && resp.Body != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			if t := strings.TrimSpace(string(b)); t != "" {
				return errors.New(t)
			}
		}
		return fmt.Errorf("Goblin is not running on this computer: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	c := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	go func() {
		io.Copy(c, os.Stdin)
		c.Close()
	}()
	io.Copy(os.Stdout, c)
	return nil
}
