# Goblin client API, version 1

This is the contract between a Goblin node (back end, this repo) and its client (the Switchboard app). Either side can be
upgraded on its own as long as both keep to it.

## Rules
- **Discover, don't assume.** A client reads `GET /api/info` first. It may use an endpoint only when the node lists the
  matching name in `features`. A node without a feature greys out that function ("update this computer").
- **Additive only within a major version.** New endpoints, new fields and new feature names may be added at any time.
  Existing fields keep their name, type and meaning. Clients ignore fields they don't know.
- **Breaking change = new major version.** Nodes then report `"api": 2` and keep serving API 1 for at least one release.
  A client that only knows API 1 talks to a node that reports a higher `api` using API 1 (nodes keep it available).
- **Mixed nodes are normal.** Nodes of different versions form one network; the mesh protocol between nodes follows the
  same additive rule (unknown hello fields are ignored).

## Security (every call except `/health`, `/api/ping`, `/api/pair`, `/api/join`)
- HTTPS with a self-signed certificate. The client pins `sha256(cert DER)` from the member log (`pin` of each host).
- Header `X-Goblin-Auth: <member_id>.<unix_ms>.<nonce>.<sig>`. `sig` = Ed25519 over
  `goblin-req1|METHOD|path?query|unix_ms|nonce` (path and query as sent, without this header). Nodes accept ±120 s and
  reject a reused nonce. Member id = first 16 hex of sha256(public key). Works for websockets and through the relay.
- `401` = bad signature or not a member (removed clients get this everywhere once the removal reaches the node).

## Info
`GET /api/info` →
```json
{"product":"goblin","api":1,"version":"0.2.0","name":"desktop","host_id":"784e…","node_id":"784e…","net":"784e…",
 "os":"linux","features":["sessions","keys",…],"launchers":[…],"kinds":["claude","pi","shell"],"roots":["/home/me"],
 "links":{"vigil":"http://…"},"vigil":true,"proto":2,"goblin":1}
```
`proto`, `goblin`, `node_id`, `kinds` and `vigil` are kept for app builds made before API 1 was written down.

## Feature names and what they cover
| feature | endpoints |
|---|---|
| `names` | 0.8.0: chats name themselves (terminal title of Claude Code, OpenCode and Kilo; else the first words of the first message). Only chats started without a name; the orchestrator and shells keep theirs. `POST /api/sessions/{sid}/rename` with a name fixes it, with `""` the chat names itself again |
| `add_computer` | 0.10.0, only on the home computer when it can: `POST /api/computers/invite` → `{code,url,windows,linux,expires}`: the one line to type on a new computer (expires in ms). 503 while the private network is not connected |
| `sessions` | `GET /api/sessions` (list of chats: `id, index, name, pane, pid, cwd, command, activity, dead`, plus launcher info), `POST /api/sessions` `{kind, cwd, name}`, `POST /api/sessions/{sid}/rename`, `DELETE /api/sessions/{sid}` |
| `keys` | `POST /api/sessions/{sid}/keys` `{keys:[…], text}` (tmux key names) |
| `screen` | `GET /api/sessions/{sid}/screen?lines=N` → screen text |
| `term` | websocket `GET /api/sessions/{sid}/term?mode=fixed&cols=&rows=` (raw terminal bytes both ways) |
| `reader2` | the same websocket with `mode=reader&proto=2`: first message `{full:true, tail, proto:2, w, alt}` (whole scrollback), then text updates |
| `fs` | `GET /api/fs?path=` → folders under the node's `roots` (for "start chat in") |
| `launchers` | `GET /api/launchers` → `[{kind,label,name,command,resume,claude,accent,icon,process}]` |
| `resume` | `GET /api/resume` (chats that can be continued after a reboot), `POST /api/resume` `{index}` or `{all:true}` or `{dismiss:true}` |
| `events` | websocket `GET /api/events`: `{type:"hello",version,host,net,hub,epoch}`, `{type:"sessions"}`, `{type:"network",what}`, `{type:"speedtest",test,hosts}` (the client answers with its timings), `{type:"info"}` (settings changed: re-read `/api/info`) |
| `network` | `GET /api/network` → `{net,self,hub,epoch,coordinator,hosts:[{id,name,pin,addrs,online,self,last_ok,boot,never_hub,prefer,os,version,hub,via}],clients:[{id,name,last}],pending:[…],joining}`; `GET /api/log`, `POST /api/log` (signed member-log events). `via` (0.2+): this node has no direct connection to that host, but the named online host does (reach it through the relay). |
| `approvals` | `pending` in `/api/network` (`{id,kind,name,pub,code,at,via}`); approve = `POST /api/log` with a signed `add`; `POST /api/pending/{id}/dismiss` |
| `relay` | `/relay/<host_id>/<any client path>`: the hub forwards to that host (websockets too); auth is checked by the target |
| `speedtest` | `GET /api/speedtest?bytes=N` (≤ 1 MB of random bytes), `POST /api/network/test` (ask for a hub test) |
| `links` | `links` in `/api/info`: name → URL of a web page the app may show (`vigil` = the Vigil tab) |
| `linkproxy` | `/api/link/<name>/<path>` (any method): the node fetches `<path>` from `links.<name>` for the client (works through the relay too). Root-relative links in HTML (`href="/`, `src="/`, `action="/`, `fetch('/`) and redirects are rewritten to stay under `/api/link/<name>/`. Request headers passed: Content-Type, Accept, Accept-Language; response: Content-Type, Cache-Control, Location. |
| `upload` | `POST /api/upload?name=<file name>` with the file as the raw body (≤ 25 MB) → `{path,size}`: saved under `<goblin home>/uploads` on that node (kept 30 days); the app types the path into the chat (0.2.1+) |
| `alerts` | `GET /api/alerts` (newest first: `{id,ts,pane,window,session_name,kind,type,title,body,state,answered,options,host}`, type permission/question/done, state open/answered/closed), `GET /api/alerts/{id}`, `POST /api/alerts/{id}/answer` `{key}` (presses that key in the chat); events `{type:"alert",alert}` (0.2.1+) |
| `status` | sessions carry a real `status` (working, permission, question, done, idle), `last` and `pending` (the open alert), fed by `goblin hook` from the harnesses (0.2.1+) |
| `file` | `GET /api/file?path=<absolute or ~/ path>` → that file read only (≤ 50 MB, Content-Type from the extension, `X-Goblin-Path` = the full path): the app opens files a chat mentions (0.2.1+) |
| `models` | `GET /api/models` → `[{name,url,up,kind,models:[{id,state,ctx,file,inputs,preferred}],local,error}]` (`inputs` 0.4+: text/image/audio/video when the server reports them; `preferred` 0.6.1+: listed in the node's `auto_prefer`, so `auto` routing picks it first while it has a free slot): the node's model servers (usual local ports + `models:` in goblin.yaml); a server that stopped keeps its models with state `stopped` (0.7.0+: for 10 minutes, or for good when `startable`). 0.7.0+ adds per server `alias_of` (another address of that server: count it once), `manual` (never pick it automatically), `startable` (a request starts it), and per model `slots` (requests at once). Launchers with `model: auto` are sent with the current house model's id |
| `ranking` | `GET /api/ranking` → the model ranking a test program saved as `ranking.json` next to goblin.yaml, unchanged: `{v:1, updated, preliminary, models:[{id,model,program,pc,setup,kind,rating,low,high,passed,tries,tokens_per_second,tested,tasks:[{task,passed,tries,minutes}]}], tasks:[{task,rating}]}` (`kind`: `""`, `old` = a setup no longer used, `comparison`). The feature is only there on a computer that has the file. Goblin starts no tests and picks no agents by it |
| `model_tests` | `GET /api/ranking/tests` → what the automatic tester (a service of its own on one computer) does: `{v, beat, running, paused, now:{id,model,pc,task,started,step,steps}\|null, bench:{ok,at,problem}, items:[{id,model,pc,program,state,note,done,total}]}` (`state`: `waiting`, `testing`, `done`, `problem`, `skipped`; `running` false = the tester has been silent for 15 minutes). `POST /api/ranking/tests` with `{paused: bool}` or `{again: "<id>"}`. A model that could not be tested, or a tester that stopped, gives one alert |
| `llm` | `/api/llm/<server>/v1/...` (any method): forwarded to that model server, streamed (OpenAI, llama.cpp and Anthropic `/v1/messages` routes, whatever the server has). A stopped server with a `start:` command is started first |
| `load` | `GET /api/load` → `{accepting,ac,battery,gpus:[{name,util,mem_used,mem_total}],servers:[{name,busy,slots,in_flight}]}`: `busy` = requests running now (llama.cpp `/slots` in use, or Goblin's own `/api/llm` requests), GPUs from nvidia-smi. `POST /api/load/accepting` `{on}`: `false` = automatic routing skips this node (it still answers when asked by name); kept across restarts (0.3.0+) |
| `board` | `GET /api/boards` (every board, newest first), `GET /api/board/{chat}` → `{pane,name,goal,steps:[{title,state,note}],percent,current,updates:[{ts,text,auto}],questions:[{id,ts,text,options,state,option,note,answered,by}],closed,started,updated}`; `POST /api/board/{chat}` `{op:"plan",goal,steps}` / `{op:"step",n,state,note}` / `{op:"update",text}` / `{op:"ask",text,options}` → `{question}` / `{op:"close"}`; `POST /api/board/{chat}/answer` `{question,option,note}` (option and/or note; 409 when already answered). Events `{type:"board",chat}`. Steps: todo, working, done, failed, skipped; Goblin adds a line of its own after 5 quiet minutes (0.4.0+). 0.8.0 (`board2`): steps also have `size` (1 small, 2 medium, 3 big), `part`/`parts`, `started`, `finished`; percent = done work by size (a failed step is not done, a skipped one does not count); `helpers:[{host,chat,name,state,ts}]` (working, waiting, done, trouble, stopped; kept by goblin-agent), `result:{done,not_done,needs}`, and `view:{state,now,left:[title],latest,latest_ts,eta_min,eta_max,minutes}` in plain words (state: starting, working, needs_you, problem, paused, finished, ended (= closed with work left or failed), stopped; eta = rough minutes, absent while unknown). After a reboot the boards of the chats that are gone stay in `GET /api/boards` with pane `old-<started>` and view.state `stopped` (or finished/ended). Ops: plan takes `sizes`, step takes `part`+`parts`, close takes `result`, new op `helper` |
| `health` | Claude account health (0.5.0+): a Claude Code launcher (command `claude ...`) in `/api/launchers` and `/api/info` gets `health: {state,until,detail,error,since}` while its account can't be used: state `limited` (usage limit; back by itself at `until`), `login` (signed out / login expired), `billing` (subscription not paid / account on hold), `error` (overloaded / server errors; `until` ≈ 5 min). No `health` = usable; a `limited`/`error` past its `until` is usable too. Every Claude Code launcher on a node shares the one account of that computer's user. Set by Claude Code's `StopFailure` hook (any Claude session of that user, Goblin chat or not), cleared by the next turn that ends normally. Each change makes one alert with no `pane` (`session_name` "Claude", `kind` "claude", type done, title e.g. "Usage limit until 15:00" / "Works again") and an `{type:"info"}` event (re-read the launchers). A chat whose turn failed this way finishes with the title "Claude: usage limit until 15:00" and the error text as body |
| `questions` | Question dialogs answered from the app (0.6.0+). An open alert of type question carries `questions: [{header,question,options:[{key,label,detail}],multi,other}]` (EVERY question of the dialog; `other` = a typed answer is possible) and `ui` (`claude-code`, `kilo`, `pi`, or for dialogs read off the screen `digits` / `arrows`). `GET /api/alerts/{id}` reads what the hook could not send off the chat's screen: a Claude Code permission prompt's real choices (also as `screen_options`), a Pi select dialog. `POST /api/alerts/{id}/answer` `{answers:[{pick:[1-based option numbers],text}]}` (one entry per question, in order) answers the whole dialog at once: the host presses the keys that dialog needs and returns `{answered}` (e.g. "Green · Small · Cheese, Onion"); 400 when an answer doesn't fit (no answer, an unknown option, two picks on a single choice, text where `other` is false). The old `{key}` still works. Claude Code's "waiting for your input" reminder no longer closes an open question or permission alert |

Not yet (extended list): `alerts` (`GET /api/alerts` returns `[]` today), hooks, push.

## Pairing (no auth header)
- `POST /api/pair` `{code, name, pub}` with the one-time code from `goblin pair` → the member log including the new client.
- `POST /api/join` (host joining another host's network) → pending until a client or a host with the PIN approves.
