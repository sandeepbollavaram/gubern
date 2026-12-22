// The run tree (GET /api/runs, /api/runs/{id}/tree, /api/runs/{id}/events).
// Parent and child relationships come only from the server's run records.
import { apiJSON } from "./auth";

export interface RunRecord {
  id: string;
  session_id: string;
  status: string;
  started_at: string;
  ended_at?: string;
  title?: string;
  parent_id?: string;
}

export interface RunNode extends RunRecord {
  turns: number;
  tokens: number;
  steps: number;
  approvals_requested: number;
  outcome?: string;
  children: RunNode[];
}

export interface RunEvent {
  type: string;
  seq?: number;
  at?: number;
  tool?: string;
  label?: string;
  status?: string;
  text?: string;
  tokens?: number;
  child_run_id?: string;
}

export async function listRuns(sessionId: string, limit: number): Promise<RunRecord[]> {
  const b = await apiJSON<{ runs: RunRecord[] }>(`/api/runs?session_id=${encodeURIComponent(sessionId)}&limit=${limit}`);
  return b.runs ?? [];
}

export async function runTree(id: string): Promise<{ tree: RunNode; missingParent: boolean }> {
  const b = await apiJSON<{ tree: RunNode; missing_parent?: boolean }>(`/api/runs/${encodeURIComponent(id)}/tree`);
  return { tree: b.tree, missingParent: !!b.missing_parent };
}

export async function runEvents(id: string): Promise<{ events: RunEvent[]; missingParent: boolean }> {
  const b = await apiJSON<{ events: RunEvent[]; missing_parent?: boolean }>(`/api/runs/${encodeURIComponent(id)}/events`);
  return { events: b.events ?? [], missingParent: !!b.missing_parent };
}

export async function cancelRun(id: string): Promise<void> {
  await apiJSON(`/api/runs/${encodeURIComponent(id)}/cancel`, { method: "POST" });
}

/** Statuses that are still going (polling stops once none are). */
export const LIVE = new Set(["running", "waiting_approval", "verifying"]);

/** Whether any run in the tree is still going. */
export function treeLive(n: RunNode): boolean {
  return LIVE.has(n.status) || n.children.some(treeLive);
}
