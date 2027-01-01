// The browser workspace's data: GET /api/browser/sessions[/{id}[/view]],
// POST .../close, the run's browser_step events (previews, executions,
// observations, each with the agent's cursor drawn by the server), and the
// pending approvals of browser tools. Nothing is computed here that the
// server didn't report.
import { useQuery } from "@tanstack/react-query";
import { apiJSON, authFetch, HttpError } from "./auth";
import { runEvents } from "./runs";

export interface BrowserBinding {
  principal: string;
  run_id: string;
  conversation?: string;
  workspace?: string;
}

export interface BrowserHistoryEntry {
  at: string;
  action_id?: string;
  kind: string;
  status: string;
  origin?: string;
  detail?: string;
}

export interface BrowserSession {
  id: string;
  binding: BrowserBinding;
  state: "ready" | "crashed" | "closed";
  url: string;
  origin: string;
  title: string;
  created: string;
  last_used: string;
  idle_until: string;
  approved_origins: string[] | null;
  blocked_navigations: number;
  pointer: [number, number];
  detached: boolean;
  /** Last measurement of the browser's private memory (all its processes). */
  memory_mib: number;
  processes: number;
  history?: BrowserHistoryEntry[];
}

export interface BrowserStepInfo {
  session: string;
  action_id?: string;
  action: string;
  actor?: string;
  url?: string;
  origin?: string;
  target?: string;
  by_coordinates?: boolean;
  class?: string;
  approval?: string;
  result: string;
  new_origin?: string;
  may_transmit?: boolean;
  detail?: string;
}

export interface BrowserStep {
  seq?: number;
  at?: number;
  tool?: string;
  label?: string;
  text?: string;
  image?: string;
  browser: BrowserStepInfo;
}

export interface BrowserList {
  available: boolean;
  sessions: BrowserSession[];
  limits?: { max_sessions: number; idle_timeout_s: number };
}

const KEY = "browser";

export async function listBrowserSessions(): Promise<BrowserList> {
  const b = await apiJSON<BrowserList>("/api/browser/sessions");
  return { ...b, sessions: b.sessions ?? [] };
}

export async function browserSession(id: string): Promise<BrowserSession | "gone"> {
  try {
    return await apiJSON<BrowserSession>(`/api/browser/sessions/${encodeURIComponent(id)}`);
  } catch (e) {
    if (e instanceof HttpError && (e.status === 404 || e.status === 410)) return "gone";
    throw e;
  }
}

/** The live view as an object URL (the caller revokes it), or null when the
 *  page can't be shown (the session ended). */
export async function browserView(id: string): Promise<string | null> {
  const res = await authFetch(`/api/browser/sessions/${encodeURIComponent(id)}/view`);
  if (!res.ok) return null;
  const blob = await res.blob();
  return blob.type === "image/jpeg" ? URL.createObjectURL(blob) : null;
}

export async function closeBrowserSession(id: string): Promise<{ closed: boolean; cleanup_verified: boolean }> {
  return apiJSON(`/api/browser/sessions/${encodeURIComponent(id)}/close`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: "{}",
  });
}

/** The session's browser steps, from its run's events, newest last. */
export async function browserSteps(runId: string, sessionId: string): Promise<BrowserStep[]> {
  const { events } = await runEvents(runId);
  return (events as unknown as Partial<BrowserStep & { type: string }>[])
    .filter((e) => e.type === "browser_step" && e.browser?.session === sessionId)
    .map((e) => e as BrowserStep);
}

export interface PendingBrowserApproval {
  id: string;
  tool: string;
  /** The action the approval covers (from its preview, "Action ID: ba_…"). */
  actionId?: string;
}

/** Pending approvals of browser tools, with the action each one covers. */
export async function pendingBrowserApprovals(): Promise<PendingBrowserApproval[]> {
  const b = await apiJSON<{ approvals: { id: string; tool: string; preview?: string }[] }>("/api/approvals?status=pending");
  return (b.approvals ?? [])
    .filter((a) => a.tool.startsWith("browser_"))
    .map((a) => ({ id: a.id, tool: a.tool, actionId: /Action ID: (ba_[A-Za-z0-9_-]+)/.exec(a.preview ?? "")?.[1] }));
}

export const useBrowserSessions = () => useQuery({ queryKey: [KEY, "sessions"], queryFn: listBrowserSessions, refetchInterval: 5000 });
export const useBrowserSession = (id: string | undefined) =>
  useQuery({ queryKey: [KEY, "session", id], queryFn: () => browserSession(id as string), enabled: !!id, refetchInterval: 3000 });
export const useBrowserSteps = (runId: string | undefined, sessionId: string | undefined) =>
  useQuery({
    queryKey: [KEY, "steps", runId, sessionId],
    queryFn: () => browserSteps(runId as string, sessionId as string),
    enabled: !!runId && !!sessionId,
    refetchInterval: 3000,
  });
export const useBrowserApprovals = () => useQuery({ queryKey: [KEY, "approvals"], queryFn: pendingBrowserApprovals, refetchInterval: 3000 });

/** The preview step of the action an approval covers, if it is in the steps. */
export function previewFor(steps: BrowserStep[], actionId: string | undefined): BrowserStep | undefined {
  if (!actionId) return undefined;
  return steps.find((s) => s.browser.result === "previewed" && s.browser.action_id === actionId);
}
