import { describe, expect, it } from "vitest";
import { withheldNote } from "./http";

// Owner decision 2026-11-17: replayed events keep no observed content; the
// run view says so instead of showing an empty step.
describe("withheldNote", () => {
  it("names the size of withheld output", () => {
    expect(withheldNote({ type: "tool_end", withheld: [{ field: "output", bytes: 2048, sha256: "ab" }] }, "output")).toBe(
      "Output not kept after the run (2 KB); live viewers saw it.",
    );
    expect(withheldNote({ type: "tool_end", withheld: [{ field: "output", bytes: 12 }] }, "output")).toContain("12 bytes");
  });
  it("is silent for live events and other fields", () => {
    expect(withheldNote({ type: "tool_end", output: "hello" }, "output")).toBeUndefined();
    expect(withheldNote({ type: "browser_step", withheld: [{ field: "image", bytes: 9 }] }, "output")).toBeUndefined();
  });
});
