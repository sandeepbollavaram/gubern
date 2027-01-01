import { describe, expect, it } from "vitest";
import { auditQuery, verifyMessage } from "./audit";

describe("verifyMessage", () => {
  it("reports a verified chain", () => {
    expect(verifyMessage(200, { valid: true })).toBe("Audit chain verified.");
  });

  it("repeats the server's reason for a chain that does not verify, without calling it tampering", () => {
    const msg = verifyMessage(200, {
      valid: false,
      error: "audit: chain broken at entry 1: hash mismatch — the log was written with a different key, or entry 1 was modified",
    });
    expect(msg.startsWith("Not verified: ")).toBe(true);
    expect(msg).toContain("written with a different key");
    expect(msg).not.toMatch(/FAILED|tamper/i);
  });

  it("reports a refused request as a failed request, not as a verdict on the chain", () => {
    const msg = verifyMessage(403, { error: "forbidden" });
    expect(msg).toBe("Couldn't run verification (403: forbidden).");
    expect(msg).not.toMatch(/verified|integrity/i);
    expect(verifyMessage(502, null)).toBe("Couldn't run verification (502).");
  });
});

describe("auditQuery", () => {
  it("passes only the filters that are set", () => {
    expect(auditQuery({ actor: "", action: "", since: "" })).toBe("/api/audit?limit=100");
    const q = new URL(auditQuery({ actor: " cli ", action: "secret.set", since: "" }), "http://x");
    expect(q.searchParams.get("actor")).toBe("cli");
    expect(q.searchParams.get("action")).toBe("secret.set");
    expect(q.searchParams.has("since")).toBe(false);
  });

  it("sends the date as an RFC 3339 instant the server can parse", () => {
    const q = new URL(auditQuery({ actor: "", action: "", since: "2026-11-01" }), "http://x");
    const since = q.searchParams.get("since") ?? "";
    expect(Number.isNaN(Date.parse(since))).toBe(false);
    expect(since).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z$/);
  });
});
