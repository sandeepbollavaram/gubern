// Composer slash commands and @file attachments, the same as the phone's
// (mobile/lib/src/commands.dart): what's typed and what's sent must agree.

export interface SlashCommand {
  name: string;
  summary: string;
  /** "{}" is what follows the command; "{for}" becomes " for <that>" or "". */
  task: string;
  needsArg?: boolean;
}

export const SLASH_COMMANDS: SlashCommand[] = [
  {
    name: "fix",
    summary: "Find and fix a problem",
    task: "Find and fix this problem: {}. Make the smallest change that fixes it, run the relevant tests, and summarise what you changed and why.",
    needsArg: true,
  },
  {
    name: "test",
    summary: "Run the tests and fix failures",
    task: "Run the tests{for}. If any fail, find out why and fix them, then run them again until they pass. Summarise the results.",
  },
  {
    name: "review",
    summary: "Review the current changes",
    task: "Review the current code changes (git status and git diff){for}. Point out bugs, risks and missing tests, file by file, with line references. Do not change anything.",
  },
  {
    name: "commit",
    summary: "Commit the changes (never pushes)",
    task: "Look at git status and git diff, stage the changes that belong together, and commit them with a clear message{for}. Do not push.",
  },
  {
    name: "explain",
    summary: "Explain how some code works",
    task: "Read the relevant code and explain {}: how it works, where it lives, and anything surprising. Do not change anything.",
    needsArg: true,
  },
  {
    name: "plan",
    summary: "Plan a change before making it",
    task: "Make a step-by-step plan for: {}. Read the code you need first; list the files to change and the tests to add. Do not change anything yet.",
    needsArg: true,
  },
];

/** Commands matching what's typed so far; none once a space follows. */
export function commandSuggestions(text: string): SlashCommand[] {
  if (!text.startsWith("/") || /\s/.test(text)) return [];
  const q = text.slice(1).toLowerCase();
  return SLASH_COMMANDS.filter((c) => c.name.startsWith(q));
}

/** "/fix the bug" → an Agent-mode task; undefined when sent as typed. */
export function expandCommand(text: string): { mode: "agent"; text: string } | undefined {
  const t = text.trim();
  if (!t.startsWith("/")) return undefined;
  const m = /^\/(\S+)\s*([\s\S]*)$/.exec(t);
  if (!m) return undefined;
  const c = SLASH_COMMANDS.find((x) => x.name === m[1].toLowerCase());
  const arg = m[2].trim();
  if (!c || (c.needsArg && !arg)) return undefined;
  return { mode: "agent", text: c.task.replaceAll("{}", arg).replaceAll("{for}", arg ? ` for ${arg}` : "") };
}

export interface AttachedFile {
  path: string;
  name: string;
  content: string;
}

export const MAX_ATTACHMENT_BYTES = 64 * 1024;
const MARKER = "\n\n--- Attached file: ";

/** body with each attachment appended as a fenced block the agent reads. */
export function withAttachments(body: string, files: AttachedFile[]): string {
  let out = body;
  for (const f of files) {
    const fence = f.content.includes("```") ? "````" : "```";
    out += `${MARKER}${f.path} ---\n${fence}\n${f.content}${f.content.endsWith("\n") ? "" : "\n"}${fence}`;
  }
  return out;
}

/** What the person wrote, and the names of the files attached to it. */
export function splitAttachments(text: string): { body: string; files: string[] } {
  const at = text.indexOf(MARKER);
  if (at < 0) return { body: text, files: [] };
  const files: string[] = [];
  let i = at;
  while (i >= 0) {
    const start = i + MARKER.length;
    const end = text.indexOf(" ---\n", start);
    if (end < 0) break;
    files.push(text.slice(start, end).split(/[\\/]/).pop() ?? "");
    i = text.indexOf(MARKER, end);
  }
  return { body: text.slice(0, at), files };
}
