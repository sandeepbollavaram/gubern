import { afterEach, describe, expect, it, vi } from "vitest";
import { proposeRotation } from "./auditkey";
import { isLoopbackConfirmURL, startEnrollment, waitForPresence } from "./presence";

afterEach(() => vi.unstubAllGlobals());

function serveSeq(responses: { status: number; body: unknown }[]) {
  const calls: { url: string; init: RequestInit }[] = [];
  let i = 0;
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    const r = responses[Math.min(i++, responses.length - 1)];
    return new Response(JSON.stringify(r.body), { status: r.status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

const good = "http://localhost:9091/confirm#AbCdEfGhIjKlMnOpQrStUvWx";

describe("at-PC confirmation", () => {
  it("only the loopback confirmation page is ever opened", () => {
    expect(isLoopbackConfirmURL(good)).toBe(true);
    for (const bad of [
      "https://localhost:9091/confirm#AbCdEfGhIjKl",
      "http://evil.example/confirm#AbCdEfGhIjKl",
      "http://127.0.0.1:9091/confirm#AbCdEfGhIjKl",
      "http://localhost:9091/confirm?id=AbCdEfGhIjKl",
      "http://localhost:9091/other#AbCdEfGhIjKl",
      "http://localhost:9091/confirm#<script>",
      "javascript:alert(1)",
    ]) {
      expect(isLoopbackConfirmURL(bad)).toBe(false);
    }
  });

  it("a presence-required refusal becomes a confirmation to open; the retry sends its ID", async () => {
    const calls = serveSeq([
      { status: 403, body: { reason: "presence-required", presence_id: "AbCdEfGhIjKlMnOpQrStUvWx", action_hash: "ab12", confirm_url: good, expires: "2026-11-15T12:05:00Z" } },
      { status: 202, body: { approval_id: "ap-9" } },
    ]);
    const r = await proposeRotation("yearly rotation of the key");
    expect(r).toMatchObject({ ok: false, reason: "presence-required", presence: { id: "AbCdEfGhIjKlMnOpQrStUvWx", confirmUrl: good } });
    expect(await proposeRotation("yearly rotation of the key", "AbCdEfGhIjKlMnOpQrStUvWx")).toEqual({ ok: true, approvalId: "ap-9" });
    expect(JSON.parse(String(calls[1].init.body))).toEqual({ reason: "yearly rotation of the key", presence_id: "AbCdEfGhIjKlMnOpQrStUvWx" });
  });

  it("a refusal pointing anywhere but the loopback page isn't followed", async () => {
    serveSeq([{ status: 403, body: { reason: "presence-required", presence_id: "AbCdEfGhIjKlMnOpQrStUvWx", confirm_url: "http://evil.example/confirm#AbCdEfGhIjKl" } }]);
    const r = await proposeRotation("yearly rotation of the key");
    expect(r).toMatchObject({ ok: false, reason: "rejected" });
  });

  it("enrollment refuses an unexpected confirmation page", async () => {
    serveSeq([{ status: 202, body: { presence_id: "x", action_hash: "h", confirm_url: "http://evil.example/confirm#AbCdEfGhIjKl", expires: "" } }]);
    await expect(startEnrollment("laptop", "setup")).rejects.toThrow();
  });

  it("waits until the server reports the confirmation", async () => {
    serveSeq([
      { status: 200, body: { status: "pending" } },
      { status: 200, body: { status: "verified" } },
    ]);
    const ctl = new AbortController();
    expect(await waitForPresence("AbCdEfGhIjKl", ctl.signal, 1)).toBe("verified");
  });

  it("an expired request ends the wait", async () => {
    serveSeq([{ status: 404, body: { error: "expired" } }]);
    expect(await waitForPresence("AbCdEfGhIjKl", new AbortController().signal, 1)).toBe("gone");
  });
});
