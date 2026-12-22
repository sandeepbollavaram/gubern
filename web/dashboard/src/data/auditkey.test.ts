import { afterEach, describe, expect, it, vi } from "vitest";
import { proposeRotation, stepUp } from "./auditkey";

afterEach(() => vi.unstubAllGlobals());

function serve(status: number, body: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

describe("audit-key rotation", () => {
  it("asks for a step-up when the server wants one", async () => {
    serve(403, { error: "confirm it's you", reason: "step-up-required" });
    const r = await proposeRotation("yearly rotation of the key");
    expect(r).toMatchObject({ ok: false, reason: "step-up-required" });
  });

  it("sends the typed key only in the step-up request's header", async () => {
    const calls = serve(200, { fresh_until: "2026-11-15T03:00:00Z" });
    expect(await stepUp("  secret-key ")).toEqual({ ok: true });
    const h = new Headers(calls[0].init.headers);
    expect(h.get("Authorization")).toBe("Bearer secret-key");
    expect(h.get("X-Gubern-Request")).toBe("1");
    expect(String(calls[0].init.body)).not.toContain("secret-key");
  });

  it("a wrong key is an error, not a sign-out", async () => {
    serve(401, { error: "authentication required" });
    expect(await stepUp("wrong")).toEqual({ ok: false, message: "That key wasn't accepted." });
  });
});
