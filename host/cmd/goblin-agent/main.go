// goblin-agent: lets an AI agent on one computer use the Goblin network like the app does: list chats on any host,
// start one, type into it and read its screen. Agents use it to hand work to each other (2026-11-16: "get claude
// on the surface to help").
//
//	GOBLIN_PIN=xxxx goblin-agent pair [NAME]     once: pair this agent as a client of the local host (key kept in
//	                                             ~/.config/goblin-agent, user-only)
//	goblin-agent hosts                           hosts of the network, online or not
//	goblin-agent list HOST                       chats on HOST (name or id) with their status
//	goblin-agent alerts HOST                     HOST's recent alerts (newest first)
//	goblin-agent launchers HOST                  what HOST can start
//	goblin-agent models HOST                     HOST's local model servers and what they have loaded
//	goblin-agent new HOST KIND [NAME] [CWD] [--prompt TEXT]
//	                                             start a chat, prints its id; --prompt is typed in once it is ready
//	goblin-agent nodes [--json]                  every computer: online, power, launchers (model, local), loaded models,
//	                                             busy chats: what the Overlord plans with
//	goblin-agent wait HOST CHAT [SECONDS]        until the chat stops working (done, permission, question, ended);
//	                                             prints the status and its last message (default 1800 s). A Claude
//	                                             chat stopped by its account prints limited / login / billing / error
//	                                             instead of done, then "until TIME · message" (0.5.0)
//	goblin-agent last HOST CHAT                  the chat's last message (its newest alert)
//	goblin-agent ask [HOST/]MODEL "question" [--system TEXT]
//	                                             ask any model on the network directly (no chat): finds the
//	                                             computer that has it (loaded first) and prints the answer
//	goblin-agent tests [pause|resume|again ID]   what the automatic model tests do, and their buttons
//	goblin-agent bridge HOST SERVER MODEL PORT   ONE model of one computer on 127.0.0.1:PORT, never another one (model tests)
//	goblin-agent gateway [PORT]                  an OpenAI-compatible endpoint on 127.0.0.1:PORT (default 8209) for every
//	                                             model on the network, ids "Host:model"
//	goblin-agent overlord DIR [HARNESS ARGS]     the Overlord launcher (once `overlord`): gateway + DIR/opencode.json listing
//	                                             every network model + OpenCode in DIR (local only);
//	                                             GOBLIN_HARNESS=kilo uses Kilo Code and kilo.json instead
//	--local-only (or GOBLIN_LOCAL_ONLY=1)        never start a launcher that is not on a local model
//	goblin-agent new any NAME [--send FILE|FOLDER]... [--repo DIR] --prompt TEXT   a helper on the strongest, then fastest
//	                                             free place on the network; files or a git project go with it; prints HOST ID
//	goblin-agent speeds [--force]                measure new computers (--force: all), print where the next agents would go
//	goblin-agent get HOST PATH LOCALFILE         fetch a file from another computer
//	--level L                                    new any: how hard the task is (easy, medium, hard, very-hard): Goblin weighs
//	                                             each place's chance (model ranking) against its speed
//	--why TEXT                                   new HOST in the orchestrator: what the work needs on that computer; without
//	                                             it Goblin chooses (exit 8)
//	--keep                                       new: a chat for the user, not a helper: `finish` does not close it
//	--force                                      new: start a Claude launcher even when its account is marked as not
//	                                             working (usage limit, login, payment); without it: exit 5
//	goblin-agent type HOST CHAT TEXT...          type TEXT and press Enter
//	goblin-agent keys HOST CHAT KEY...           press keys (Enter, Escape, Up, C-c, ...)
//	goblin-agent screen HOST CHAT [LINES]        print the chat's screen
//	goblin-agent stop HOST CHAT                  end a chat
//
// A host that does not answer directly is reached through the local host's relay (which finds the way on).
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

type hostRef struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Pin   string   `json:"pin"`
	Addrs []string `json:"addrs"`
	addr  string
}

type state struct {
	Seed  string  `json:"seed"`  // ed25519 seed (b64)
	Local hostRef `json:"local"` // the host this agent paired with (its relay is the fallback route)
}

var (
	dir = filepath.Join(os.Getenv("HOME"), ".config", "goblin-agent")
	st  state
	id  *core.Identity
)

func die(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "goblin-agent: "+f+"\n", a...)
	quit(1)
}

// quit: os.Exit does not run deferred calls, so a lock this process holds is given back here.
func quit(code int) {
	held.Range(func(k, _ any) bool { os.Remove(k.(string)); return true })
	os.Exit(code)
}

func pinned(pin string, t time.Duration) *http.Client {
	return &http.Client{Timeout: t, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			s := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if hex.EncodeToString(s[:]) != pin {
				return errors.New("certificate pin mismatch")
			}
			return nil
		}}}}
}

func answers(h *hostRef) bool {
	for _, a := range h.Addrs {
		resp, err := pinned(h.Pin, 3*time.Second).Get("https://" + a + "/api/ping")
		if err != nil {
			continue
		}
		var p struct{ ID string }
		json.NewDecoder(resp.Body).Decode(&p)
		resp.Body.Close()
		if p.ID == h.ID {
			h.addr = a
			return true
		}
	}
	return false
}

// call: a signed request for host h, directly when it answers, else through the local host's relay.
func call(h *hostRef, method, path string, body, out any) error {
	return callT(h, method, path, body, out, 60*time.Second)
}

func callT(h *hostRef, method, path string, body, out any, timeout time.Duration) error {
	if h.addr == "" {
		answers(h)
	}
	addr, pin, u := h.addr, h.Pin, path
	if addr == "" {
		l := st.Local
		if !answers(&l) {
			return fmt.Errorf("%s does not answer, nor does %s (the relay)", h.Name, l.Name)
		}
		addr, pin, u = l.addr, l.Pin, "/relay/"+h.ID+path
	}
	var rd io.Reader
	if raw, ok := body.([]byte); ok {
		rd = bytes.NewReader(raw)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "https://"+addr+u, rd)
	req.Header.Set(core.AuthHeader, id.SignRequest(h.ID, method, path))
	resp, err := pinned(pin, timeout).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%d %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
		return nil
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// callRaw: a file's bytes as the request ([]byte) or the answer (*[]byte).
func callRaw(h *hostRef, method, path string, body []byte, out any) error {
	var in any
	if body != nil {
		in = body
	}
	return callT(h, method, path, in, out, 2*time.Minute)
}

func load() {
	b, err := os.ReadFile(filepath.Join(dir, "agent.json"))
	if err != nil || json.Unmarshal(b, &st) != nil {
		die("not paired: run GOBLIN_PIN=xxxx goblin-agent pair")
	}
	seed, err := core.UnB64(st.Seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		die("broken key file %s", filepath.Join(dir, "agent.json"))
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	id = &core.Identity{Priv: priv, Pub: pub, ID: core.MemberID(pub)}
}

func pair(name string) {
	pin := os.Getenv("GOBLIN_PIN")
	if pin == "" {
		die("set GOBLIN_PIN (the Goblin PIN of this host)")
	}
	cmd := exec.Command("goblin", "pair")
	cmd.Stdin = strings.NewReader(pin + "\n")
	out, _ := cmd.CombinedOutput()
	link := regexp.MustCompile(`goblin://pair/[A-Za-z0-9_=-]+`).FindString(string(out))
	if link == "" {
		die("goblin pair gave no link: %s", out)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(link[len("goblin://pair/"):], "="))
	var L struct {
		ID, N, C, K string
		H           []string
	}
	json.Unmarshal(raw, &L)
	_, priv, _ := ed25519.GenerateKey(nil)
	st = state{Seed: core.B64(priv.Seed()), Local: hostRef{ID: L.ID, Name: L.N, Pin: L.C, Addrs: L.H}}
	pub := priv.Public().(ed25519.PublicKey)
	id = &core.Identity{Priv: priv, Pub: pub, ID: core.MemberID(pub)}
	l := st.Local
	if !answers(&l) {
		die("%s does not answer on %v", l.Name, l.Addrs)
	}
	if err := call(&l, "POST", "/api/pair", map[string]any{"code": L.K, "name": name, "pub": core.B64(pub)}, nil); err != nil {
		die("pair: %v", err)
	}
	os.MkdirAll(dir, 0o700)
	b, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), b, 0o600); err != nil {
		die("%v", err)
	}
	fmt.Printf("paired as %q (client %s) with %s\n", name, id.ID, l.Name)
}

type netView struct {
	Hub   string `json:"hub"`
	Hosts []struct {
		hostRef
		Online bool   `json:"online"`
		Via    string `json:"via"`
	} `json:"hosts"`
}

func network() netView {
	nv, err := tryNetwork()
	if err != nil {
		die("%v", err)
	}
	return nv
}

// tryNetwork: the network as this host sees it, or an error (the gateway must not exit when its host restarts).
func tryNetwork() (netView, error) {
	var nv netView
	l := st.Local
	if err := call(&l, "GET", "/api/network", nil, &nv); err != nil {
		return nv, fmt.Errorf("network from %s: %v", l.Name, err)
	}
	return nv, nil
}

func findHost(q string) *hostRef {
	for _, h := range network().Hosts {
		if strings.EqualFold(h.Name, q) || h.ID == q {
			r := h.hostRef
			return &r
		}
	}
	die("no host %q (goblin-agent hosts)", q)
	return nil
}

var localOnly = os.Getenv("GOBLIN_LOCAL_ONLY") == "1"

// new --force: start a launcher whose account is marked as not working
var force bool

// plan --one-piece TEXT: why a big step cannot be divided
var onePiece string

// new HOST --why TEXT: why the Overlord names the computer itself
var why string

// new any / speeds --level: how hard the task is (elo.go)
var level string

// isOverlord: this runs in the Overlord's chat. "orchestrator" was its name until 2026-12-21 and still is the launcher's
// kind on the computers, so both count (the rule about paid cloud agents hangs on this).
func isOverlord() bool {
	k := os.Getenv("GOBLIN_KIND")
	return k == "orchestrator" || k == "overlord"
}

// new any --send FILE: files the helper needs, copied to the computer it runs on
var sendFiles []string

// new any --repo DIR: a git project the helper works on, sent as a bundle; its work comes back as one
var sendRepoDir string

// new --keep: a chat for the user, not a helper of this job: `finish` leaves it open
var keep bool

// flags pulls --local-only and --prompt TEXT out of the arguments (they may come anywhere).
var system string

// commands whose third argument is a chat id
var chatCmds = map[string]bool{"wait": true, "last": true, "type": true, "keys": true, "screen": true, "stop": true}

// ask: --image FILE / --audio FILE (kind, path)
var attach [][2]string

// review: --task --diff --tests --not --model
var reviewArgs = map[string]string{}

// finish: --done --not-done --needs
var endReport = map[string]string{}

// ask-tim: --option (repeatable) and --wait SECONDS (0 = until answered)
var (
	options []string
	waitFor time.Duration
)

func flags(in []string) (args []string, prompt string, asJSON bool) {
	for i := 0; i < len(in); i++ {
		switch in[i] {
		case "--system":
			if i+1 < len(in) {
				system = in[i+1]
				i++
			}
		case "--local-only":
			localOnly = true
		case "--force":
			force = true
		case "--level":
			if i+1 < len(in) {
				if level = levelOf(in[i+1]); level == "" {
					die("--level %q: how hard is the task? easy, medium, hard or very-hard", in[i+1])
				}
				i++
			}
		case "--why":
			if i+1 < len(in) {
				why = in[i+1]
				i++
			}
		case "--one-piece":
			if i+1 < len(in) {
				onePiece = in[i+1]
				i++
			}
		case "--repo":
			if i+1 < len(in) {
				sendRepoDir = in[i+1]
				i++
			}
		case "--send":
			if i+1 < len(in) {
				sendFiles = append(sendFiles, in[i+1])
				i++
			}
		case "--keep":
			keep = true
		case "--json":
			asJSON = true
		case "--option":
			if i+1 < len(in) {
				options = append(options, in[i+1])
				i++
			}
		case "--wait":
			if i+1 < len(in) {
				if n, err := strconv.Atoi(in[i+1]); err == nil {
					waitFor = time.Duration(n) * time.Second
				}
				i++
			}
		case "--image", "--audio":
			if i+1 < len(in) {
				attach = append(attach, [2]string{in[i][2:], in[i+1]})
				i++
			}
		case "--task", "--diff", "--tests", "--not", "--model":
			if i+1 < len(in) {
				reviewArgs[in[i][2:]] = in[i+1]
				i++
			}
		case "--done", "--not-done", "--needs":
			if i+1 < len(in) {
				endReport[in[i][2:]] = in[i+1]
				i++
			}
		case "--prompt":
			if i+1 < len(in) {
				prompt = in[i+1]
				i++
			}
		default:
			args = append(args, in[i])
		}
	}
	return args, prompt, asJSON
}

func main() {
	a, prompt, asJSON := flags(os.Args[1:])
	if len(a) == 0 {
		fmt.Println(strings.SplitN(usage, "\n\n", 2)[0])
		os.Exit(2)
	}
	if a[0] == "help" || a[0] == "--help" || a[0] == "-h" {
		fmt.Println(strings.ReplaceAll(strings.SplitN(usage, "\n\n", 2)[0], " | ", "\n  goblin-agent "))
		return
	}
	if a[0] == "pair" {
		name := "goblin-agent"
		if len(a) > 1 {
			name = strings.Join(a[1:], " ")
		}
		pair(name)
		return
	}
	load()
	// chat ids are "@12"; models often drop the @ ("12"): accept both
	if chatCmds[a[0]] && len(a) > 2 {
		if _, err := strconv.Atoi(a[2]); err == nil {
			a[2] = "@" + a[2]
		}
	}
	need := func(n int) {
		if len(a) < n {
			die("%s: missing arguments", a[0])
		}
	}
	if a[0] == "ask-cloud" {
		askCloud(a, waitFor)
		return
	}
	if boardCmd(a, options, waitFor) {
		return
	}
	if !asJSON && (chatCmds[a[0]] || a[0] == "new" || a[0] == "nodes" || a[0] == "review") {
		defer remindNews()
	}
	switch a[0] {
	case "hosts":
		nv := network()
		for _, h := range nv.Hosts {
			s := "offline"
			if h.Online {
				s = "online"
			}
			if h.Via != "" {
				s += " via " + h.Via
			}
			if h.ID == nv.Hub {
				s += " HUB"
			}
			fmt.Printf("%-12s %s  %s\n", h.Name, h.ID, s)
		}
	case "list":
		need(2)
		var ss []map[string]any
		if err := call(findHost(a[1]), "GET", "/api/sessions", nil, &ss); err != nil {
			die("%v", err)
		}
		for _, s := range ss {
			fmt.Printf("%v\t%v\t%v\t%v\t%v\n", s["id"], s["name"], s["status"], s["command"], s["cwd"])
		}
	case "nodes":
		nodes(asJSON)
	case "gateway":
		port := 8209
		if len(a) > 1 {
			fmt.Sscan(a[1], &port)
		}
		gateway(port)
	case "tests":
		tests(a[1:])
	case "bridge":
		need(5)
		port := 0
		fmt.Sscan(a[4], &port)
		bridge(a[1], a[2], a[3], port)
	case "overlord", "orchestrate": // orchestrate: its name until 2026-12-21, still in older settings
		need(2)
		overlord(a[1], a[2:])
	case "ask":
		need(3)
		ask(a[1], strings.Join(a[2:], " "))
	case "review":
		review(reviewArgs["task"], reviewArgs["diff"], reviewArgs["tests"], reviewArgs["not"], reviewArgs["model"])
	case "route":
		need(2)
		showRoute(a[1], asJSON)
	case "pause", "resume":
		need(2)
		h := findHost(a[1])
		var out struct{ Accepting bool }
		if err := call(h, "POST", "/api/load/accepting", map[string]any{"on": a[0] == "resume"}, &out); err != nil {
			die("%s: %v", h.Name, err)
		}
		fmt.Printf("%s: %s\n", h.Name, map[bool]string{true: "takes routed model work", false: "routed model work paused (asking it by name still works)"}[out.Accepting])
	case "wait":
		need(3)
		secs := 1800
		if len(a) > 3 {
			fmt.Sscan(a[3], &secs)
		}
		waitChat(findHost(a[1]), a[2], time.Duration(secs)*time.Second)
	case "last":
		need(3)
		h := findHost(a[1])
		fmt.Println(lastMessage(h, paneOf(h, a[2])))
	case "alerts":
		need(2)
		var al []map[string]any
		if err := call(findHost(a[1]), "GET", "/api/alerts", nil, &al); err != nil {
			die("%v", err)
		}
		for _, x := range al {
			fmt.Printf("%v\t%v\t%v\t%v\t%v\t%.80v\n", x["id"], x["pane"], x["type"], x["state"], x["title"], x["body"])
		}
	case "models":
		need(2)
		var ms []struct {
			Name, URL, Kind, Error string
			Up                     bool
			Models                 []struct {
				ID, State, File string
				Ctx             int
			}
		}
		if err := call(findHost(a[1]), "GET", "/api/models", nil, &ms); err != nil {
			die("%v", err)
		}
		for _, m := range ms {
			st := "up"
			if !m.Up {
				st = "DOWN " + m.Error
			}
			fmt.Printf("%s\t%s\t%s\t%s\n", m.Name, m.URL, m.Kind, st)
			for _, x := range m.Models {
				fmt.Printf("  %s\t%s\tctx=%d\t%s\n", x.ID, x.State, x.Ctx, x.File)
			}
		}
	case "launchers":
		need(2)
		var ls []core.Launcher
		if err := call(findHost(a[1]), "GET", "/api/launchers", nil, &ls); err != nil {
			die("%v", err)
		}
		for _, l := range ls {
			fmt.Printf("%s\t%s\t%s\n", l.Kind, l.Label, l.Command)
		}
	case "speeds":
		speedsCmd(force)
	case "get":
		need(4)
		fetchFile(findHost(a[1]), a[2], a[3])
	case "new":
		need(3)
		if !keep && isOverlord() && noJob() {
			die(`no job is open, so this helper would never be closed. First: goblin-agent plan "<goal>" -- "<step>" ... (a chat your user asked for, to use themselves: add --keep)`)
		}
		anywhere := strings.EqualFold(a[1], "any")
		unlock, cwd, back := func() {}, "", ""
		var ns []nodeInfo
		if anywhere { // new any NAME: Goblin picks the computer and the program
			unlock = lock("place", 90*time.Second) // until this agent is there and counted
			defer unlock()
			ns = gather(network())
			ps, k := allPlaces(ns), knowledgeFor(level)
			if level == "" && isOverlord() && k.elo.ok && len(modelOrder()) == 0 {
				unlock()
				fmt.Fprintln(os.Stderr, "Not started: say how hard this task is, so that Goblin can choose the right model. The same command again with\n"+levelHelp)
				quit(8)
			}
			next := nextPlaces(ps, k, modelOrder(), 1)
			if len(next) == 0 {
				unlock()
				fmt.Fprintln(os.Stderr, "goblin-agent: every place on the network is taken: wait for a helper to finish, then start this one")
				quit(7)
			}
			if len(a) > 3 && !strings.Contains(a[2], " ") { // new any KIND NAME: the kind depends on the computer
				a = a[1:]
			}
			a = []string{"new", next[0].Host, next[0].Kind, a[2]}
			if k.elo.ok && len(modelOrder()) == 0 {
				fmt.Fprintf(os.Stderr, "%s task -> %s, %s: %s\n", k.elo.level, next[0].Host, next[0].Model, k.elo.explain(next[0], ps, k.Speeds[next[0].key()].each(next[0].Used)))
			}
		}
		h := findHost(a[1])
		var ls []core.Launcher
		if err := call(h, "GET", "/api/launchers", nil, &ls); err != nil {
			die("%v", err)
		}
		cloudStop(h, ls, a[2]) // first: before a file is sent or another computer is suggested
		cloud := false         // allowed by the user: the place is part of what was allowed
		for _, l := range ls {
			cloud = cloud || l.Kind == a[2] && isCloud(l)
		}
		if !anywhere && !keep && !cloud && strings.TrimSpace(why) == "" && isOverlord() {
			if msg := byName(h.Name, gather(network())); msg != "" {
				fmt.Fprintln(os.Stderr, msg)
				quit(8)
			}
		}
		if why != "" && !anywhere && !keep && !cloud && len(a) > 4 && isOverlord() {
			if msg := canTravel(h.Name, a[3], a[4], gather(network())); msg != "" {
				fmt.Fprintln(os.Stderr, msg)
				quit(8)
			}
		}
		if len(sendFiles) > 0 || sendRepoDir != "" || anywhere {
			var info struct{ Roots []string }
			call(h, "GET", "/api/info", nil, &info)
			folder := ""
			cwd, folder = workFolder(info.Roots)
			if sendRepoDir != "" {
				var t string
				t, back = sendRepo(h, sendRepoDir, a[len(a)-1], folder)
				prompt += t
			}
			if len(sendFiles) > 0 || sendRepoDir == "" {
				prompt += sendAll(h, sendFiles, folder)
			}
		}
		for _, l := range ls {
			// 0.5.0: a Claude account that can't work right now (limit, login, payment): pick another, exit 5
			if l.Kind == a[2] && !force && !l.Health.OK(time.Now()) {
				fmt.Fprintf(os.Stderr, "goblin-agent: %s on %s is unavailable: Claude %s (%s). Use another Claude account, else a local model (--force starts it anyway)\n",
					a[2], h.Name, l.Health.Summary(time.Local), l.Health.Detail)
				quit(5)
			}
		}
		if !force { // 0.7.0: its model must be there, with a free place
			if why, code := blocked(h, ls, a[2]); why != "" {
				fmt.Fprintf(os.Stderr, "goblin-agent: %s on %s: %s. See `goblin-agent nodes` (--force starts it anyway)\n", a[2], h.Name, why)
				quit(code)
			}
		}
		// an agent started it, also when it is kept (`by` stays empty then): no paid agents in it
		body := map[string]any{"kind": a[2], "prompt": prompt, "helper": me() != "" || gated()}
		if !keep {
			body["by"] = me()
		}
		if len(a) > 3 {
			body["name"] = a[3]
		}
		if anywhere && cwd != "" {
			body["cwd"] = cwd
		}
		if len(a) > 4 {
			body["cwd"] = a[4]
		}
		var made struct{ ID string }
		if err := call(h, "POST", "/api/sessions", body, &made); err != nil {
			if strings.Contains(err.Error(), "outside the allowed folders") {
				die("%s does not allow a chat in %q, or that folder does not exist there. Make a folder inside its user's home folder first and use that", h.Name, body["cwd"])
			}
			die("%v", err)
		}
		if anywhere {
			fmt.Printf("%s %s\n", h.Name, made.ID)
		} else {
			fmt.Println(made.ID)
		}
		name := a[2]
		if len(a) > 3 {
			name = a[3]
		}
		if !keep {
			reportHelper(h, made.ID, name, "working")
		}
		unlock()
		if back != "" {
			fmt.Println(back)
		}
	case "type":
		need(4)
		// text first, Enter a moment later: TUIs (Claude Code) take long text as a paste and swallow an Enter sent with it
		h, p := findHost(a[1]), "/api/sessions/"+url.PathEscape(a[2])+"/keys"
		cloudStopChat(h, a[2], strings.Join(a[3:], " "))
		if err := call(h, "POST", p, map[string]any{"text": strings.Join(a[3:], " ")}, nil); err != nil {
			die("%v", err)
		}
		time.Sleep(700 * time.Millisecond)
		if err := call(h, "POST", p, map[string]any{"keys": []string{"Enter"}}, nil); err != nil {
			die("%v", err)
		}
		reportHelper(h, a[2], "", "working")
	case "keys":
		need(4)
		cloudStopChat(findHost(a[1]), a[2], strings.Join(a[3:], ""))
		if err := call(findHost(a[1]), "POST", "/api/sessions/"+url.PathEscape(a[2])+"/keys", map[string]any{"keys": a[3:]}, nil); err != nil {
			die("%v", err)
		}
	case "screen":
		need(3)
		p := "/api/sessions/" + url.PathEscape(a[2]) + "/screen"
		if len(a) > 3 {
			p += "?lines=" + a[3]
		}
		var sc struct{ Text string }
		if err := call(findHost(a[1]), "GET", p, nil, &sc); err != nil {
			die("%v", err)
		}
		fmt.Println(sc.Text)
	case "stop":
		need(3)
		h := findHost(a[1])
		if err := call(h, "DELETE", "/api/sessions/"+url.PathEscape(a[2]), nil, nil); err != nil {
			die("%v", err)
		}
		reportHelper(h, a[2], "", "stopped")
	default:
		die("unknown command %q", a[0])
	}
}

const usage = `usage: goblin-agent pair [NAME] | hosts | list HOST | launchers HOST | new HOST KIND [NAME] [CWD] | new any NAME [--level easy|medium|hard|very-hard] [--send F]... [--repo DIR] --prompt T | speeds [--level L] [--force] | get HOST PATH LOCALFILE | type HOST CHAT TEXT | keys HOST CHAT KEY... | screen HOST CHAT [LINES] | stop HOST CHAT | nodes [--json] | models HOST | ask [HOST/]MODEL TEXT | ask [HOST/]MODEL|auto TEXT [--image F] [--audio F] | route [HOST/]MODEL [--json] | pause HOST | resume HOST | gateway [PORT] | overlord DIR | plan GOAL -- STEP... | step N STATE|DONE/ALL [NOTE] | update TEXT | ask-tim QUESTION [--option A]... [--wait S] | ask-cloud HOST KIND WHY | question ID | board | finish --done T [--not-done T] [--needs T] | review --task T [--diff F|-] [--tests F] [--not MODEL] [--model M]

`

// me: the chat this agent runs in ("<host id>/<pane>"), recorded as `by` on the chats it starts.
func me() string {
	p := os.Getenv("GOBLIN_CHAT")
	if p == "" {
		p = os.Getenv("TMUX_PANE")
	}
	if p == "" || os.Getenv("GOBLIN_KIND") == "" {
		return ""
	}
	return st.Local.ID + "/" + p
}

type chat struct {
	ID, Pane, Name, Status, Last string
	Kind, By                     string
	Pending                      *struct{ Body string }
}

func chats(h *hostRef) ([]chat, error) {
	var cs []chat
	err := call(h, "GET", "/api/sessions", nil, &cs)
	return cs, err
}

func paneOf(h *hostRef, id string) string {
	cs, _ := chats(h)
	for _, c := range cs {
		if c.ID == id || c.Pane == id {
			return c.Pane
		}
	}
	return id
}

func lastMessage(h *hostRef, pane string) string {
	var al []struct {
		Pane, Type, Title, Body string
	}
	call(h, "GET", "/api/alerts", nil, &al)
	for _, x := range al { // newest first
		if x.Pane == pane {
			return strings.TrimSpace(x.Title + ": " + x.Body)
		}
	}
	return ""
}

// accountTrouble: if text is Claude's "usage limit / login / payment" error, print the state (limited | login |
// billing | error) and "until TIME · message" and report true (0.5.0).
func accountTrouble(text string) bool {
	x, ok := core.ClassifyClaudeText(text, time.Now())
	if !ok {
		return false
	}
	fmt.Println(x.State)
	until := ""
	if !x.Until.IsZero() {
		until = "until " + x.Until.Local().Format("Mon 15:04") + " · "
	}
	fmt.Println(until + x.Detail)
	return true
}

func screenText(h *hostRef, pane string, lines int) string {
	var sc struct{ Text string }
	call(h, "GET", "/api/sessions/"+url.PathEscape(pane)+"/screen?lines="+strconv.Itoa(lines), nil, &sc)
	return sc.Text
}

// waitChat polls until the chat is no longer working.
func waitChat(h *hostRef, id string, max time.Duration) {
	state := waitEnd(h, id, max)
	reportHelper(h, id, "", map[string]string{"trouble": "trouble", "ended": "stopped", "permission": "waiting", "question": "waiting", "done": "done",
		"idle": "done", "timeout": "working"}[state])
}

// stoppedByError: what the Pi extension reports when the model server broke off the reply (2026-12-13: a computer short
// of memory did that to two of three helpers, and both counted as done).
const stoppedByError = "STOPPED BY AN ERROR"

// waitEnd prints how the wait ended and returns it ("trouble" = its account or model can't work).
func waitEnd(h *hostRef, id string, max time.Duration) string {
	end, seenWork := time.Now().Add(max), false
	for {
		cs, err := chats(h)
		if err != nil {
			die("%v", err)
		}
		var c *chat
		for i := range cs {
			if cs[i].ID == id || cs[i].Pane == id {
				c = &cs[i]
			}
		}
		if c == nil {
			fmt.Println("ended")
			return "ended"
		}
		switch c.Status {
		case "working":
			seenWork = true
		case "permission", "question", "done":
			last := lastMessage(h, c.Pane)
			// only the host's own marker (a StopFailure finishes the chat as "Claude: <summary>: <error text>"), not a
			// reply that merely quotes such text
			if rest, ok := strings.CutPrefix(last, "Claude: "); c.Status == "done" && ok {
				summary, text, _ := strings.Cut(rest, ": ")
				if st := core.StateFromSummary(summary); st != "" {
					fmt.Println(st)
					fmt.Println(summary + " · " + text)
					return "trouble"
				}
			}
			if c.Status == "done" && strings.Contains(last, stoppedByError) {
				fmt.Println("failed")
				if !strings.Contains(last, "answer length used up") { // that says nothing about the computer
					brokeDown(h.Name, id)
				}
				fmt.Println(last + "\nIts work is not finished, but it still knows what it did. Once: goblin-agent type " + h.Name + " " + id + " \"go on where you stopped\", then wait again. Fails again: stop it and give the same task to goblin-agent new any, or split it into smaller parts.")
				return "trouble"
			}
			fmt.Println(c.Status)
			fmt.Println(last)
			return c.Status
		case "idle":
			if seenWork {
				last := lastMessage(h, c.Pane)
				if accountTrouble(last) || accountTrouble(screenText(h, c.Pane, 8)) {
					return "trouble"
				}
				fmt.Println("idle")
				fmt.Println(last)
				return "idle"
			}
		}
		if time.Now().After(end) {
			if accountTrouble(screenText(h, c.Pane, 8)) { // a chat without hooks shows the error on screen only
				return "trouble"
			}
			fmt.Println("timeout (" + c.Status + ")")
			return "timeout"
		}
		time.Sleep(5 * time.Second)
	}
}

type nodeInfo struct {
	Name, ID string
	Online   bool
	Hub      bool // the network's meeting point; it moves when computers come and go
	Home     bool // the computer this runs on: the Overlord's own, the primary one
	Via      string
	Power    struct {
		AC      bool `json:"ac"`
		Battery int  `json:"battery"`
	} `json:"power"`
	Launchers []core.Launcher `json:"launchers"`
	Models    []modelServer   `json:"models"`
	Room      []room          `json:"room,omitempty"` // agent places per model (0.7.0)
	Busy      int             `json:"busy"`
	Chats     int             `json:"chats"`
	Load      *nodeLoad       `json:"load,omitempty"` // model servers' load, GPUs, routed work on/off (nodes 0.3+)
}

// nodes: what every computer can do right now (the Overlord's planning input).
func nodes(asJSON bool) {
	out := gather(network())
	if asJSON {
		b, _ := json.MarshalIndent(out, "", "  ")
		fmt.Println(string(b))
		return
	}
	printNodes(out)
}

func gather(nv netView) []nodeInfo {
	var out []nodeInfo
	for _, h := range nv.Hosts {
		n := nodeInfo{Name: h.Name, ID: h.ID, Online: h.Online, Hub: h.ID == nv.Hub, Home: h.ID == st.Local.ID, Via: h.Via}
		if h.Online {
			r := h.hostRef
			var info struct {
				Power     json.RawMessage `json:"power"`
				Launchers []core.Launcher `json:"launchers"`
				Features  []string        `json:"features"`
			}
			if call(&r, "GET", "/api/info", nil, &info) == nil {
				json.Unmarshal(info.Power, &n.Power)
				if len(info.Power) == 0 {
					n.Power.AC, n.Power.Battery = true, -1
				}
				for _, l := range info.Launchers {
					n.Launchers = append(n.Launchers, l)
				}
				for _, f := range info.Features {
					if f == "models" {
						call(&r, "GET", "/api/models", nil, &n.Models)
					}
					if f == "load" {
						var ld nodeLoad
						if call(&r, "GET", "/api/load", nil, &ld) == nil {
							n.Load = &ld
						}
					}
				}
			}
			if cs, err := chats(&r); err == nil {
				n.Chats = len(cs)
				if n.Models != nil {
					n.Room = rooms(n.Models, n.Load, info.Launchers, cs)
				}
				for _, c := range cs {
					if c.Status == "working" {
						n.Busy++
					}
				}
			}
		}
		out = append(out, n)
	}
	return out
}

func printNodes(out []nodeInfo) {
	for _, n := range out {
		state := "offline"
		if n.Online {
			state = "online"
			if n.Power.Battery >= 0 {
				if n.Power.AC {
					state += fmt.Sprintf(", on power (battery %d%%)", n.Power.Battery)
				} else {
					state += fmt.Sprintf(", ON BATTERY %d%%", n.Power.Battery)
				}
			}
			state += fmt.Sprintf(", %d chats (%d working)", n.Chats, n.Busy)
		}
		if n.Hub {
			state += ", hub"
		}
		if n.Load != nil && !n.Load.Accepting {
			state += ", ROUTED WORK PAUSED"
		}
		if n.inUse() {
			state += ", IN USE BY SOMEBODY (its GPU is busy, not with our models): leave it alone"
		}
		fmt.Printf("%s (%s): %s\n", n.Name, n.ID, state)
		if n.Load != nil {
			for _, g := range n.Load.GPUs {
				fmt.Printf("  gpu %s: %d%% busy, %.1f of %.1f GB used\n", g.Name, g.Util, float64(g.MemUsed)/1024, float64(g.MemTot)/1024)
			}
		}
		for _, l := range n.Launchers {
			loc := "cloud"
			if !isCloud(l) {
				loc = "local"
			} else if gated() {
				loc = "cloud, only after your user's yes: goblin-agent ask-cloud " + n.Name + " " + l.Kind + " \"<why>\""
			}
			state := ""
			if !l.Health.OK(time.Now()) {
				state = " UNAVAILABLE: Claude " + l.Health.Summary(time.Local)
			}
			if why := missing(l, n.Models); n.Models != nil && why != "" {
				state += " UNAVAILABLE: " + why
			}
			fmt.Printf("  launcher %s: %s [%s]%s%s\n", l.Kind, l.Label, loc, map[bool]string{true: " model " + l.ModelID()}[l.ModelID() != ""], state)
		}
		for _, r := range n.Room {
			fmt.Printf("  room for agents on %s: %s\n", r.Model, r)
		}
		for _, m := range n.Models {
			if m.AliasOf != "" {
				continue
			}
			if m.unseen() {
				fmt.Printf("  model server %s: asleep, starts when a launcher or request needs it\n", m.Name)
			}
			for _, x := range m.Models {
				busy := map[bool]string{true: ", MANUAL: only when your user asks for it by name"}[m.Manual]
				if n.Load != nil && m.Up {
					for _, s := range n.Load.Servers {
						if s.Name == m.Name {
							busy += fmt.Sprintf(", %d running", s.Busy)
							if s.Slots > 0 {
								busy += fmt.Sprintf(" of %d", s.Slots)
							}
						}
					}
				}
				fmt.Printf("  model %s on %s: %s%s%s\n", x.ID, m.Name, map[bool]string{true: "up", false: "down"}[m.Up], map[bool]string{true: ", " + x.State}[x.State != ""], busy)
			}
		}
	}
}

// ask sends one question to a model anywhere on the network, through that computer's Goblin (/api/llm): the best
// computer that has it (route.go), the next one if that fails. "HOST/model" asks that computer only.
func ask(model, question string) {
	pin := ""
	if i := strings.Index(model, "/"); i > 0 {
		pin, model = model[:i], model[i+1:]
	}
	parts := []map[string]any{{"type": "text", "text": question}}
	var needs []string
	for _, a := range attach {
		b, err := os.ReadFile(a[1])
		if err != nil {
			die("%v", err)
		}
		enc := base64.StdEncoding.EncodeToString(b)
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(a[1])), ".")
		if a[0] == "image" {
			mime := map[string]string{"jpg": "image/jpeg", "jpeg": "image/jpeg", "webp": "image/webp", "gif": "image/gif"}[ext]
			if mime == "" {
				mime = "image/png"
			}
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + mime + ";base64," + enc}})
		} else {
			if ext != "mp3" {
				ext = "wav"
			}
			parts = append(parts, map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": enc, "format": ext}})
		}
		needs = append(needs, a[0])
	}
	all := survey()
	cs, skipped, swapped := routeFor(all, model, pin, true, needs)
	if len(cs) == 0 {
		msg := noRoute(model, skipped, all...).Error()
		if len(needs) > 0 {
			msg += " that takes " + strings.Join(needs, " + ")
		}
		die("%s", msg)
	}
	if swapped {
		fmt.Fprintf(os.Stderr, "(%s takes no %s: using %s instead)\n", model, strings.Join(needs, "/"), cs[0].Model)
	}
	msgs := []map[string]any{}
	if system != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": system})
	}
	var content any = question
	if len(parts) > 1 {
		content = parts
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": content})
	resp, used, err := tryRoute(context.Background(), cs, "chat/completions", func(c candidate) []byte {
		b, _ := json.Marshal(map[string]any{"model": c.Model, "messages": msgs, "stream": false})
		return b
	}, func(c candidate) { fmt.Fprintf(os.Stderr, "(asking %s on %s, server %s)\n", c.Model, c.Host, c.Server) })
	if err != nil {
		die("%v", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		die("%s on %s: %d %s", used.Model, used.Host, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &out) != nil || len(out.Choices) == 0 {
		die("no answer")
	}
	c := out.Choices[0].Message
	if strings.TrimSpace(c.Content) == "" {
		c.Content = c.ReasoningContent
	}
	fmt.Println(strings.TrimSpace(c.Content))
}

// showRoute: `goblin-agent route MODEL` shows where a request would go, best first (no request is sent).
func showRoute(model string, asJSON bool) {
	pin := ""
	if i := strings.Index(model, "/"); i > 0 {
		pin, model = model[:i], model[i+1:]
	}
	all := survey()
	cs, skipped := route(all, model, pin, true)
	if asJSON {
		b, _ := json.MarshalIndent(map[string]any{"candidates": cs, "paused": skipped}, "", "  ")
		fmt.Println(string(b))
		return
	}
	if len(cs) == 0 {
		die("%v", noRoute(model, skipped, all...))
	}
	for i, c := range cs {
		fmt.Printf("%d. %s on %s (server %s): score %d, %s, %d running%s, GPU %d%%%s\n", i+1, c.Model, c.Host, c.Server, c.Score,
			map[bool]string{true: "up", false: "stopped"}[c.Up], c.Busy, map[bool]string{true: fmt.Sprintf(" of %d", c.Slots)}[c.Slots > 0],
			c.GPUUtil, map[bool]string{false: ", ON BATTERY"}[c.AC])
	}
	if len(skipped) > 0 {
		fmt.Printf("paused (skipped): %s\n", strings.Join(skipped, ", "))
	}
}
