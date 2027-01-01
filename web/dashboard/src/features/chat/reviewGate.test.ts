import { describe, expect, it } from "vitest";
import { reviewGate, SUMMARY_TARGET_CHARS } from "./reviewGate";

describe("reviewGate (R15)", () => {
  it("lets a single-file change be approved from the summary", () => {
    const g = reviewGate({ reviewRequired: undefined, command: "go test ./..." }, false);
    expect(g.needsReview).toBe(false);
    expect(g.approveEnabled).toBe(true);
  });
  it("holds Approve until Review is opened for several files or a grant", () => {
    for (const r of ["changes-several-files", "asks-for-grant"]) {
      const closed = reviewGate({ reviewRequired: [r] }, false);
      expect(closed.needsReview).toBe(true);
      expect(closed.approveEnabled).toBe(false);
      expect(reviewGate({ reviewRequired: [r] }, true).approveEnabled).toBe(true);
    }
  });
  it("holds Approve when the command is truncated on the summary", () => {
    const g = reviewGate({ command: "x".repeat(SUMMARY_TARGET_CHARS + 1) }, false);
    expect(g.reasons).toContain("truncated");
    expect(g.approveEnabled).toBe(false);
  });
  it("explains why in plain words", () => {
    expect(reviewGate({ reviewRequired: ["asks-for-grant"] }, false).why).toBe("it asks for a grant");
  });
});
