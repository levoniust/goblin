package main

import "testing"

func TestHelpersOf(t *testing.T) {
	const me = "hostA/%5"
	cs := []chat{
		{ID: "@1", Pane: "%1", Name: "price list", By: me},            // on the board
		{ID: "@2", Pane: "%2", Name: "by pane", By: me},               // on the board, by its pane
		{ID: "@3", Pane: "%3", Name: "Worker: forgotten", By: me},     // started before the plan
		{ID: "@4", Pane: "%4", Name: "Worker: other", By: "hostA/%9"}, // another chat's helper
		{ID: "@6", Pane: "%6", Name: "Worker: mine"},                  // the user's own chat
		{ID: "@7", Pane: "%7", Name: "old one", By: me},               // same pane number before a restart, not on the board
		{ID: "@8", Pane: "%8", Name: "used again", By: "hostB/%1"},    // the board's id, now somebody else's chat
	}
	known := []jobHelper{{"A", "@1", "done"}, {"A", "%2", "working"}, {"A", "@8", "done"}, {"B", "@7", "done"}}
	got := ""
	for _, c := range helpersOf(cs, "A", me, known) {
		got += c.ID
	}
	if got != "@1@2@3" {
		t.Errorf("closes %s, want @1@2@3", got)
	}
	if len(helpersOf(cs, "A", "", known)) != 0 {
		t.Error("closes chats without knowing who it is")
	}
}
