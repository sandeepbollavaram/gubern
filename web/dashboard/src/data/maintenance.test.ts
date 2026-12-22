import { afterEach, describe, expect, it, vi } from "vitest";
import { activeConfig, proposeConfig } from "./maintenance";

// D18 maintenance path: the dashboard reads the active config and proposes
// a change; the server's refusals (invalid, not allowed) are shown, never
// treated as applied.

function serve(status: number, body: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("config maintenance", () => {
  it("reads the active configuration and its hash", async () => {
    serve(200, { text: "cluster: {}", sha256: "ab".repeat(32) });
    const c = await activeConfig();
    expect(c.text).toBe("cluster: {}");
    expect(c.sha256).toHaveLength(64);
  });

  it("proposes the whole new text and returns the approval to decide", async () => {
    const calls = serve(202, { approval_id: "ap-1", session_id: "maintenance-x" });
    const r = await proposeConfig("cluster: { name: \"two\" }");
    expect(r).toEqual({ ok: true, approvalId: "ap-1" });
    expect(calls[0].url).toBe("/api/maintenance/config");
    expect(calls[0].init.method).toBe("POST");
    expect(JSON.parse(String(calls[0].init.body))).toEqual({ text: "cluster: { name: \"two\" }" });
  });

  it("shows the server's validation error instead of applying", async () => {
    serve(422, { error: "maintenance: the proposed configuration is not valid: line 1", reason: "config-rejected" });
    const r = await proposeConfig("bad");
    expect(r).toEqual({ ok: false, message: "maintenance: the proposed configuration is not valid: line 1" });
  });

  it("explains a refusal for a device or a non-person", async () => {
    serve(403, { error: "forbidden", reason: "maintenance-needs-a-person" });
    const r = await proposeConfig("x");
    expect(r.ok).toBe(false);
  });
});
