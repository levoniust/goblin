#!/usr/bin/env bash
# Build the packages the home computer gives to new computers (Switchboard: "Add a computer").
#   deploy/packages.sh OUTDIR     then copy OUTDIR/* to Goblin's data folder, in installers/
set -euo pipefail
out=$(mkdir -p "${1:?output folder}" && cd "$1" && pwd); here="$(cd "$(dirname "$0")/.." && pwd)"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
for a in amd64 arm64; do
  "$here/deploy/windows/build.sh" $a "$tmp/w$a"; cp "$here/deploy/windows/install.ps1" "$tmp/w$a/"
  rm -f "$out/windows-$a.zip"
  (cd "$tmp/w$a" && python3 -m zipfile -c "$out/windows-$a.zip" goblin.exe goblinw.exe install.ps1)
  mkdir "$tmp/l$a"; cp "$here/deploy/linux/install.sh" "$tmp/l$a/"
  (cd "$here/host" && GOOS=linux GOARCH=$a CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$tmp/l$a/goblin" ./cmd/goblin)
  tar -czf "$out/linux-$a.tar.gz" --owner=0 --group=0 -C "$tmp/l$a" goblin install.sh
done
ls -l "$out"
