import { describe, expect, it } from "vitest";
import { treeLive, type RunNode } from "./runs";

const node = (status: string, children: RunNode[] = []): RunNode => ({
  id: status,
  session_id: "s",
  status,
  started_at: "2026-11-15T00:00:00Z",
  turns: 0,
  tokens: 0,
  steps: 0,
  approvals_requested: 0,
  children,
});

describe("run tree polling", () => {
  it("polls only while a run anywhere in the tree is still going", () => {
    expect(treeLive(node("done", [node("done"), node("failed")]))).toBe(false);
    expect(treeLive(node("done", [node("done", [node("waiting_approval")])]))).toBe(true);
    expect(treeLive(node("running"))).toBe(true);
  });
});
