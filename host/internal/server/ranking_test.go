package server

import (
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestRanking(t *testing.T) {
	s := &Server{cfg: &core.Config{}, home: t.TempDir()}
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.getRanking(w, httptest.NewRequest("GET", "/api/ranking", nil))
		return w
	}
	if w := get(); w.Code != 404 || slices.Contains(s.features(), "ranking") {
		t.Fatalf("no file: %d %v", w.Code, s.features())
	}
	os.WriteFile(s.rankingFile(), []byte(`{"v":1,"models":[{"model":"x","rating":1303}]}`), 0o600)
	if w := get(); w.Code != 200 || !strings.Contains(w.Body.String(), `"rating":1303`) || !slices.Contains(s.features(), "ranking") {
		t.Fatalf("file: %d %s %v", w.Code, w.Body, s.features())
	}
	os.WriteFile(s.rankingFile(), []byte(`{"v":1,`), 0o600)
	if w := get(); w.Code != 500 {
		t.Fatalf("broken file: %d", w.Code)
	}
}
