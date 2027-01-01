// Audit signing-key rotation (GET/POST /api/maintenance/audit-key) and the
// session step-up it needs (POST /api/session/step-up). The key the person
// types for a step-up is sent once, in the Authorization header of that
// request only, and never stored.
import { apiJSON, authFetch, HttpError } from "./auth";
import { presenceFromError, type PresenceRequest } from "./presence";

export interface AuditKeyInfo {
  kid: string;
  state: string;
  derived?: boolean;
  created_at?: string;
  revoked_at?: string;
  fingerprint?: string;
}

export interface AuditKeyState {
  current: string;
  keys: AuditKeyInfo[];
}

export async function auditKeys(): Promise<AuditKeyState> {
  return apiJSON<AuditKeyState>("/api/maintenance/audit-key");
}

export type RotateResult =
  | { ok: true; approvalId: string }
  | { ok: false; reason: "presence-required"; presence: PresenceRequest }
  | { ok: false; reason: "step-up-required" | "not-at-pc" | "rejected"; message: string };

/** Proposes a rotation. With at-PC confirmation on, the first call answers
 *  presence-required with a confirmation to open; after the person confirms,
 *  call again with its presenceId. */
export async function proposeRotation(reason: string, presenceId?: string): Promise<RotateResult> {
  try {
    const b = await apiJSON<{ approval_id: string }>("/api/maintenance/audit-key", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(presenceId ? { reason, presence_id: presenceId } : { reason }),
    });
    return { ok: true, approvalId: b.approval_id };
  } catch (e) {
    const presence = presenceFromError(e);
    if (presence) return { ok: false, reason: "presence-required", presence };
    if (e instanceof HttpError) {
      if (e.reason === "step-up-required") return { ok: false, reason: "step-up-required", message: e.message };
      if (e.reason?.startsWith("presence-")) return { ok: false, reason: "rejected", message: e.message };
      if (e.status === 403) return { ok: false, reason: "not-at-pc", message: "Only the owner, signed in to the dashboard at this computer, can rotate the audit key." };
      return { ok: false, reason: "rejected", message: e.message };
    }
    throw e;
  }
}

/** Confirms it's you: re-presents your API key inside this session. A
 *  mistyped key must not sign the dashboard out (keepSessionOn401). */
export async function stepUp(apiKey: string): Promise<{ ok: true } | { ok: false; message: string }> {
  const res = await authFetch(
    "/api/session/step-up",
    { method: "POST", headers: { Authorization: `Bearer ${apiKey.trim()}`, "Content-Type": "application/json" }, body: "{}" },
    { keepSessionOn401: true },
  ).catch(() => undefined);
  if (!res) return { ok: false, message: "The server couldn't be reached." };
  if (res.ok) return { ok: true };
  let reason = "";
  try {
    reason = ((await res.json()) as { reason?: string }).reason ?? "";
  } catch {
    /* not JSON */
  }
  if (res.status === 401) return { ok: false, message: "That key wasn't accepted." };
  return { ok: false, message: reason === "key-mismatch" ? "That key isn't the one you signed in with." : "You can't confirm from here." };
}
