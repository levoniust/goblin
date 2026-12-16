#!/bin/sh
# Goblin setup for Linux (x86-64 and ARM64). Downloads, installs, and asks to join your network.
main() {
  set -eu
  url='@URL@'
  stop() { echo "Goblin setup stopped: $1" >&2; exit 1; }
  [ "$(uname -s)" = Linux ] || stop "this line is for Linux"
  [ "$(id -u)" != 0 ] || stop "run this as your normal user, without sudo"
  case "$(uname -m)" in
    x86_64) pkg=linux-amd64.tar.gz; sum='@SUM linux-amd64.tar.gz@' ;;
    aarch64 | arm64) pkg=linux-arm64.tar.gz; sum='@SUM linux-arm64.tar.gz@' ;;
    *) stop "no Goblin for a $(uname -m) computer" ;;
  esac
  [ -n "$sum" ] || stop "the home computer has no $pkg to give"
  for c in bash curl tar sha256sum; do command -v $c >/dev/null || stop "please install $c first"; done
  systemctl --user show-environment >/dev/null 2>&1 || stop "Goblin needs systemd with a user session (sign in normally, not with su)"
  if ! command -v tmux >/dev/null; then
    echo "Goblin needs tmux for its chats. Installing it (sudo may ask for your password)..."
    if command -v apt-get >/dev/null; then { sudo apt-get update -q; sudo DEBIAN_FRONTEND=noninteractive apt-get install -yq tmux; } </dev/null >/dev/null
    elif command -v dnf >/dev/null; then sudo dnf install -y tmux </dev/null >/dev/null
    elif command -v pacman >/dev/null; then sudo pacman -S --noconfirm tmux </dev/null >/dev/null
    elif command -v zypper >/dev/null; then sudo zypper --non-interactive install tmux </dev/null >/dev/null
    fi || true
    command -v tmux >/dev/null || stop "please install tmux, then run the line again"
  fi
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  echo "1/3 Downloading Goblin ($pkg)..."
  curl -fsSL "$url/$pkg" -o "$tmp/p.tar.gz" || stop "the download failed"
  echo "$sum  $tmp/p.tar.gz" | sha256sum -c - >/dev/null 2>&1 || stop "the download is damaged; run the line again"
  mkdir "$tmp/f"
  tar -xzf "$tmp/p.tar.gz" -C "$tmp/f"
  echo "2/3 Installing..."
  bash "$tmp/f/install.sh" "$tmp/f/goblin" >"$tmp/log" 2>&1 </dev/null || { cat "$tmp/log" >&2; stop "the installation did not finish"; }
  loginctl --no-ask-password enable-linger "$(id -un)" >/dev/null 2>&1 || echo "note: run 'sudo loginctl enable-linger $(id -un)' so Goblin also runs when nobody is signed in"
  echo "3/3 Joining your network..."
  "$HOME/.local/bin/goblin" join "$url" </dev/null
}
main
