import type { Diagnostic } from "../../data/model";

// Pure helpers of the Studio page (E12 stage 1), kept apart so they're tested
// without a browser.

const TEXT = new Set([
  "txt", "md", "json", "yaml", "yml", "toml", "cue", "go", "mod", "sum", "ts", "tsx", "js", "jsx", "mjs", "cjs", "py", "dart", "rs", "java", "kt",
  "c", "h", "cpp", "hpp", "cs", "sh", "ps1", "bat", "ini", "cfg", "conf", "log", "csv", "xml", "html", "css", "scss", "sql", "env", "gitignore",
  "dockerfile", "makefile", "lock", "proto", "graphql", "vue", "svelte",
]);

/** The largest file the editor opens. */
export const MAX_EDIT = 1 << 20;

/** Whether the editor opens a file of this name as text. */
export function isTextFile(name: string): boolean {
  const lower = name.toLowerCase();
  const dot = lower.lastIndexOf(".");
  if (dot <= 0) return true; // README, Makefile, .env-like names without an extension
  return TEXT.has(lower.slice(dot + 1));
}

const norm = (p: string) => p.replace(/\\/g, "/").replace(/\/+$/, "");

/**
 * path relative to root, with forward slashes; undefined when path isn't
 * inside root (the Studio never sends such a path to the workspace APIs).
 */
export function relativeTo(root: string, path: string): string | undefined {
  const r = norm(root);
  const p = norm(path);
  const caseless = /^[A-Za-z]:/.test(r); // Windows paths compare without case
  const eq = (a: string, b: string) => (caseless ? a.toLowerCase() === b.toLowerCase() : a === b);
  if (eq(p, r)) return "";
  const head = p.slice(0, r.length + 1);
  if (!eq(head, r + "/")) return undefined;
  const rel = p.slice(r.length + 1);
  return rel.split("/").some((s) => s === "..") ? undefined : rel;
}

/** The character offset where 1-based line starts in text (clamped). */
export function offsetOfLine(text: string, line: number): number {
  let off = 0;
  for (let l = 1; l < line; l++) {
    const nl = text.indexOf("\n", off);
    if (nl < 0) return text.length;
    off = nl + 1;
  }
  return off;
}

/**
 * The 1-based line and column of a character offset (UTF-16, as the editor
 * counts and as language servers expect by default).
 */
export function positionAt(text: string, offset: number): { line: number; col: number } {
  const upTo = text.slice(0, Math.max(0, Math.min(offset, text.length)));
  const lines = upTo.split("\n");
  return { line: lines.length, col: lines[lines.length - 1].length + 1 };
}

const RANK: Record<string, number> = { error: 0, warning: 1, info: 2, hint: 3 };

/** Errors first, then by line. */
export function sortDiagnostics(items: Diagnostic[]): Diagnostic[] {
  return [...items].sort((a, b) => (RANK[a.severity] ?? 4) - (RANK[b.severity] ?? 4) || a.line - b.line || a.col - b.col);
}

/** "2 errors, 1 warning", or "No problems". */
export function summarize(items: Diagnostic[]): string {
  const n = (sev: string) => items.filter((d) => d.severity === sev).length;
  const parts: string[] = [];
  const e = n("error");
  const w = n("warning");
  const other = items.length - e - w;
  if (e) parts.push(`${e} error${e === 1 ? "" : "s"}`);
  if (w) parts.push(`${w} warning${w === 1 ? "" : "s"}`);
  if (other) parts.push(`${other} note${other === 1 ? "" : "s"}`);
  return parts.length ? parts.join(", ") : "No problems";
}
