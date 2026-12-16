// Package vnet is Goblin's private network: every host carries its own small Tailscale node (tsnet) and signs in to
// the owner's Headscale server, so hosts reach each other on any network without installing anything else. Only
// Goblin's own traffic uses it, and it runs beside a normal Tailscale on the same computer.
package vnet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// KeyFile holds the Headscale API key, on the home computer only (data folder, user-only).
const KeyFile = "headscale.key"

// Admin talks to Headscale's REST API (home computer only).
type Admin struct {
	URL string
	key string
}

// LoadAdmin returns the admin API when this computer holds the key, else nil.
func LoadAdmin(home, u string) *Admin {
	b, err := os.ReadFile(filepath.Join(home, KeyFile))
	k := strings.TrimSpace(string(b))
	if err != nil || k == "" || u == "" {
		return nil
	}
	return &Admin{URL: strings.TrimRight(u, "/"), key: k}
}

type User struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type Node struct {
	ID   string   `json:"id"`
	IPs  []string `json:"ipAddresses"`
	User User     `json:"user"`
}

func (a *Admin) do(ctx context.Context, method, path string, in, out any) error {
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, a.URL+path, rd)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+a.key)
	r.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	d, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("headscale %s: %d %s", method, res.StatusCode, bytes.TrimSpace(d[:min(len(d), 200)]))
	}
	if out != nil {
		return json.Unmarshal(d, out)
	}
	return nil
}

func (a *Admin) Users(ctx context.Context) ([]User, error) {
	var v struct{ Users []User }
	err := a.do(ctx, "GET", "/api/v1/user", nil, &v)
	return v.Users, err
}

func (a *Admin) Nodes(ctx context.Context) ([]Node, error) {
	var v struct{ Nodes []Node }
	err := a.do(ctx, "GET", "/api/v1/node", nil, &v)
	return v.Nodes, err
}

func (a *Admin) createUser(ctx context.Context, name, display string) (User, error) {
	var v struct{ User User }
	err := a.do(ctx, "POST", "/api/v1/user", map[string]string{"name": name, "displayName": display}, &v)
	return v.User, err
}

// Rename gives a user its final name (an invited computer that has been approved).
func (a *Admin) Rename(ctx context.Context, id, name string) error {
	return a.do(ctx, "POST", "/api/v1/user/"+url.PathEscape(id)+"/rename/"+url.PathEscape(name), nil, nil)
}

// DeleteUser removes a user and its computers: their access ends.
func (a *Admin) DeleteUser(ctx context.Context, u User, nodes []Node) error {
	for _, n := range nodes {
		if n.User.ID == u.ID {
			if err := a.do(ctx, "DELETE", "/api/v1/node/"+url.PathEscape(n.ID), nil, nil); err != nil {
				return err
			}
		}
	}
	return a.do(ctx, "DELETE", "/api/v1/user/"+url.PathEscape(u.ID), nil, nil)
}

func (a *Admin) oneUseKey(ctx context.Context, u User, life time.Duration) (string, error) {
	var v struct{ PreAuthKey struct{ Key string } }
	err := a.do(ctx, "POST", "/api/v1/preauthkey", map[string]any{"user": u.ID, "reusable": false, "ephemeral": false,
		"expiration": time.Now().Add(life).UTC().Format(time.RFC3339)}, &v)
	if err == nil && v.PreAuthKey.Key == "" {
		err = fmt.Errorf("headscale gave no key")
	}
	return v.PreAuthKey.Key, err
}

// UserName is a host's Headscale user: its name plus the start of its Goblin id, e.g. "surface-33b490e3".
func UserName(name, id string) string { return Slug(name) + "-" + id[:min(8, len(id))] }

// Slug keeps letters, digits and dashes, starting with a letter.
func Slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
	}
	o := strings.Trim(b.String(), "-")
	if o == "" || o[0] < 'a' {
		o = strings.Trim("pc-"+o, "-")
	}
	return o
}

// HostKey makes a one-use key (10 minutes) for a member host under its own user, creating the user the first time.
// Older nodes of that user are dropped: a host only asks when it has no working sign-in.
func (a *Admin) HostKey(ctx context.Context, name, id string) (string, error) {
	users, err := a.Users(ctx)
	if err != nil {
		return "", err
	}
	suffix := "-" + id[:min(8, len(id))]
	var u User
	for _, x := range users {
		if strings.HasSuffix(x.Name, suffix) {
			u = x
		}
	}
	if u.ID == "" {
		if u, err = a.createUser(ctx, UserName(name, id), name); err != nil {
			return "", err
		}
	} else if nodes, err := a.Nodes(ctx); err == nil {
		for _, n := range nodes {
			if n.User.ID == u.ID {
				a.do(ctx, "DELETE", "/api/v1/node/"+url.PathEscape(n.ID), nil, nil)
			}
		}
	}
	return a.oneUseKey(ctx, u, 10*time.Minute)
}

const invitePrefix = "invite-"

// InviteKey makes a one-use key for a computer Goblin does not know yet.
func (a *Admin) InviteKey(ctx context.Context, life time.Duration) (string, error) {
	u, err := a.createUser(ctx, fmt.Sprintf("%s%x", invitePrefix, time.Now().UnixNano()), "invited computer")
	if err != nil {
		return "", err
	}
	return a.oneUseKey(ctx, u, life)
}

// Sweep keeps Headscale in step with Goblin's member list: removed hosts lose their user and node, an invited
// computer that was approved gets its own name, and invites nobody used go after two days. Users Goblin did not
// make are never touched. hostAt names the member host at a private address; removed reports removed ids (prefix).
func (a *Admin) Sweep(ctx context.Context, hostAt func(ip string) (name, id string), removed func(prefix string) bool) ([]string, error) {
	users, err := a.Users(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := a.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	var did []string
	taken := map[string]bool{}
	for _, u := range users {
		taken[u.Name] = true
	}
	for _, u := range users {
		if strings.HasPrefix(u.Name, invitePrefix) {
			name, id := "", ""
			for _, n := range nodes {
				if n.User.ID == u.ID {
					for _, ip := range n.IPs {
						if nm, i := hostAt(ip); i != "" {
							name, id = nm, i
						}
					}
				}
			}
			switch {
			case id != "" && name == "": // approved and removed again before it got its own name
				if err := a.DeleteUser(ctx, u, nodes); err != nil {
					return did, err
				}
				did = append(did, "removed "+id)
			case id != "" && !taken[UserName(name, id)]:
				if err := a.Rename(ctx, u.ID, UserName(name, id)); err != nil {
					return did, err
				}
				did = append(did, "named "+UserName(name, id))
			case id == "" && time.Since(u.CreatedAt) > 48*time.Hour:
				if err := a.DeleteUser(ctx, u, nodes); err != nil {
					return did, err
				}
				did = append(did, "dropped unused "+u.Name)
			}
			continue
		}
		i := strings.LastIndex(u.Name, "-")
		if i < 0 || len(u.Name)-i-1 != 8 || !removed(u.Name[i+1:]) {
			continue
		}
		if err := a.DeleteUser(ctx, u, nodes); err != nil {
			return did, err
		}
		did = append(did, "removed "+u.Name)
	}
	return did, nil
}
