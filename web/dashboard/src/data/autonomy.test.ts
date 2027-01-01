import { afterEach, describe, expect, it, vi } from "vitest";
import { createGrant, getAutonomy, reviewGrant, setLevel } from "./autonomy";

// Q-4: the card shows what the server computed and asks the server for
// every change; raising needs a confirmation the server checks.

function serve(status: number, body: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  });
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

const draft = {
  level: "L3" as const,
  session_id: "s1",
  task: "fix the build",
  operations: ["write_file"],
  commands: [],
  network: "off" as const,
  token_budget: 50000,
  max_steps: 10,
  max_depth: 0,
  max_fanout: 0,
  minutes: 30,
};

describe("autonomy", () => {
  it("asks the server for the level and a preview of a raise", async () => {
    const calls = serve(200, { level: "L1", capabilities: { free: ["read_file"], approval: [], prohibited: [], notes: [] } });
    await getAutonomy("s1", { preview: "L2" });
    expect(calls[0].url).toBe("/api/autonomy?session_id=s1&preview_level=L2");
  });

  it("reports a raise the server wants confirmed", async () => {
    serve(409, { error: "raising the level needs confirm: true", reason: "confirm-raise" });
    expect(await setLevel("s1", "L2", false)).toEqual({ ok: false, needsConfirm: true, message: "raising the level needs confirm: true" });
  });

  it("reviews an envelope without creating it, then creates it confirmed", async () => {
    const calls = serve(200, { grant: { id: "g-1" }, capabilities: { free: [], approval: [], prohibited: [], notes: [] } });
    await reviewGrant(draft);
    await createGrant(draft);
    expect(JSON.parse(String(calls[0].init.body)).dry_run).toBe(true);
    expect(JSON.parse(String(calls[0].init.body)).confirm).toBeUndefined();
    expect(JSON.parse(String(calls[1].init.body)).confirm).toBe(true);
  });

  it("explains a refusal for a device", async () => {
    serve(403, { error: "forbidden", reason: "grant-at-the-pc-only" });
    const r = await createGrant(draft);
    expect(r.ok).toBe(false);
  });
});
