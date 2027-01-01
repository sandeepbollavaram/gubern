// At-PC confirmation with Windows Hello (WebAuthn): the server's
// /api/presence routes. The ceremony itself never runs in the dashboard: it
// runs on the dedicated loopback page (confirm_url, http://localhost:<port>),
// which the person opens with a click. The dashboard only asks for a request,
// waits for it to be confirmed, and then repeats the operation with its ID.
import { apiJSON, HttpError } from "./auth";

export interface PresenceCredential {
  id: string;
  label: string;
  aaguid: string;
  attachment: string;
  backup_eligible: boolean;
  enrolled_at: string;
  enrolled_by: string;
  last_used_at?: string;
  revoked_at?: string;
  revoked_why?: string;
}

export interface PresenceInfo {
  enabled: boolean;
  origin?: string;
  credentials?: PresenceCredential[];
  assurance?: string;
}

/** A confirmation the server is waiting for. */
export interface PresenceRequest {
  id: string;
  hash: string;
  confirmUrl: string;
  expires: string;
}

export async function presenceInfo(): Promise<PresenceInfo> {
  return apiJSON<PresenceInfo>("/api/presence");
}

/** The confirmation carried by a presence-required refusal, if any. The
 *  confirm URL must be this server's loopback page; anything else is
 *  ignored rather than opened. */
export function presenceFromError(e: unknown): PresenceRequest | null {
  if (!(e instanceof HttpError) || e.reason !== "presence-required" || !e.body) return null;
  const b = e.body;
  const id = typeof b.presence_id === "string" ? b.presence_id : "";
  const url = typeof b.confirm_url === "string" ? b.confirm_url : "";
  if (!id || !isLoopbackConfirmURL(url)) return null;
  return { id, hash: String(b.action_hash ?? ""), confirmUrl: url, expires: String(b.expires ?? "") };
}

export function isLoopbackConfirmURL(url: string): boolean {
  try {
    const u = new URL(url);
    return u.protocol === "http:" && u.hostname === "localhost" && u.pathname === "/confirm" && u.search === "" && /^#[A-Za-z0-9_-]{8,64}$/.test(u.hash);
  } catch {
    return false;
  }
}

export async function startEnrollment(label: string, reason: string): Promise<PresenceRequest> {
  const b = await apiJSON<{ presence_id: string; action_hash: string; confirm_url: string; expires: string }>("/api/presence/enroll", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ label, reason }),
  });
  if (!isLoopbackConfirmURL(b.confirm_url)) throw new Error("The server returned an unexpected confirmation page.");
  return { id: b.presence_id, hash: b.action_hash, confirmUrl: b.confirm_url, expires: b.expires };
}

export type PresenceStatus = "pending" | "verified" | "enrolled" | "gone";

export async function presenceStatus(id: string): Promise<PresenceStatus> {
  try {
    const b = await apiJSON<{ status: string }>(`/api/presence/requests/${encodeURIComponent(id)}`);
    return b.status === "verified" || b.status === "enrolled" ? b.status : "pending";
  } catch (e) {
    if (e instanceof HttpError && e.status === 404) return "gone";
    throw e;
  }
}

/** Polls until the request is confirmed (verified or enrolled), gone, or the
 *  signal aborts. */
export async function waitForPresence(id: string, signal: AbortSignal, everyMs = 1500): Promise<PresenceStatus> {
  for (;;) {
    if (signal.aborted) return "gone";
    const st = await presenceStatus(id);
    if (st !== "pending") return st;
    await new Promise<void>((resolve) => {
      const t = setTimeout(resolve, everyMs);
      signal.addEventListener("abort", () => {
        clearTimeout(t);
        resolve();
      }, { once: true });
    });
  }
}

export type RevokeResult = { ok: true } | { ok: false; presence: PresenceRequest } | { ok: false; message: string };

export async function revokeCredential(credId: string, reason: string, presenceId?: string): Promise<RevokeResult> {
  try {
    await apiJSON(`/api/presence/credentials/${encodeURIComponent(credId)}/revoke`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ reason, presence_id: presenceId ?? "" }),
    });
    return { ok: true };
  } catch (e) {
    const p = presenceFromError(e);
    if (p) return { ok: false, presence: p };
    if (e instanceof HttpError) return { ok: false, message: e.message };
    throw e;
  }
}
