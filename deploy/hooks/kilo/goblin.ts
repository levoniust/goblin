/**
 * Goblin plugin for OpenCode (and Kilo Code, same plugin API): tells Goblin what the chat is doing, so Switchboard shows it as
 * working / needs permission / has a question / done and the phone gets alerts.
 *
 * It sends Claude Code-shaped hook events to `goblin hook claude` (one mapping for every harness), only when the
 * state changes. It blocks nothing (except paid agents in a helper), never prints and ignores every error; outside a Goblin chat (no GOBLIN_KIND)
 * it does nothing.
 *
 * Install: copy to ~/.config/opencode/plugin/goblin.ts, for Kilo ~/.config/kilo/plugin/goblin.ts (Windows: %USERPROFILE%\.config\kilo\plugin\). The goblin program
 * is GOBLIN_BIN, else C:\AI\goblin\goblin.exe on Windows, else `goblin` on the PATH.
 */
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";

function goblinBin(): string {
  if (process.env.GOBLIN_BIN) return process.env.GOBLIN_BIN;
  if (process.platform === "win32" && existsSync("C:\\AI\\goblin\\goblin.exe")) return "C:\\AI\\goblin\\goblin.exe";
  return "goblin";
}

// A helper (a chat another agent started) never runs Claude or ChatGPT: they use a person's paid plan. The same rule stands in
// the Overlord's guard (goblin-agent/overlord_plugin.js) and in the other plugin; hooks_test.go keeps them equal.
const helper = !!process.env.GOBLIN_HELPER;
const NO_CLOUD =
  "Refused by Goblin: Claude and ChatGPT use the person's paid plan and are never started by a helper. Do it yourself with the tools you have, or say in your answer that you need one and why.";
const cloudCommand = (c: string) =>
  /GOBLIN_(LOCAL_ONLY|KIND|CHAT|HELPER)\s*=|\bunset\s+GOBLIN_|\benv\s+(-i|-u)\b/.test(c) ||
  /(^|[;&|(`\n]|\b(then|do|else)\s)\s*(((\S*\/)?(env|sudo|nohup|exec|command|timeout|time|xargs|npx|setsid|nice)(\s+(-\S+|\d\S*|\w+=\S*))*|((\S*[\/\\])?goblin(\.exe)?\s+)?ssh(\s+-\S+(\s+\w+=\S+)?)*\s+[\w.@-]+|(\S*\/)?(ba|z)?sh\s+-\w*c|\w+=\S*)\s+["']?)*["']?([\w.~$\/\\{}:@-]*[\/\\])?(claude|codex)(\.exe|\.cmd)?(?=\s|$|["'`;&|)])/.test(c);

export const GoblinPlugin = async () => {
  if (!process.env.GOBLIN_KIND) return {};
  const bin = goblinBin();
  const assistant = new Set<string>(); // assistant message ids
  let lastText = "";
  let cut = ""; // why the last reply was broken off ("" = it ended normally)
  let state = "";

  const send = (name: string, extra: Record<string, unknown> = {}) => {
    try {
      const p = spawn(bin, ["hook", "claude"], { stdio: ["pipe", "ignore", "ignore"], windowsHide: true });
      p.on("error", () => {});
      p.stdin.on("error", () => {});
      p.stdin.end(JSON.stringify({ hook_event_name: name, goblin_ui: "kilo", ...extra }));
    } catch {
      // never break Kilo
    }
  };
  const to = (s: string, name: string, extra: Record<string, unknown> = {}) => {
    if (s === state && s !== "permission" && s !== "question") return;
    state = s;
    send(name, extra);
  };

  return {
    "tool.execute.before": async (_: any, { args }: any) => {
      if (helper && typeof args?.command === "string" && cloudCommand(args.command)) throw new Error(NO_CLOUD);
    },
    event: async ({ event }: any) => {
      try {
        const t: string = event?.type ?? "";
        const p = event?.properties ?? {};
        if (t === "message.updated" && p.info?.role === "assistant" && p.info?.id) {
          assistant.add(p.info.id);
          const e = p.info.error;
          if (e && e.name !== "MessageAbortedError") cut = String(e.data?.message ?? e.name ?? "error");
          else if (p.info.finish === "length") cut = "answer length used up before it was done";
          else if (p.info.finish) cut = "";
        } else if (t === "message.part.updated" && p.part?.type === "text" && assistant.has(p.part.messageID)) {
          if (String(p.part.text ?? "").trim()) lastText = p.part.text;
        } else if (t === "session.status" && p.status?.type === "busy") {
          if (state !== "working") lastText = "";
          to("working", "PreToolUse");
        } else if (t === "permission.asked" || t === "permission.updated") {
          const what = p.title ?? p.permission ?? p.type ?? "a tool";
          to("permission", "PermissionRequest", { tool_name: String(p.permission ?? p.type ?? "tool"), tool_input: { description: String(what) } });
        } else if (t === "question.asked") {
          // every question (Goblin 0.6.0: the app answers them all at once)
          const questions = (p.questions ?? []).map((q: any) => ({
            header: q.header ?? "",
            question: q.question ?? q.header ?? "",
            multiple: q.multiple === true,
            options: (q.options ?? []).map((o: any) => ({ label: o.label, description: o.description })),
          }));
          to("question", "PreToolUse", { tool_name: "AskUserQuestion", tool_input: { questions } });
        } else if (t === "permission.replied" || t === "question.replied") {
          state = "";
          to("working", "PostToolUse");
        } else if (t === "session.idle") {
          // goblin-agent looks for these words: a helper that was broken off is not done
          to("done", "Stop", { last_assistant_message: cut ? `STOPPED BY AN ERROR, not finished: ${cut}` : lastText || "Finished." });
          cut = "";
        }
      } catch {
        // ignore
      }
    },
  };
};
