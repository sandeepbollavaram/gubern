import { afterEach, describe, expect, it, vi } from "vitest";
import { httpClient } from "./http";

// The Devices page (R2) shows only what the server reports: the machine and
// its TLS listener from /api/status, the devices list, and a pairing link that
// carries the TLS address and fingerprint (or the server's warning).

type Call = { url: string; init: RequestInit };

function serve(routes: Record<string, unknown>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    const body = routes[url.split("?")[0]];
    return new Response(JSON.stringify(body ?? {}), { status: body ? 200 : 404, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("remoteAccess", () => {
  it("reports the TLS listener and fingerprint the server reports", async () => {
    serve({ "/api/status": { machine: { name: "laptop", tls: { listen: "0.0.0.0:9443", fingerprint: "ab".repeat(32), not_after: "2028-11-14T00:00:00Z" } } } });
    const r = await httpClient.remoteAccess();
    expect(r.machineName).toBe("laptop");
    expect(r.tls?.listen).toBe("0.0.0.0:9443");
    expect(r.tls?.fingerprint).toHaveLength(64);
    expect(r.tls?.notAfter).toBe(Date.parse("2028-11-14T00:00:00Z"));
  });

  it("reports no listener when the server has none (never a made-up one)", async () => {
    serve({ "/api/status": { machine: { name: "laptop" } } });
    const r = await httpClient.remoteAccess();
    expect(r.tls).toBeUndefined();
  });
});

describe("devices", () => {
  it("maps the server's devices, keeping revoked ones marked", async () => {
    serve({
      "/api/devices": {
        devices: [
          { id: "d1", label: "Phone", principal_id: "owner", created_at: "2026-11-01T00:00:00Z", last_seen_at: "2026-11-13T00:00:00Z" },
          { id: "d2", label: "Old", principal_id: "owner", created_at: "2026-10-01T00:00:00Z", revoked_at: "2026-10-20T00:00:00Z" },
        ],
      },
    });
    const ds = await httpClient.devices();
    expect(ds.map((d) => [d.id, !!d.revokedAt])).toEqual([
      ["d1", false],
      ["d2", true],
    ]);
    expect(ds[0].lastSeenAt).toBe(Date.parse("2026-11-13T00:00:00Z"));
    expect(ds[1].lastSeenAt).toBeUndefined();
  });
});

describe("createDevicePairing", () => {
  it("asks for a device pairing with the guard and returns the server's link", async () => {
    const calls = serve({
      "/api/pairing": {
        qr: "gubern://pair?v=1&u=https%3A%2F%2F192.168.1.20%3A9443&c=ABC&fp=" + "cd".repeat(32),
        code: "ABC",
        server_url: "https://192.168.1.20:9443",
        fingerprint: "cd".repeat(32),
        expires_at: "2026-11-14T00:10:00Z",
      },
    });
    const p = await httpClient.createDevicePairing("My phone");
    expect(calls[0].init.method).toBe("POST");
    expect(new Headers(calls[0].init.headers).get("X-Gubern-Request")).toBe("1");
    expect(JSON.parse(String(calls[0].init.body))).toEqual({ purpose: "device", label: "My phone" });
    expect(p.serverUrl).toBe("https://192.168.1.20:9443");
    expect(p.fingerprint).toHaveLength(64);
    expect(p.warning).toBeUndefined();
  });
});
