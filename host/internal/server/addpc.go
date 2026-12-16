package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
	"github.com/levoniust/goblin/host/internal/vnet"
)

// Adding a computer with one typed line (docs/PRIVATE-NETWORK.md). The home computer has a small public web page
// (through a reverse proxy that does https) that answers only to a valid one-time code:
//
//	GET  /CODE        the setup script (PowerShell or sh, by the program that asks), or a page with the lines for a browser
//	GET  /CODE/FILE   the program for that kind of computer
//	POST /CODE/join   the invite; this uses the code up
//
// The new computer still has to be approved, like every other one.

const addLife = time.Hour

// no 0/O, 1/I/L: people type these
const codeLetters = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

var (
	codeRE     = regexp.MustCompile(`^[A-Z2-9]{8}$`)
	addPackage = map[string]bool{"windows-amd64.zip": true, "windows-arm64.zip": true, "linux-amd64.tar.gz": true, "linux-arm64.tar.gz": true}

	//go:embed setup/setup.ps1
	setupPS string
	//go:embed setup/setup.sh
	setupSH string
)

var errWrongCode = errors.New("this code is wrong, used or expired")

// InstallersDir holds the packages (deploy/packages.sh) on the home computer.
func InstallersDir(home string) string { return filepath.Join(home, "installers") }

func addCodesPath(home string) string { return filepath.Join(home, "add-codes.json") }

func cleanCode(s string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
}

// AddLines: what to type on the new computer.
type AddLines struct {
	Code    string `json:"code"`
	URL     string `json:"url"`
	Windows string `json:"windows"`
	Linux   string `json:"linux"`
	Expires int64  `json:"expires"` // ms
}

// NewAddCode makes a one-time code (the app, or `goblin invite`).
func NewAddCode(home, public string) (AddLines, error) {
	b := make([]byte, 0, 8)
	for one := make([]byte, 1); len(b) < 8; {
		if _, err := rand.Read(one); err != nil {
			return AddLines{}, err
		}
		if int(one[0]) < 256/len(codeLetters)*len(codeLetters) {
			b = append(b, codeLetters[int(one[0])%len(codeLetters)])
		}
	}
	addMu.Lock()
	defer addMu.Unlock()
	codes := pairCodes{}
	core.ReadJSON(addCodesPath(home), &codes)
	now := time.Now()
	for k, exp := range codes {
		if exp < now.Unix() {
			delete(codes, k)
		}
	}
	end := now.Add(addLife)
	codes[hashCode(string(b))] = end.Unix()
	if err := core.WriteJSON(addCodesPath(home), codes); err != nil {
		return AddLines{}, err
	}
	l := addLines(public, string(b))
	l.Expires = end.UnixMilli()
	return l, nil
}

func addLines(public, code string) AddLines {
	show := strings.ToLower(code[:4] + "-" + code[4:])
	u := strings.TrimRight(public, "/") + "/" + show
	return AddLines{Code: show, URL: u, Windows: "irm " + u + " | iex", Linux: "curl -fsSL " + u + " | sh"}
}

var addMu sync.Mutex

// addCode: is this code valid now?
func addCodeOK(home, code string) bool {
	codes := pairCodes{}
	core.ReadJSON(addCodesPath(home), &codes)
	exp, ok := codes[hashCode(code)]
	return ok && exp >= time.Now().Unix()
}

func dropAddCode(home, code string) error {
	codes := pairCodes{}
	core.ReadJSON(addCodesPath(home), &codes)
	delete(codes, hashCode(code))
	return core.WriteJSON(addCodesPath(home), codes)
}

// CanAdd: this computer hands out setup lines.
func (s *Server) CanAdd() bool { return s.admin != nil && s.cfg.AddComputer != "" }

// postAdd: the app's "Add a computer". A paired device may approve computers, so it may invite one too.
func (s *Server) postAdd(w http.ResponseWriter, r *http.Request) {
	if !s.CanAdd() {
		http.Error(w, "only the home computer can do this, with add_computer in its goblin.yaml", http.StatusNotFound)
		return
	}
	if s.net.Addr() == "" {
		http.Error(w, "the private network is not connected right now ("+s.net.Phase()+")", http.StatusServiceUnavailable)
		return
	}
	l, err := NewAddCode(s.home, s.cfg.AddComputer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("add a computer: %s made a code", caller(r).Name)
	writeJSON(w, l)
}

// ---- the public page

type addPage struct {
	home, public string
	invite       func(ctx context.Context) (*Invite, error)

	mu    sync.Mutex
	wrong []time.Time
	sums  map[string]fileSum
}

type fileSum struct {
	size int64
	mod  time.Time
	sum  string
}

// StartAddPage serves the page (plain http: the reverse proxy in front does https).
func (s *Server) StartAddPage(ctx context.Context) {
	if !s.CanAdd() {
		return
	}
	p := &addPage{home: s.home, public: s.cfg.AddComputer, invite: s.newInvite}
	srv := &http.Server{Addr: ":" + strconv.Itoa(s.cfg.AddPort), Handler: p.handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: time.Hour, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		log.Printf("add a computer: the page is off: %v", err)
		return
	}
	log.Printf("add a computer: page on port %d for %s", s.cfg.AddPort, s.cfg.AddComputer)
	srv.Serve(ln)
}

func (s *Server) newInvite(ctx context.Context) (*Invite, error) {
	a := s.net.Addr()
	if a == "" {
		return nil, errors.New("the private network is not connected")
	}
	k, err := s.admin.InviteKey(ctx, 15*time.Minute)
	if err != nil {
		return nil, err
	}
	return &Invite{URL: s.admin.URL, Key: k, Addr: a, Home: s.id.ID, Pin: s.id.Pin, Net: s.log.NetID()}, nil
}

func (p *addPage) handler() http.Handler {
	mx := http.NewServeMux()
	mx.HandleFunc("GET /{code}", p.script)
	mx.HandleFunc("GET /{code}/{file}", p.file)
	mx.HandleFunc("POST /{code}/join", p.join)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Robots-Tag", "noindex")
		r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
		mx.ServeHTTP(w, r)
	})
}

// code checks the code in the address. Guessing: 8 letters out of 31 and at most 30 wrong ones a minute, in all.
func (p *addPage) code(w http.ResponseWriter, r *http.Request) (string, bool) {
	c := cleanCode(r.PathValue("code"))
	if !codeRE.MatchString(c) { // scanners asking for /robots.txt and the like
		http.NotFound(w, r)
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	keep := p.wrong[:0]
	for _, t := range p.wrong {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	p.wrong = keep
	if len(p.wrong) >= 30 {
		http.Error(w, "too many wrong codes, try again in a minute", http.StatusTooManyRequests)
		return "", false
	}
	if !addCodeOK(p.home, c) {
		p.wrong = append(p.wrong, now)
		msg := errWrongCode.Error() + ": make a new one in Switchboard"
		if r.Method == "GET" && r.PathValue("file") == "" && isShell(strings.ToLower(r.UserAgent())) {
			fmt.Fprintf(w, "echo '%s' >&2; exit 1\n", msg) // curl -f would hide the reason
			return "", false
		}
		http.Error(w, msg, http.StatusForbidden)
		return "", false
	}
	return c, true
}

func (p *addPage) script(w http.ResponseWriter, r *http.Request) {
	c, ok := p.code(w, r)
	if !ok {
		return
	}
	l := addLines(p.public, c)
	ua := strings.ToLower(r.UserAgent())
	var t string
	switch {
	case strings.Contains(ua, "powershell"):
		t = setupPS
	case isShell(ua):
		t = setupSH
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, addHTML, html.EscapeString(l.Windows), html.EscapeString(l.Linux))
		return
	}
	for f := range addPackage {
		t = strings.ReplaceAll(t, "@SUM "+f+"@", p.sum(f))
	}
	t = strings.ReplaceAll(t, "@URL@", l.URL)
	w.Header().Set("Content-Type", "text/plain; charset=us-ascii")
	io.WriteString(w, t)
}

func isShell(ua string) bool { return strings.HasPrefix(ua, "curl") || strings.HasPrefix(ua, "wget") }

const addHTML = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Add this computer to Goblin</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:42rem;margin:3rem auto;padding:0 1rem;background:#14171c;color:#e8e8e8}
pre{background:#0b0d10;padding:1rem;border-radius:8px;white-space:pre-wrap;word-break:break-all}</style>
<h1>Add this computer to Goblin</h1>
<h2>Windows</h2><p>Open PowerShell (right-click Start, then Terminal) and paste:</p><pre>%s</pre>
<h2>Linux</h2><p>In a terminal, as your normal user:</p><pre>%s</pre>
<p>Then approve the computer in Switchboard.</p>`

// sum is a package's SHA-256, or "" when that package is not there.
func (p *addPage) sum(name string) string {
	path := filepath.Join(InstallersDir(p.home), name)
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if x, ok := p.sums[name]; ok && x.size == st.Size() && x.mod.Equal(st.ModTime()) {
		return x.sum
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	if p.sums == nil {
		p.sums = map[string]fileSum{}
	}
	p.sums[name] = fileSum{st.Size(), st.ModTime(), hex.EncodeToString(h.Sum(nil))}
	return p.sums[name].sum
}

func (p *addPage) file(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.code(w, r); !ok {
		return
	}
	name := r.PathValue("file")
	if !addPackage[name] {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, filepath.Join(InstallersDir(p.home), name))
}

func (p *addPage) join(w http.ResponseWriter, r *http.Request) {
	c, ok := p.code(w, r)
	if !ok {
		return
	}
	addMu.Lock() // one at a time: a code gives one invite
	defer addMu.Unlock()
	if !addCodeOK(p.home, c) {
		http.Error(w, errWrongCode.Error(), http.StatusForbidden)
		return
	}
	in, err := p.invite(r.Context())
	if err != nil { // the code stays good for another try
		log.Printf("add a computer: %v", err)
		http.Error(w, "the home computer could not make an invite right now, try again in a minute", http.StatusServiceUnavailable)
		return
	}
	if err := dropAddCode(p.home, c); err != nil {
		log.Printf("add a computer: %v", err)
		http.Error(w, "could not use up the code", http.StatusInternalServerError)
		return
	}
	log.Printf("add a computer: a code was used; the computer asks to join next")
	writeJSON(w, in)
}

// FetchInvite (new computer) trades a setup address for the invite.
func FetchInvite(ctx context.Context, u string) (*Invite, error) {
	r, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(u, "/")+"/join", nil)
	if err != nil {
		return nil, err
	}
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	return ParseInvite(b)
}

// ParseInvite checks an invite that came as JSON.
func ParseInvite(b []byte) (*Invite, error) {
	var in Invite
	if json.Unmarshal(b, &in) != nil || !strings.HasPrefix(in.URL, "https://") || in.Key == "" || in.Net == "" || vnet.IPOf(in.Addr) == "" {
		return nil, errors.New("that invite is damaged")
	}
	return &in, nil
}
