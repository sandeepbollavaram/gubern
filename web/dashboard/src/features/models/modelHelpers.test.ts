import { describe, expect, it } from "vitest";
import { cleanRoles, factText, factWhy, move } from "./modelHelpers";

describe("model facts", () => {
  it("never shows a value nobody reported", () => {
    expect(factText({ value: true, evidence: "unknown" }, "bool")).toBe("unknown");
    expect(factText({ value: null, evidence: "probed" }, "tokens")).toBe("unknown");
  });
  it("formats known values", () => {
    expect(factText({ value: false, evidence: "probed" }, "bool")).toBe("no");
    expect(factText({ value: 32768, evidence: "probed" }, "tokens")).toBe("33k tokens");
    expect(factText({ value: 840, evidence: "measured" }, "ms")).toBe("840 ms");
  });
  it("says where a fact comes from", () => {
    expect(factWhy({ value: true, evidence: "declared", source: "the claude adapter" })).toBe("Declared from the claude adapter");
    expect(factWhy({ value: null, evidence: "unknown" })).toBe("Nobody has reported this");
    expect(factWhy({ value: 1, evidence: "measured", at: "2026-11-17T08:00:00Z" })).toMatch(/^Measured on /);
  });
});

describe("roles", () => {
  it("moves within bounds", () => {
    expect(move(["a", "b", "c"], 2, -1)).toEqual(["a", "c", "b"]);
    expect(move(["a", "b"], 0, -1)).toEqual(["a", "b"]);
    expect(move(["a", "b"], 1, 5)).toEqual(["a", "b"]);
  });
  it("drops empty roles", () => {
    expect(cleanRoles({ default: [], code: ["ollama/x"] })).toEqual({ code: ["ollama/x"] });
  });
});
