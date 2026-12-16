package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestAddPage(t *testing.T) {
	home := t.TempDir()
	os.MkdirAll(InstallersDir(home), 0o700)
	os.WriteFile(filepath.Join(InstallersDir(home), "linux-amd64.tar.gz"), []byte("program"), 0o600)
	os.WriteFile(filepath.Join(home, "headscale.key"), []byte("secret"), 0o600)
	var fail error
	given := 0
	p := &addPage{home: home, public: "https://goblin.example.com/", invite: func(context.Context) (*Invite, error) {
		if fail != nil {
			return nil, fail
		}
		given++
		return &Invite{URL: "https://hs.example.com", Key: "k", Addr: "100-64-0-1.goblin-net:8200", Home: "h", Pin: "p", Net: "n"}, nil
	}}
	srv := httptest.NewServer(p.handler())
	defer srv.Close()
	get := func(method, path, ua string) (int, string) {
		r, _ := http.NewRequest(method, srv.URL+path, nil)
		r.Header.Set("User-Agent", ua)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	const ps, browser = "Mozilla/5.0 (Windows NT; Windows NT 10.0; en-US) WindowsPowerShell/5.1.26100.1", "Mozilla/5.0 Firefox/150"

	l, err := NewAddCode(home, p.public)
	if err != nil || l.Windows != "irm https://goblin.example.com/"+l.Code+" | iex" || len(l.Code) != 9 {
		t.Fatalf("%+v %v", l, err)
	}
	if b, _ := os.ReadFile(addCodesPath(home)); strings.Contains(strings.ToLower(string(b)), strings.ReplaceAll(l.Code, "-", "")) {
		t.Fatal("the code itself is on the disk")
	}
	c := "/" + l.Code
	sum := sha256.Sum256([]byte("program"))
	if n, b := get("GET", c, "curl/8.1"); n != 200 || !strings.HasPrefix(b, "#!/bin/sh") || !strings.Contains(b, hex.EncodeToString(sum[:])) || strings.Contains(b, "@") && strings.Contains(b, "@SUM") || !strings.Contains(b, l.URL) {
		t.Fatalf("sh: %d %s", n, b)
	}
	if n, b := get("GET", strings.ToUpper(strings.ReplaceAll(c, "-", "")), ps); n != 200 || !strings.Contains(b, "Invoke-WebRequest") || strings.Contains(b, "@URL@") || strings.Contains(b, "@SUM") {
		t.Fatalf("ps: %d %s", n, b)
	}
	if n, b := get("GET", c, browser); n != 200 || !strings.Contains(b, "<pre>irm ") {
		t.Fatalf("browser: %d %s", n, b)
	}
	if n, b := get("GET", c+"/linux-amd64.tar.gz", "curl/8"); n != 200 || b != "program" {
		t.Fatalf("file: %d %q", n, b)
	}
	for _, x := range []string{"/", "/robots.txt", c + "/headscale.key", c + "/..%2fheadscale.key", c + "/windows-arm64.zip", c + "/join"} {
		if n, b := get("GET", x, browser); n != 404 || strings.Contains(b, "secret") {
			t.Fatalf("%s: %d %s", x, n, b)
		}
	}
	// a failing Headscale does not use the code up; a given invite does, also when many ask at once
	fail = errors.New("down")
	if n, _ := get("POST", c+"/join", "goblin"); n != 503 {
		t.Fatal(n)
	}
	fail = nil
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); get("POST", c+"/join", "goblin") }()
	}
	wg.Wait()
	if given != 1 {
		t.Fatalf("%d invites for one code", given)
	}
	if n, b := get("GET", c+"/linux-amd64.tar.gz", "x"); n != 403 || strings.Contains(b, "program") {
		t.Fatalf("used code: %d", n)
	}
	if _, b := get("GET", c, "curl/8"); !strings.HasPrefix(b, "echo 'this code is wrong") {
		t.Fatalf("used code for curl: %s", b)
	}
	// expired
	l, _ = NewAddCode(home, p.public)
	core.WriteJSON(addCodesPath(home), pairCodes{hashCode(cleanCode(l.Code)): time.Now().Unix() - 1})
	if n, _ := get("POST", "/"+l.Code+"/join", "x"); n != 403 {
		t.Fatal("expired code worked")
	}
	// guessing gets locked, also for a good code, and strange addresses don't count
	p.wrong = nil
	for range 100 {
		get("GET", "/wp-login.php", "x")
	}
	l, _ = NewAddCode(home, p.public)
	if n, _ := get("GET", "/"+l.Code, browser); n != 200 {
		t.Fatalf("scanners locked the page: %d", n)
	}
	for range 30 {
		get("GET", "/aaaa-aaaa", "x")
	}
	if n, _ := get("GET", "/"+l.Code, browser); n != 429 {
		t.Fatalf("guessing is not limited: %d", n)
	}
}
