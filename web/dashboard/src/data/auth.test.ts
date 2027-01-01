import { afterEach, describe, expect, it, vi } from "vitest";
import { apiJSON, authFetch, HttpError } from "./auth";

// The server refuses a write made with the session cookie unless it carries
// X-Gubern-Request (403 cross-site-request). The legacy dashboard pages lost
// their writes that way after the cookie sign-in; every request now goes
// through authFetch, and these tests pin what it sends.

type Call = { url: string; init: RequestInit };

function recordFetch(status = 200, body: unknown = {}): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("authFetch", () => {
  it("sends the request guard and the session cookie on writes", async () => {
    const calls = recordFetch();
    for (const [method, path] of [
      ["POST", "/api/audit/verify"],
      ["POST", "/api/namespaces"],
      ["DELETE", "/api/namespaces/ns-1"],
      ["POST", "/internal/reload"],
      ["POST", "/internal/shutdown"],
    ] as const) {
      await authFetch(path, { method });
    }
    expect(calls).toHaveLength(5);
    for (const c of calls) {
      const h = new Headers(c.init.headers);
      expect(h.get("X-Gubern-Request"), c.url).toBe("1");
      expect(c.init.credentials, c.url).toBe("same-origin");
    }
  });

  it("keeps the caller's headers and only defaults Accept", async () => {
    const calls = recordFetch();
    await authFetch("/api/namespaces", { method: "POST", headers: { "Content-Type": "application/json" } });
    await authFetch("/metrics", { headers: { Accept: "text/plain" } });
    expect(new Headers(calls[0].init.headers).get("Content-Type")).toBe("application/json");
    expect(new Headers(calls[0].init.headers).get("Accept")).toBe("application/json");
    expect(new Headers(calls[1].init.headers).get("Accept")).toBe("text/plain");
  });
});

describe("apiJSON", () => {
  it("turns a refusal into an HttpError with the server's reason", async () => {
    recordFetch(403, { error: "forbidden", reason: "cross-site-request" });
    const err = await apiJSON("/api/audit/verify", { method: "POST" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(HttpError);
    expect((err as HttpError).status).toBe(403);
    expect((err as HttpError).reason).toBe("cross-site-request");
  });
});
