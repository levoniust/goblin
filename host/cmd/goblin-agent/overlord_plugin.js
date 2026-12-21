// Goblin Overlord guard (OpenCode / Kilo plugin). `goblin-agent overlord` writes this file at every start: do not
// edit it here. Rules in a text file are not enough for small models (2026-12-13: 4 of 11 small jobs ran without a plan,
// so the person saw an empty screen). This makes them hold:
//   1. no plan on the screen yet -> every tool that does work is refused, with the way out in the message;
//   2. files outside the Overlord's own folder are never edited by it, only by its workers;
//   3. it stopped, but the job is still open and nothing runs and nobody was asked -> it is told to go on (twice at most).
//   4. paid cloud agents (Claude, ChatGPT) are never started past goblin-agent, which asks the person first (cloud.go).
// If the board can't be read nothing is refused, except by rule 4.
import { execFile } from "node:child_process";
import path from "node:path";

const BIN = process.env.GOBLIN_AGENT_BIN || "goblin-agent";
const board = () =>
  new Promise((done) =>
    execFile(BIN, ["board"], { timeout: 15000 }, (err, out) => {
      try {
        done(err ? null : JSON.parse(out));
      } catch {
        done(null);
      }
    }),
  );

const PLAN =
  "Refused: the person's screen is still empty. If this is a job (anything that changes, fixes, makes, fetches, checks or tests something), " +
  'first run: goblin-agent plan "<the goal in plain words>" -- "<step> [small]" "<step> [medium]" ... ' +
  "Two steps are enough and you can change the plan later. Then hand the work to a worker. If it is only a question you can already answer, answer it now.";
const HANDS =
  "Refused: you don't edit project files yourself. Give it to a worker (goblin-agent new HOST KIND ...), or to the one that is already on it (goblin-agent type HOST ID ...).";
const CLOUD =
  "Refused: Claude and ChatGPT use the person's paid plan. Never start them yourself. Use a local model, or ask first: " +
  'goblin-agent ask-cloud HOST KIND "<why the local models are not enough>", and after a yes: goblin-agent new HOST KIND ...';
// claude / codex as the program of a command (also after env, sudo, ssh HOST, a pipe, ...), or the local-only switch touched
const cloudCommand = (c) =>
  /GOBLIN_(LOCAL_ONLY|KIND|CHAT|HELPER)\s*=|\bunset\s+GOBLIN_|\benv\s+(-i|-u)\b/.test(c) ||
  /(^|[;&|(`\n]|\b(then|do|else)\s)\s*(((\S*\/)?(env|sudo|nohup|exec|command|timeout|time|xargs|npx|setsid|nice)(\s+(-\S+|\d\S*|\w+=\S*))*|((\S*[\/\\])?goblin(\.exe)?\s+)?ssh(\s+-\S+(\s+\w+=\S+)?)*\s+[\w.@-]+|(\S*\/)?(ba|z)?sh\s+-\w*c|\w+=\S*)\s+["']?)*["']?([\w.~$\/\\{}:@-]*[\/\\])?(claude|codex)(\.exe|\.cmd)?(?=\s|$|["'`;&|)])/.test(c);
// the words handed to goblin-agent (a question, a task, a plan) may mention Claude: only look outside quotes there
const withoutText = (c) => (/^\s*(\S*\/)?goblin-agent(\s|$)/.test(c) ? c.replace(/"(\\.|[^"\\$`])*"|'[^']*'/g, '""') : c);
const GO_ON =
  "(Message from Goblin, not from the person.) You stopped, but the job on the person's screen is still open, no helper is working and nothing was asked. " +
  "They do not read this chat. Do one of these now: go on with the next step; ask them with goblin-agent ask-tim \"...\" --option \"...\"; " +
  "or end the job with goblin-agent finish --done \"...\" --not-done \"...\".";

export const GoblinOverlord = async ({ client, directory }) => {
  const root = path.resolve(directory);
  const inside = (p) => {
    const r = path.relative(root, path.resolve(root, String(p ?? "")));
    return r === "" || (!r.startsWith("..") && !path.isAbsolute(r));
  };
  let main = ""; // the session the person talks to
  let fresh = true; // a message from the person that no plan has answered yet
  let mine = false; // the next message is our own nudge
  let nudges = 0;
  let aborted = false;
  let turn = 0;

  return {
    "chat.message": async ({ sessionID }) => {
      if (!main) main = sessionID;
      turn++;
      if (mine) {
        mine = false;
        return;
      }
      main = sessionID;
      fresh = true;
      aborted = false;
      nudges = 0;
    },

    "tool.execute.before": async ({ tool }, { args }) => {
      const file = args?.filePath ?? args?.path;
      const edits = tool === "edit" || tool === "write" || tool === "patch" || tool === "multiedit" || tool === "apply_patch";
      if (edits) {
        if (file !== undefined && inside(file)) return; // its notes
        throw new Error(HANDS);
      }
      const reads = tool === "read" || tool === "grep" || tool === "glob" || tool === "list";
      if (reads && inside(file)) return;
      if (!(reads || tool === "bash" || tool === "task")) return;
      if (tool === "bash" && cloudCommand(withoutText(String(args?.command ?? "")))) throw new Error(CLOUD);
      if (tool === "bash" && /^\s*(\S*\/)?goblin-agent(\s|$)/.test(String(args?.command ?? ""))) return;
      if (!fresh) return;
      const b = await board();
      if (!b || b.state === "open") {
        if (b) fresh = false;
        return;
      }
      throw new Error(PLAN);
    },

    event: async ({ event }) => {
      const p = event?.properties ?? {};
      if (p.info?.error?.name === "MessageAbortedError" || p.error?.name === "MessageAbortedError") aborted = true; // the person pressed stop
      if (event?.type !== "session.idle" || p.sessionID !== main || aborted || nudges >= 2) return;
      const at = turn;
      setTimeout(async () => {
        const b = await board();
        if (at !== turn || aborted || !b || b.state !== "open" || b.questions > 0 || b.helpers > 0) return;
        nudges++;
        mine = true;
        try {
          await client.session.promptAsync({ path: { id: main }, body: { parts: [{ type: "text", text: GO_ON }] } });
        } catch {
          mine = false;
        }
      }, 4000);
    },
  };
};
