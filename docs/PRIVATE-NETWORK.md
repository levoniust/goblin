# Private network and SSH between computers

Optional. Goblin's computers find each other on the LAN and over Tailscale by themselves. With a private network they also
reach each other from anywhere else (mobile data, a hotel, another house), and every computer can open SSH to the others.
It is built into Goblin: no extra program, no administrator rights, and it runs beside a normal Tailscale or other VPN.

It needs your own [Headscale](https://headscale.net) server (0.29 or newer) on a public https address. Put no proxy in
front that can't pass WebSockets (Cloudflare's orange-cloud proxy and tunnels don't work).

## Set up the home computer (once)

One computer, the *home computer*, hands out access. Pick one that is always on.

1. Make an API key: `headscale apikeys create --expiration 365d`.
2. Save it as `headscale.key` in Goblin's data folder (only your user may read it).
3. Set `private_network: https://headscale.example.com` in `goblin.yaml` and restart Goblin.

The other computers need no settings. `goblin status` shows whether a computer is connected and which one is home.
Renew the key before it expires: computers that are already in keep working, new ones can't join.

## Computers

- **Already in your Goblin network, or joined at home:** connects by itself, within about half a minute.
- **A new computer, anywhere:** "Add a computer" in Switchboard (or `goblin invite` on the home computer) gives one line to type
  on it. See below.
- **Goblin is already installed there:** the `goblin join goblin://invite/...` line from `goblin invite`. It works once, for
  24 hours. Send it like a password.
- Each computer gets its own Headscale user, named after it. `goblin remove` also deletes that user.
- Users on the Headscale server that Goblin did not make are never touched. Don't name your own `invite-...` or
  `something-` plus the first eight characters of a Goblin host id.

At home the computers still talk directly; the private network is used when that fails.

## Adding a computer with one typed line

    Windows:  irm https://goblin.example.com/k7qm-2xpd | iex
    Linux:    curl -fsSL https://goblin.example.com/k7qm-2xpd | sh

The line downloads Goblin, installs it, asks to join and shows a check code; you approve the computer in Switchboard. A code
works for one computer, for an hour. Windows x64 and ARM, Linux x86-64 and ARM64 (with systemd).

Set up once, on the home computer:

1. Build the packages and put them in Goblin's data folder: `deploy/packages.sh OUT`, then copy `OUT/*` to `installers/`.
   Do this again after every Goblin update.
2. Point a public https address at port 8210 of this computer with your reverse proxy (plain http inside).
3. Set `add_computer: https://goblin.example.com` (and `add_port` for another port) and restart Goblin.

Without a valid code the page gives nothing. With one it gives the setup script and the program; the key to the private
network is given once, at the very end, and uses the code up. Wrong codes are limited to 30 a minute. Nothing else of Goblin
is reachable through it.

On Windows the setup asks for administrator permission once; use an account that is an administrator itself. Windows may
also ask whether `goblinw` may use the network: click Allow.

## SSH

    goblin ssh NAME             a terminal on that computer
    goblin ssh NAME COMMAND     run something there; the exit code comes back
    goblin ssh --setup          once: makes plain ssh, scp and sftp work with NAME.goblin

It needs the `ssh` program on the computer you start from, and nothing on the other one: the SSH server is part of Goblin.
Windows computers run commands through cmd.exe, others through the user's shell. You are the user Goblin runs as, not an
administrator.

Every session goes through the home computer, also between two other computers, and stays encrypted between the two ends.
When the home computer is off, there is no SSH.

- **Who gets in:** the computers of your Goblin network, with the key they already have. No passwords. Phones don't.
- **Removed computers** are refused at once; a session that is still open ends within about half a minute.
- **`ssh: off`** in `goblin.yaml` closes a computer for SSH, without a restart.
- **`ssh.log`** in the data folder lists who connected and what they ran.

Any computer in your network can run anything on the others, as your user. Approve only computers you trust that far.

## When something is off

- `private-net.log` in the data folder has the details of the connection.
- If the Headscale server is down, connected computers keep working; one that restarts meanwhile can't get back in until
  the server is up.
- Two computers that can't reach each other directly are connected through Tailscale's public relays (Headscale's default).
  The relays can't read the traffic.
- `private_network: off` keeps one computer out of it.
