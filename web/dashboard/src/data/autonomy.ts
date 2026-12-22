// Autonomy levels L0–L4 (owner decision Q-4; GET/PUT /api/autonomy and
// /api/autonomy/grants). Everything here is what the server decided and
// computed: the browser never works out permissions itself.
import { apiJSON, HttpError } from "./auth";

export type Level = "L0" | "L1" | "L2" | "L3" | "L4";

export interface Capabilities {
  level: string;
  intent: string;
  free: string[];
  approval: string[];
  prohibited: string[];
  commands?: string[];
  notes: string[];
}

export interface Grant {
  id: string;
  level: "L3" | "L4";
  session_id: string;
  task: string;
  workspace?: string;
  operations: string[];
  commands?: string[];
  network: "on" | "off";
  token_budget: number;
  max_steps: number;
  max_depth: number;
  max_fanout: number;
  check?: string;
  expires_at: string;
  created_at?: string;
  revoked_at?: string;
  max_uses?: number;
  uses?: number;
  interval_minutes?: number;
  /** A cron schedule instead of an interval (E6). */
  cron?: string;
  /** "webhook": started by its webhook; "file": when files change (E6). */
  trigger?: string;
  /** A file automation's watched path, relative to its workspace. */
  watch?: string;
  /** A cron automation's next fire times (RFC 3339). */
  next_runs?: string[];
  max_retries?: number;
  state?: "active" | "revoked" | "expired" | "used";
}

export interface SlotRun {
  slot: number;
  run_id?: string;
  status: string;
  attempts: number;
  started_at: string;
  finished_at?: string;
  error?: string;
}

export interface AutonomyView {
  session_id: string;
  level: Level;
  level_name: string;
  intent: string;
  source: "chat" | "person" | "server" | "grant";
  capabilities: Capabilities;
  preview?: Capabilities;
  grant?: Grant;
  grant_state?: string;
  schedule_history?: SlotRun[];
  levels: { level: Level; name: string; needs_grant: boolean }[];
  emergency_stopped: boolean;
  pending_approvals: number;
  limits: Record<string, number | string>;
  durable: boolean;
}

export async function getAutonomy(sessionId: string, opts: { preview?: Level; grantId?: string } = {}): Promise<AutonomyView> {
  const q = new URLSearchParams({ session_id: sessionId });
  if (opts.preview) q.set("preview_level", opts.preview);
  if (opts.grantId) q.set("grant_id", opts.grantId);
  return apiJSON<AutonomyView>(`/api/autonomy?${q.toString()}`);
}

/** Changes a chat's level. Raising needs confirm (after showing the preview). */
export async function setLevel(sessionId: string, level: Level, confirm: boolean): Promise<{ ok: true } | { ok: false; needsConfirm: boolean; message: string }> {
  try {
    await apiJSON(`/api/autonomy`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ session_id: sessionId, level, confirm }),
    });
    return { ok: true };
  } catch (e) {
    if (e instanceof HttpError) return { ok: false, needsConfirm: e.status === 409, message: e.message };
    throw e;
  }
}

export interface GrantDraft {
  level: "L3" | "L4";
  session_id: string;
  task: string;
  workspace?: string;
  operations: string[];
  commands: string[];
  network: "on" | "off";
  token_budget: number;
  max_steps: number;
  max_depth: number;
  max_fanout: number;
  check?: string;
  minutes?: number;
  days?: number;
  interval_minutes?: number;
  max_retries?: number;
  /** "file": start when files under `watch` change; "git": when the branch
   *  `watch` gets a new commit (E6 stage 2). */
  event_source?: "file" | "git";
  watch?: string;
}

export type GrantResult = { ok: true; grant: Grant; capabilities: Capabilities } | { ok: false; message: string };

async function postGrant(d: GrantDraft, extra: { dry_run?: boolean; confirm?: boolean }): Promise<GrantResult> {
  try {
    const b = await apiJSON<{ grant: Grant; capabilities: Capabilities }>(`/api/autonomy/grants`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ...d, ...extra }),
    });
    return { ok: true, grant: b.grant, capabilities: b.capabilities };
  } catch (e) {
    if (e instanceof HttpError) {
      if (e.status === 403) return { ok: false, message: "Only a person at this computer can authorize autonomous runs." };
      return { ok: false, message: e.message };
    }
    throw e;
  }
}

/** Validates an envelope and returns what it would allow; nothing is created. */
export const reviewGrant = (d: GrantDraft) => postGrant(d, { dry_run: true });
/** Creates the envelope after the person reviewed it. */
export const createGrant = (d: GrantDraft) => postGrant(d, { confirm: true });

export async function listGrants(): Promise<Grant[]> {
  const b = await apiJSON<{ grants: Grant[] }>(`/api/autonomy/grants`);
  return b.grants;
}

export async function revokeGrant(id: string): Promise<void> {
  await apiJSON(`/api/autonomy/grants/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export async function renewGrant(id: string, days: number): Promise<void> {
  await apiJSON(`/api/autonomy/grants/${encodeURIComponent(id)}/renew`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ days }),
  });
}
