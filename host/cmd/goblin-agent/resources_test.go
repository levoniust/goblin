package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWhoCanHelp(t *testing.T) {
	node := func(name, extra string) nodeInfo {
		var n nodeInfo
		base := `{"Name":"` + name + `","Online":true,"power":{"ac":true,"battery":-1},
			"launchers":[{"kind":"orchestrator","model":"m","orchestrator":true},{"kind":"pi","model":"m"}],
			"models":[{"name":"s","up":true,"models":[{"id":"m"}]}],"room":[{"model":"m","slots":3,"used":0,"free":3}]}`
		for _, j := range []string{base, extra} {
			if err := json.Unmarshal([]byte(j), &n); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	got := whoCanHelp([]nodeInfo{
		node("Free", `{}`),
		node("Working", `{"load":{"accepting":true,"gpus":[{"util":98}],"servers":[{"name":"s","busy":1}]}}`),
		node("Gaming", `{"load":{"accepting":true,"gpus":[{"util":98}],"servers":[{"name":"s","busy":0}]}}`),
		node("Battery", `{"power":{"ac":false,"battery":80}}`),
		node("Paused", `{"load":{"accepting":false}}`),
		node("Full", `{"room":[{"model":"m","slots":3,"used":3,"free":0}]}`),
		node("Off", `{"Online":false}`),
	})
	if !strings.HasPrefix(got, "Room for helpers now: Free (pi, m): 3; Working (pi, m): 3.\n") {
		t.Errorf("got %q", got)
	}

	hub := `{"Hub":true,"room":[{"model":"m","slots":8,"used":1,"free":7}]`
	pick := func(ns ...nodeInfo) string { h, k := pickPlace(ns, nil); return h + " " + k }
	if p := pick(node("Main", hub+`}`), node("Other", `{}`)); p != "Other pi" {
		t.Errorf("the idle one: %s", p)
	}
	if p := pick(node("Main", hub+`}`), node("Other", `{"room":[{"model":"m","slots":3,"used":1,"free":2}]}`)); p != "Other pi" {
		t.Errorf("equal, not the primary: %s", p)
	}
	if p := pick(node("Main", hub+`}`), node("Other", `{"room":[{"model":"m","slots":3,"used":2,"free":1}]}`)); p != "Main pi" {
		t.Errorf("the less busy one: %s", p)
	}
	small := node("Small", `{"launchers":[{"kind":"pi","model":"tiny"}],"models":[{"name":"s","up":true,"models":[{"id":"tiny"}]}],"room":[{"model":"tiny","slots":1,"used":0,"free":1}]}`)
	if p := pick(node("Main", hub+`}`), small); p != "Main pi" {
		t.Errorf("never a weaker model by itself: %s", p)
	}

	if h, _ := pickPlace([]nodeInfo{node("Main", hub+`}`), node("Other", `{}`)}, []string{"Other"}); h != "Main" {
		t.Errorf("sent to %s, where this job's helper broke down", h)
	}
	two := []nodeInfo{node("Main", hub+`}`), node("Other", `{}`)}
	if onePiece("Main", 0, two) == "" {
		t.Error("first helper for everything, other computers free: no question asked")
	}
	if onePiece("Main", 1, two) != "" || onePiece("Main", 0, two[:1]) != "" {
		t.Error("asked although it already has helpers, or nobody else has room")
	}
}
