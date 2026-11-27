#!/usr/bin/env bash
# Build the Windows programs (from Linux): goblin.exe (commands, console) and goblinw.exe (the same program without a
# console window, for the Scheduled Tasks and the shortcut).   deploy/windows/build.sh amd64|arm64 OUTDIR
# Not stripped (no -s -w): Defender flagged a stripped build as Trojan:Win32/Bearfoos.A!ml and deleted it (2026-11-14).
set -euo pipefail
arch=${1:?amd64 or arm64}; out=${2:?output folder}
cd "$(dirname "$0")/../../host"
mkdir -p "$out"
GOOS=windows GOARCH=$arch go build -trimpath -o "$out/goblin.exe" ./cmd/goblin
GOOS=windows GOARCH=$arch go build -trimpath -ldflags "-H=windowsgui" -o "$out/goblinw.exe" ./cmd/goblin
