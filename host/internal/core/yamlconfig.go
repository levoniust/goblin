package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"
)

// ConfigFile is the node's settings file in the data dir. People and AIs edit it; `goblin config check` and the local
// page check it. It replaced config.json in 0.2.0 (migrated once, the old file is kept as config.json.bak).
const ConfigFile = "goblin.yaml"

func ConfigPath(home string) string { return filepath.Join(home, ConfigFile) }

// LoadConfig reads goblin.yaml (or migrates config.json), then fills defaults. A missing file means all defaults.
func LoadConfig(home string) (*Config, error) {
	c := &Config{}
	yp := ConfigPath(home)
	b, err := os.ReadFile(yp)
	if err == nil {
		if err := decodeConfig(b, c); err != nil {
			return nil, fmt.Errorf("%s: %w", yp, err)
		}
		c.fill()
		return c, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	jp := filepath.Join(home, "config.json")
	jb, jerr := os.ReadFile(jp)
	if jerr != nil && !errors.Is(jerr, os.ErrNotExist) {
		return nil, jerr
	}
	if len(jb) > 0 {
		if err := json.Unmarshal(jb, c); err != nil {
			return nil, fmt.Errorf("%s: %w", jp, err)
		}
	}
	c.fill()
	if jerr == nil {
		// migrate: write goblin.yaml with the same settings, keep the old file as a backup
		if err := c.Save(home); err == nil {
			os.Rename(jp, jp+".bak")
		}
	}
	return c, nil
}

func decodeConfig(b []byte, c *Config) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true) // a misspelt setting is an error, not silently ignored
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return errors.New(strings.ReplaceAll(err.Error(), " not found in type core.Config", " is not a Goblin setting (misspelt?)"))
	}
	return nil
}

// Save writes goblin.yaml (user-only) with a comment on every setting.
func (c *Config) Save(home string) error {
	b, err := RenderConfig(c)
	if err != nil {
		return err
	}
	return WritePrivate(ConfigPath(home), b)
}

// CheckConfig reports every problem in a goblin.yaml text, each starting with "line N:" when the line is known.
// No problems = nil.
func CheckConfig(b []byte) []string {
	var c Config
	if err := decodeConfig(b, &c); err != nil {
		msg := strings.TrimPrefix(err.Error(), "yaml: ")
		msg = strings.ReplaceAll(msg, "unmarshal errors:\n  ", "")
		var out []string
		for _, l := range strings.Split(msg, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				out = append(out, l)
			}
		}
		return out
	}
	var root yaml.Node
	yaml.Unmarshal(b, &root)
	lineOf := func(key string, idx int) int { return nodeLine(&root, key, idx) }
	var out []string
	add := func(line int, f string, a ...any) {
		m := fmt.Sprintf(f, a...)
		if line > 0 {
			m = fmt.Sprintf("line %d: %s", line, m)
		}
		out = append(out, m)
	}
	if len(c.Name) > 40 || strings.ContainsAny(c.Name, "|\n") {
		add(lineOf("name", -1), "name: at most 40 characters, no | or line breaks")
	}
	for _, p := range []struct {
		key string
		v   int
	}{{"port", c.Port}, {"beacon_port", c.BeaconPort}, {"keeper_port", c.KeeperPort}, {"ui_port", c.UIPort}, {"add_port", c.AddPort}} {
		if p.v < 0 || p.v > 65535 {
			add(lineOf(p.key, -1), "%s: must be a port number (1-65535)", p.key)
		}
	}
	hb := c.HeartbeatSecs
	if hb == 0 {
		hb = 15
	}
	if c.FailoverSeconds != 0 && c.FailoverSeconds < 2*hb {
		add(lineOf("failover_seconds", -1), "failover_seconds: must be at least two heartbeats (%d)", 2*hb)
	}
	if c.HeartbeatSecs < 0 || c.HeartbeatSecs > 300 {
		add(lineOf("heartbeat_seconds", -1), "heartbeat_seconds: 1-300")
	}
	switch c.ChatPriority {
	case "", "normal", "below_normal", "idle":
	default:
		add(lineOf("chat_priority", -1), "chat_priority: normal, below_normal or idle")
	}
	if c.NeverHub && c.PreferHub {
		add(lineOf("never_hub", -1), "never_hub and prefer_hub are both true: pick one")
	}
	if c.NetTestURL != "" && !isWebURL(c.NetTestURL) {
		add(lineOf("net_test_url", -1), "net_test_url: must start with http:// or https://")
	}
	if c.PrivateNetwork != "" && c.PrivateNetwork != "off" && !strings.HasPrefix(c.PrivateNetwork, "https://") {
		add(lineOf("private_network", -1), "private_network: an https:// address, off, or empty")
	}
	if c.AddComputer != "" && !strings.HasPrefix(c.AddComputer, "https://") {
		add(lineOf("add_computer", -1), "add_computer: an https:// address, or empty")
	}
	switch c.SSH {
	case "", "on", "off":
	default:
		add(lineOf("ssh", -1), "ssh: on or off")
	}
	if c.SharedNote != "" && !isWebURL(c.SharedNote) {
		add(lineOf("shared_note", -1), "shared_note: an http:// or https:// address, or empty")
	}
	switch c.SharedNoteLevel {
	case "", "full", "limited":
	default:
		add(lineOf("shared_note_level", -1), "shared_note_level: full or limited")
	}
	for i, m := range c.Models {
		if m.Name == "" || !isWebURL(m.URL) {
			add(lineOf("models", -1), "models[%d]: needs a name and an http(s) url", i+1)
		}
		if !cmdRE.MatchString(m.Start) {
			add(lineOf("models", -1), "models[%d] (%s): start may only use letters, digits, spaces and . _ / = : \\ -", i+1, m.Name)
		}
	}
	for k, v := range c.Links {
		if !kindRE.MatchString(k) {
			add(lineOf("links", -1), "links: name %q must be lowercase letters, digits, - or _", k)
		}
		if !isWebURL(v) {
			add(lineOf("links", -1), "links.%s: must be an http:// or https:// address", k)
		}
	}
	seen := map[string]bool{}
	for i, l := range c.Launchers {
		ln := lineOf("launchers", i)
		switch {
		case !kindRE.MatchString(l.Kind):
			add(ln, "launchers[%d]: kind %q must be lowercase letters, digits, - or _ (max 32)", i+1, l.Kind)
		case seen[l.Kind]:
			add(ln, "launchers[%d]: kind %q is used twice", i+1, l.Kind)
		}
		seen[l.Kind] = true
		if !cmdRE.MatchString(l.Command) {
			add(ln, "launchers[%d] (%s): command may only use letters, digits, spaces and . _ / = : \\ -", i+1, l.Kind)
		}
		if !cmdRE.MatchString(l.Resume) {
			add(ln, "launchers[%d] (%s): resume may only use letters, digits, spaces and . _ / = : \\ -", i+1, l.Kind)
		}
		if l.Accent != 0 && l.Accent != 1 && l.Accent != 2 {
			add(ln, "launchers[%d] (%s): accent is 1 or 2", i+1, l.Kind)
		}
		switch l.Icon {
		case "", "cloud", "chip", "terminal", "spark":
		default:
			add(ln, "launchers[%d] (%s): icon is cloud, chip, terminal or spark", i+1, l.Kind)
		}
	}
	return out
}

func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// nodeLine finds the line of a top-level key (idx < 0) or of item idx in a top-level list.
func nodeLine(root *yaml.Node, key string, idx int) int {
	if root.Kind != yaml.DocumentNode || len(root.Content) == 0 {
		return 0
	}
	m := root.Content[0]
	if m.Kind != yaml.MappingNode {
		return 0
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != key {
			continue
		}
		v := m.Content[i+1]
		if idx >= 0 && v.Kind == yaml.SequenceNode && idx < len(v.Content) {
			return v.Content[idx].Line
		}
		return m.Content[i].Line
	}
	return 0
}

var configTmpl = template.Must(template.New("cfg").Funcs(template.FuncMap{"y": yamlValue, "list": yamlBlock}).Parse(
	`# Goblin node settings. A person or an AI may edit this file.
# Check it after editing: ` + "`goblin config check`" + ` (or the Settings page of ` + "`goblin ui`" + `).
# Saved changes to launchers, links, roots, auto_prefer, prefer_hub, never_hub, ssh and shared_note apply within a few seconds.
# Everything else (marked "restart" where it matters most) takes effect when Goblin restarts.
# Every setting has a default: delete a line to go back to it.

# Name shown in Switchboard and to the other computers (max 40 characters).
name: {{y .Name}}

# Hub choice. prefer_hub: this computer wins close results (within 20%). never_hub: never the hub.
prefer_hub: {{y .PreferHub}}
never_hub: {{y .NeverHub}}
# The hub counts as lost after this many silent seconds (default 90).
failover_seconds: {{y .FailoverSeconds}}
# Seconds between hellos to the other computers (default 15).
heartbeat_seconds: {{y .HeartbeatSecs}}
# Small download for the internet speed test, used when no client is around.
net_test_url: {{y .NetTestURL}}
# Learn the other computers' addresses from Tailscale (needs the tailscale command).
tailscale: {{y .Tailscale}}
# Private network: the computers reach each other on any network, through your own Headscale server (docs/PRIVATE-NETWORK.md).
# On the home computer: the server's address, e.g. https://headscale.example.com (its API key goes in headscale.key next
# to this file). On every other computer leave it empty: it joins by itself once approved. off = never join. (restart)
private_network: {{y .PrivateNetwork}}
# Home computer only: the public address of the setup page for new computers, e.g. https://goblin.example.com, and the port
# it listens on here (plain http: a reverse proxy in front does https). Empty = off. (restart)
add_computer: {{y .AddComputer}}
add_port: {{y .AddPort}}
# SSH between this network's computers, through the home computer (goblin ssh NAME). off = nobody can SSH in here.
ssh: {{if eq .SSH "off"}}"off"{{else}}"on"{{end}}
# How chats share the computer with you: below_normal (default: AI work gives way when you need the CPU or disk),
# idle (only runs on spare time), normal. New chats get it; running chats when Goblin restarts.
chat_priority: {{y .ChatPriority}}

# Model servers besides the ones Goblin finds on this computer's usual ports (8080-8088, 11434), e.g. a box on the
# home network. Example:
#   models:
#     - name: mirai
#       url: http://192.168.1.30:8083
#   start: a command that starts a server that is not running when a request comes (e.g. a laptop's router)
#   manual: true = never picked automatically, only when asked for as HOST/model (e.g. a server that unloads another)
{{if .Models}}models:
{{range .Models}}  - name: {{y .Name}}
    url: {{y .URL}}
{{if .Start}}    start: {{y .Start}}
{{end}}{{if .Manual}}    manual: true
{{end}}{{end}}{{end}}
# Models on this computer that "auto" routing picks first while they have a free slot (the house model); the others
# still answer when these are busy, stopped or can't take the request's pictures/sound. Example:  auto_prefer: [qwen]
# A server's name or port works too and survives a model change:  auto_prefer: ["8080"]
auto_prefer:{{list .AutoPrefer}}

# Web pages Switchboard can show; "vigil" is the Vigil tab. Example:  vigil: http://192.168.1.20:30300
links:{{list .Links}}

# Shared note: one text for the AI agents on every computer, e.g. http://192.168.1.10:30370/home-network.md
# Goblin fetches it at start and every 15 minutes and writes it into the global instructions of Pi, OpenCode, Claude
# Code and Codex here (between goblin:home-network markers; the rest of those files is left alone). {pc} becomes
# this computer's name, {goblin} the path of goblin. Empty = off.
shared_note: {{y .SharedNote}}
# full, or limited = leave out the parts between <!-- full --> and <!-- /full --> (e.g. a computer shared with others).
shared_note_level: {{y .SharedNoteLevel}}

# Folders chats may start in.
roots:{{list .Roots}}
# Extra addresses to tell the other computers about ("host" or "host:port"); most are found automatically.
addrs:{{list .Addrs}}
# Other computers to try at start ("host:port").
seeds:{{list .Seeds}}

# Ports (restart). port: Switchboard and the other computers (HTTPS). beacon_port: LAN discovery (UDP).
port: {{y .Port}}
beacon_port: {{y .BeaconPort}}
# Windows: the local keeper that holds the chats (restart). Linux: the tmux session that holds them (restart).
keeper_port: {{y .KeeperPort}}
tmux_session: {{y .TmuxSession}}
# The local page for whoever is logged in to this computer (` + "`goblin ui`" + `), on 127.0.0.1 only (restart).
ui_port: {{y .UIPort}}

# The "new chat" menu of this computer.
#   kind:    id, lowercase letters, digits, - or _ (each kind once)
#   label:   badge text                        name:    default chat name
#   command: program to run ("" = plain shell) resume:  command that continues the last chat after a reboot
#   claude:  true for Claude Code              accent:  skin colour, 1 or 2
#   icon:    cloud, chip, terminal or spark    process: text in the program's command line that identifies it
#   model:   the model it uses (see Models)    local:   true when that model runs at home (the orchestrator only
#            uses local launchers; unset = cloud Claude is not local, everything else is)
#   orchestrator: true for the one launcher that runs the orchestrator (Switchboard's pinned "Goblin" chat)
# Commands may only use letters, digits, spaces and . _ / = : \ - (no quotes, pipes or ;).
# A plain "shell" launcher is always added.
launchers:{{list .Launchers}}
`))

// RenderConfig writes the settings as commented YAML.
func RenderConfig(c *Config) ([]byte, error) {
	var buf bytes.Buffer
	if err := configTmpl.Execute(&buf, c); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func yamlValue(v any) string {
	b, _ := yaml.Marshal(v)
	return strings.TrimSpace(string(b))
}

// yamlBlock renders a list or map indented under its key, or " []" / " {}" when empty.
func yamlBlock(v any) string {
	b, _ := yaml.Marshal(v)
	s := strings.TrimRight(string(b), "\n")
	if s == "[]" || s == "{}" || s == "null" {
		switch v.(type) {
		case map[string]string:
			return " {}"
		}
		return " []"
	}
	var out strings.Builder
	for _, l := range strings.Split(s, "\n") {
		out.WriteString("\n  " + l)
	}
	return out.String()
}
