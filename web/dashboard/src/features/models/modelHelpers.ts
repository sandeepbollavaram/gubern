import type { Evidence, ModelFact } from "../../data/model";

// Pure helpers of the Models page (E5a stage 1).

/** A fact's value as people read it; "unknown" when nobody has said. */
export function factText(f: ModelFact, kind: "bool" | "tokens" | "ms" | "count"): string {
  if (f.evidence === "unknown" || f.value === null || f.value === undefined) return "unknown";
  switch (kind) {
    case "bool":
      return f.value ? "yes" : "no";
    case "tokens": {
      const n = Number(f.value);
      return n >= 1000 ? `${Math.round(n / 1000)}k tokens` : `${n} tokens`;
    }
    case "ms":
      return `${Number(f.value)} ms`;
    case "count":
      return String(f.value);
  }
}

/** Where the fact comes from, with its date, for a tooltip. */
export function factWhy(f: ModelFact): string {
  const what: Record<Evidence, string> = {
    declared: "Declared",
    probed: "Probed",
    measured: "Measured",
    unknown: "Nobody has reported this",
  };
  const parts = [what[f.evidence]];
  if (f.source) parts.push(`from ${f.source}`);
  if (f.at) parts.push(`on ${new Date(f.at).toLocaleString()}`);
  return parts.join(" ");
}

/** list with item i moved by delta (clamped), as a new array. */
export function move<T>(list: T[], i: number, delta: number): T[] {
  const j = Math.max(0, Math.min(list.length - 1, i + delta));
  if (i === j || i < 0 || i >= list.length) return list;
  const out = [...list];
  const [x] = out.splice(i, 1);
  out.splice(j, 0, x);
  return out;
}

/** Roles without empty lists (what is sent). */
export function cleanRoles(roles: Record<string, string[]>): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const [k, v] of Object.entries(roles)) if (v.length) out[k] = v;
  return out;
}
