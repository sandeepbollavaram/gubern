import { afterEach, describe, expect, it, vi } from "vitest";
import { browserSession, browserView, pendingBrowserApprovals, previewFor, type BrowserStep } from "./browser";

afterEach(() => vi.unstubAllGlobals());

function serve(status: number, body: unknown, type = "application/json") {
  vi.stubGlobal("fetch", async () =>
    new Response(type === "application/json" ? JSON.stringify(body) : (body as BodyInit), { status, headers: { "Content-Type": type } }),
  );
}

const step = (result: string, actionId: string, extra: Partial<BrowserStep["browser"]> = {}): BrowserStep => ({
  browser: { session: "bs_1", action: "click", result, action_id: actionId, ...extra },
});

describe("browser workspace data", () => {
  it("pairs a pending approval with the preview of exactly its action", async () => {
    serve(200, {
      approvals: [
        { id: "ap-1", tool: "browser_click", preview: "Browser session: bs_1\nAction ID: ba_abc123" },
        { id: "ap-2", tool: "write_file", preview: "Action ID: ba_other" },
      ],
    });
    const pending = await pendingBrowserApprovals();
    expect(pending).toEqual([{ id: "ap-1", tool: "browser_click", actionId: "ba_abc123" }]);
    const steps = [step("previewed", "ba_zzz"), step("previewed", "ba_abc123", { approval: "pending" }), step("executed", "ba_zzz")];
    expect(previewFor(steps, "ba_abc123")?.browser.action_id).toBe("ba_abc123");
    expect(previewFor(steps, "ba_missing")).toBeUndefined();
    expect(previewFor(steps, undefined)).toBeUndefined();
  });

  it("a session that ended (or someone else's) reads as gone", async () => {
    serve(404, { error: "no such browser session", reason: "no-session" });
    expect(await browserSession("bs_x")).toBe("gone");
    serve(410, { error: "ended", reason: "session-ended" });
    expect(await browserSession("bs_x")).toBe("gone");
  });

  it("the view is shown only when the server sent a JPEG", async () => {
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: () => "blob:x", revokeObjectURL: () => {} }));
    serve(200, new Uint8Array([0xff, 0xd8, 0xff]), "image/jpeg");
    expect(await browserView("bs_1")).toBe("blob:x");
    serve(410, { error: "ended" });
    expect(await browserView("bs_1")).toBeNull();
    serve(200, "<html>", "text/html");
    expect(await browserView("bs_1")).toBeNull();
  });
});
