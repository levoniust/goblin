package server

import (
	"os"
	"path/filepath"
)

// Helpers (chats another agent started) never run a paid cloud agent: it would use up a person's plan without their
// yes. The chat gets GOBLIN_HELPER=1, and three things act on it: the OpenCode and Pi plugins refuse such a command
// (deploy/hooks), goblin-agent refuses to open one, and the programs of the paid agents lead to the refusal below, which
// also stops scripts. It stops mistakes and shortcuts; it is no wall against a program that works around it on purpose.

const helperNo = "Refused by Goblin: Claude and ChatGPT use the person's paid plan and are never started by a helper. Do it yourself with the tools you have, or say in your answer that you need one and why."

var paidPrograms = []string{"claude", "codex"}

// helperBin writes the stand-ins and gives their folder. Both kinds on every system: Git Bash on Windows runs the first.
func (s *Server) helperBin() string {
	dir := filepath.Join(s.home, "helper-bin")
	os.MkdirAll(dir, 0o755)
	for _, p := range paidPrograms {
		os.WriteFile(filepath.Join(dir, p), []byte("#!/bin/sh\necho \""+helperNo+"\" >&2\nexit 9\n"), 0o755)
		os.WriteFile(filepath.Join(dir, p+".cmd"), []byte("@echo off\r\necho "+helperNo+" 1>&2\r\nexit /b 9\r\n"), 0o755)
	}
	return dir
}
