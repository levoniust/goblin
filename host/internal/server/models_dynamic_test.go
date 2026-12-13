package server

import (
	"context"
	"testing"
	"time"

	"github.com/levoniust/goblin/host/internal/core"
)

func TestStoppedServersAreForgotten(t *testing.T) {
	up := fake(map[string]string{"/v1/models": `{"data":[{"id":"m1"}]}`})
	s := &Server{cfg: &core.Config{Models: []core.ModelEndpoint{{Name: "box", URL: up.URL}, {Name: "idle", URL: up.URL + "/x", Start: "true"}}}}
	get := func(name string) (ModelServer, bool) {
		s.models.at = time.Time{}
		for _, m := range s.modelServers(context.Background()) {
			if m.Name == name {
				return m, true
			}
		}
		return ModelServer{}, false
	}
	if m, _ := get("box"); !m.Up || len(m.Models) != 1 {
		t.Fatalf("up: %+v", m)
	}
	s.models.seen[up.URL+"/x"] = seenServer{ModelServer{Name: "idle", Models: []ModelInfo{{ID: "m2"}}}, time.Now().Add(-time.Hour)}
	up.Close()
	if m, _ := get("box"); m.Up || len(m.Models) != 1 || m.Models[0].State != "stopped" {
		t.Fatalf("just stopped: %+v", m)
	}
	was := s.models.seen[up.URL]
	was.at = time.Now().Add(-keepStopped - time.Minute)
	s.models.seen[up.URL] = was
	if m, _ := get("box"); len(m.Models) != 0 {
		t.Fatalf("long gone: %+v", m)
	}
	if m, _ := get("idle"); len(m.Models) != 1 || !m.Startable { // a request starts it: kept
		t.Fatalf("startable: %+v", m)
	}
}

func TestAliasRouterSlotsAndHouseModel(t *testing.T) {
	router := fake(map[string]string{"/v1/models": `{"data":[{"id":"a","status":{"value":"loaded","args":["x","--ctx-size","4096","--parallel","3"]}},{"id":"b","status":{"value":"unloaded"}}]}`})
	defer router.Close()
	if m := probeModels(context.Background(), "", router.URL); m.Models[0].Slots != 3 || m.Models[0].Ctx != 4096 || m.Models[1].Slots != 0 {
		t.Fatalf("router: %+v", m)
	}
	basalt := fake(map[string]string{"/v1/models": `{"data":[{"id":"a","owned_by":"basalt","status":{"value":"unloaded"}}]}`,
		"/props": `{"default_generation_settings":{"n_ctx":131072},"total_slots":3,"model_path":"C:\\m\\a.basalt"}`})
	defer basalt.Close()
	if m := probeModels(context.Background(), "", basalt.URL); m.Kind != "basalt" || m.Models[0].Slots != 3 || m.Models[0].Ctx != 131072 || m.Models[0].State != "unloaded" {
		t.Fatalf("basalt: %+v", m)
	}
	ms := []ModelInfo{{ID: "big", Ctx: 10, Slots: 8}}
	list := []ModelServer{{Name: "nas", URL: "http://10.0.0.9:8083", Up: true, path: "/m/big", Models: ms},
		{Name: "8080", URL: "http://127.0.0.1:8080", Up: true, path: "/m/big", Models: ms},
		{Name: "8082", URL: "http://127.0.0.1:8082", Up: true, path: "/m/big", Models: ms},
		{Name: "other", URL: "http://10.0.0.8:8083", Up: true, path: "/m/other", Models: ms}}
	markAliases(list)
	if list[0].AliasOf != "8080" || list[1].AliasOf != "" || list[2].AliasOf != "" || list[3].AliasOf != "" {
		t.Fatalf("alias: %+v", list)
	}
	if got := withPreferred(list, []string{"8080"}); !got[1].Models[0].Preferred || got[2].Models[0].Preferred {
		t.Fatal("auto_prefer by server name")
	}
	list = []ModelServer{{Name: "rp", Up: true, Manual: true, Models: []ModelInfo{{ID: "rp"}}}, {Name: "x", Up: true, Models: []ModelInfo{{ID: "x"}}}, {Name: "8080", Up: true, Models: ms}}
	if a, b := houseModel(list, []string{"8080"}), houseModel(list, nil); a != "big" || b != "x" {
		t.Fatal(a, b)
	}
}
