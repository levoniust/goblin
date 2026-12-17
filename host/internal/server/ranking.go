package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
)

// The model ranking (2026-12-17): a test program writes ranking.json next to goblin.yaml, normally on one computer;
// clients show it. Goblin only passes it on: it starts no test and picks no agent by it.

func (s *Server) rankingFile() string { return filepath.Join(s.home, "ranking.json") }

func (s *Server) hasRanking() bool {
	st, err := os.Stat(s.rankingFile())
	return err == nil && st.Mode().IsRegular()
}

func (s *Server) getRanking(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(s.rankingFile())
	if err != nil {
		http.Error(w, "no model ranking on this computer", http.StatusNotFound)
		return
	}
	if !json.Valid(b) {
		http.Error(w, "ranking.json is broken", http.StatusInternalServerError)
		return
	}
	writeJSON(w, json.RawMessage(b))
}
