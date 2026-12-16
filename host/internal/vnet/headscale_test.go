package vnet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNames(t *testing.T) {
	for in, want := range map[string]string{"Den-PC": "den-pc", "Ann's PC": "ann-s-pc", "3090 box": "pc-3090-box", "äö": "pc"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	if IPOf(HostName("100.64.0.3")+":8200") != "100.64.0.3" || IPOf("100.64.0.3:8200") != "" || IPOf("x.goblin-net:1") != "" {
		t.Error("private address names")
	}
}

// Sweep must only touch users Goblin made, and only for hosts that are gone.
func TestSweep(t *testing.T) {
	old, now := time.Now().Add(-72*time.Hour), time.Now()
	users := []User{{"1", "surface-33b490e3", old}, {"2", "gone-aaaaaaaa", old}, {"3", "tim", old}, {"4", "family-phone", old},
		{"5", "invite-1", now}, {"6", "invite-2", old}, {"7", "invite-3", now}, {"8", "invite-4", now}}
	nodes := []Node{{"21", []string{"100.64.0.2"}, users[1]}, {"51", []string{"100.64.0.5"}, users[4]}, {"81", []string{"100.64.0.8"}, users[7]}}
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			return
		}
		switch r.Method + r.URL.Path {
		case "GET/api/v1/user":
			json.NewEncoder(w).Encode(map[string]any{"users": users})
		case "GET/api/v1/node":
			json.NewEncoder(w).Encode(map[string]any{"nodes": nodes})
		default:
			calls = append(calls, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/"))
			w.Write([]byte("{}"))
		}
	}))
	defer srv.Close()
	a := &Admin{URL: srv.URL, key: "k"}
	_, err := a.Sweep(context.Background(), func(ip string) (string, string) {
		switch ip {
		case "100.64.0.5":
			return "Laptop", "bbbbbbbbcccccccc" // approved
		case "100.64.0.8":
			return "", "ddddddddeeeeeeee" // approved, then removed
		}
		return "", ""
	}, func(p string) bool { return p == "aaaaaaaa" })
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DELETE node/21", "DELETE node/81", "DELETE user/2", "DELETE user/6", "DELETE user/8", "POST user/5/rename/laptop-bbbbbbbb"}
	slices.Sort(calls)
	if !slices.Equal(calls, want) {
		t.Fatalf("got  %v\nwant %v", calls, want)
	}
}
