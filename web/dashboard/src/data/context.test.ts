import { describe, expect, it } from "vitest";
import { applyContext } from "./http";
import type { ContextInfo, TranscriptItem } from "./model";

// Memory engine M1 (G-MEM-8): each turn's prompt structure shows as one
// row per run, updated in place; structure only, never content.
const info = (tokens: number, dropped = 0): ContextInfo => ({
  tiers: [
    { tier: 1, name: "rules", messages: 1, tokens: 100, why: "always included" },
    { tier: 2, name: "goal", messages: 1, tokens: 20, why: "always included" },
    { tier: 3, name: "ledger digest", messages: 1, tokens: 30, why: "always included" },
    { tier: 4, name: "recent turns", messages: 6, tokens: tokens - 150, why: "newest first, while they fit" },
    { tier: 5, name: "older turns", messages: 0, tokens: 0, dropped, why: dropped ? "left out under pressure, oldest first" : "none left out" },
  ],
  tokens,
  budget: 8000,
  pressure: tokens / 8000,
  ledger: { observed: 4 },
});

describe("applyContext", () => {
  it("adds one row per run and updates it with the latest turn", () => {
    const items: TranscriptItem[] = [];
    applyContext(items, { type: "context_compiled", run_id: "r1", turn: 1, context: info(1000) }, "ctx-1");
    applyContext(items, { type: "context_compiled", run_id: "r1", turn: 2, context: info(7000, 4) }, "ctx-2");
    expect(items).toHaveLength(1);
    const row = items[0];
    expect(row.kind).toBe("context");
    if (row.kind !== "context") return;
    expect(row.id).toBe("ctx-1");
    expect(row.turn).toBe(2);
    expect(row.info.tiers[4].dropped).toBe(4);
  });
  it("keeps separate rows for separate runs and ignores events without structure", () => {
    const items: TranscriptItem[] = [];
    applyContext(items, { type: "context_compiled", run_id: "r1", turn: 1, context: info(500) }, "a");
    applyContext(items, { type: "context_compiled", run_id: "r2", turn: 1, context: info(500) }, "b");
    applyContext(items, { type: "context_compiled", run_id: "r3", turn: 1 }, "c");
    expect(items.map((i) => i.id)).toEqual(["a", "b"]);
  });
});
