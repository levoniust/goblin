/**
 * Goblin extension for the Pi coding agent (https://pi.dev): tells Goblin what the chat is doing, so Switchboard shows
 * it as working / done and the phone gets an alert when Pi finishes.
 *
 * It sends Claude Code-shaped hook events to `goblin hook claude` (one mapping for both harnesses). It blocks nothing
 * (except paid agents in a helper), never prints and ignores every error; outside a Goblin chat (no GOBLIN_KIND) it does nothing.
 *
 * Install: copy to ~/.pi/agent/extensions/goblin.ts (Windows: %USERPROFILE%\.pi\agent\extensions\, or the folder in
 * PI_CODING_AGENT_DIR). The goblin program is found as GOBLIN_BIN, else C:\AI\goblin\goblin.exe on Windows, else
 * `goblin` on the PATH.
 */
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";

function textOf(message: any): string {
  const c = message?.content;
  if (typeof c === "string") return c;
  if (!Array.isArray(c)) return "";
  return c.filter((b: any) => b?.type === "text").map((b: any) => b.text ?? "").join("\n").trim();
}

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

export default function (pi: any) {
  if (!process.env.GOBLIN_KIND) return; // not a Goblin chat
  const bin = goblinBin();
  let lastText = "";
  let failed = ""; // the model server's error that ended the last reply ("" = it ended normally)

  const send = (name: string, extra: Record<string, unknown> = {}) => {
    try {
      const p = spawn(bin, ["hook", "claude"], { stdio: ["pipe", "ignore", "ignore"], windowsHide: true });
      p.on("error", () => {});
      p.stdin.on("error", () => {});
      p.stdin.end(JSON.stringify({ hook_event_name: name, goblin_ui: "pi", ...extra }));
    } catch {
      // never break Pi
    }
  };

  pi.on("tool_call", async (event: any) => {
    const c = event?.input?.command;
    if (helper && typeof c === "string" && cloudCommand(c)) return { block: true, reason: NO_CLOUD };
  });
  pi.on("before_agent_start", async (event: any) => {
    if (event?.messageType !== "user") return;
    lastText = failed = "";
    send("UserPromptSubmit", { prompt: String(event.prompt ?? "") });
  });
  // Pi has no approval system of its own: any dialog an extension opens (permission gate, question) is a prompt
  pi.on("ui_prompt_start", async (event: any) => {
    const title = String(event?.title ?? "");
    if (event?.kind === "confirm") send("PermissionRequest", { tool_name: "Pi", tool_input: { description: title } });
    else send("PreToolUse", { tool_name: "AskUserQuestion", tool_input: { questions: [{ question: title, options: [] }] } });
  });
  pi.on("ui_prompt_end", async () => send("PostToolUse", {}));
  pi.on("tool_execution_start", async (event: any) => {
    if (!event?.parentToolCallId) send("PreToolUse", { tool_name: event?.toolName });
  });
  pi.on("message_end", async (event: any) => {
    if (event?.message?.role !== "assistant") return;
    const t = textOf(event.message);
    if (t) lastText = t;
    failed = event.message.stopReason === "error" ? String(event.message.errorMessage || "no reason given")
      : event.message.stopReason === "length" ? "answer length used up before it was done" : "";
  });
  // agent_settled = Pi will not continue on its own (agent_end can be followed by retries / queued messages)
  pi.on("agent_settled", async (event: any) => {
    if (event?.aborted) send("Notification", { message: "Stopped: waiting for your input" });
    else if (failed) send("Stop", { last_assistant_message: `STOPPED BY AN ERROR, not finished: ${failed}` }); // goblin-agent looks for these words
    else send("Stop", { last_assistant_message: lastText || "Finished." });
  });
  pi.on("session_shutdown", async (event: any) => {
    if (event?.reason === "quit") send("SessionEnd");
  });
}
