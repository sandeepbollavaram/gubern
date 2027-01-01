import { afterEach, describe, expect, it, vi } from "vitest";
import { httpClient } from "./http";

// The emergency stop (D12, D42; R3 G-17): the dashboard shows only what the
// server reports, and the stop and release calls go to the server's routes.

type Call = { url: string; init: RequestInit };

function serve(status: number, body: unknown): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("emergencyStop", () => {
  it("reports a stop in force with who, why and when", async () => {
    serve(200, { stopped: true, by: "owner", reason: "runaway", at: "2026-11-14T10:00:00Z" });
    const s = await httpClient.emergencyStop();
    expect(s).toEqual({ available: true, stopped: true, by: "owner", reason: "runaway", at: Date.parse("2026-11-14T10:00:00Z") });
  });

  it("treats Go's zero time as no time", async () => {
    serve(200, { stopped: false, at: "0001-01-01T00:00:00Z" });
    const s = await httpClient.emergencyStop();
    expect(s.stopped).toBe(false);
    expect(s.at).toBeUndefined();
  });

  it("is unavailable, not stopped, on a server without agents", async () => {
    serve(503, { error: "the emergency stop needs the agent runtime" });
    expect(await httpClient.emergencyStop()).toEqual({ available: false, stopped: false });
  });

  it("stops with the reason given and reports what it did", async () => {
    const calls = serve(200, { state: { stopped: true, by: "owner" }, runs_cancelled: 2, approvals_rejected: 1 });
    const r = await httpClient.stopAllAgents("runaway");
    expect(calls[0].url).toBe("/api/emergency-stop");
    expect(calls[0].init.method).toBe("POST");
    expect(JSON.parse(String(calls[0].init.body))).toEqual({ reason: "runaway" });
    expect(r.runsCancelled).toBe(2);
    expect(r.approvalsRejected).toBe(1);
    expect(r.state.stopped).toBe(true);
  });

  it("surfaces the server's refusal to release (only a person at the PC)", async () => {
    serve(403, { error: "forbidden", reason: "release-at-the-pc-only" });
    const err = await httpClient.releaseEmergencyStop().catch((e: unknown) => e);
    expect((err as { status?: number }).status).toBe(403);
  });
});

describe("human-required approvals", () => {
  it("carries the server's human_required flag (G-18: auto-approve can't answer)", async () => {
    for (const [id, flag] of [["a1", true], ["a2", undefined]] as const) {
      serve(200, { id, session_id: "s", tool: "write_file", risk: "HIGH RISK", description: "d", action_hash: "h", status: "pending", expires_at: "2026-11-14T10:00:00Z", human_required: flag });
      expect(httpClient.approval(id)).toBeUndefined(); // fetched in the background
      await new Promise((r) => setTimeout(r, 20));
      expect(httpClient.approval(id)?.humanRequired).toBe(flag);
    }
  });
});
