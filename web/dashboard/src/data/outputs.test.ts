import { describe, expect, it } from "vitest";
import { outputsFromWire } from "./http";

describe("outputsFromWire", () => {
  it("uses the time the server recorded for each Forge job", () => {
    const out = outputsFromWire(
      [{ id: "j1", message: "build the app", state: "done", session_id: "s1", created_at: "2026-11-01T10:00:00Z", updated_at: "2026-11-01T10:05:00Z" }],
      [],
    );
    expect(out).toHaveLength(1);
    expect(out[0].at).toBe(Date.parse("2026-11-01T10:05:00Z"));
    expect(out[0].sessionId).toBe("s1");
  });

  it("falls back to created_at, and never invents a time", () => {
    const before = Date.now();
    const out = outputsFromWire(
      [
        { id: "j1", message: "a", state: "running", created_at: "2026-10-01T00:00:00Z" },
        { id: "j2", message: "b", state: "queued" }, // no time at all
      ],
      [],
    );
    expect(out.map((o) => o.id)).toEqual(["job:j1"]);
    expect(out[0].at).toBe(Date.parse("2026-10-01T00:00:00Z"));
    for (const o of out) expect(o.at).toBeLessThan(before);
  });

  it("merges reports and builds newest first", () => {
    const out = outputsFromWire(
      [{ id: "j1", message: "older build", state: "done", updated_at: "2026-11-01T00:00:00Z" }],
      [{ title: "newer report", file_path: "r.md", saved_at: "2026-11-02T00:00:00Z" }],
    );
    expect(out.map((o) => o.id)).toEqual(["report:r.md", "job:j1"]);
  });
});
