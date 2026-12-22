// The real Gubern client: HTTP for reads and decisions, and the recorded,
// resumable event stream (milestone D) for runs. It implements the same
// GubernClient interface as the mock, so no screen changes. The server
// enforces every scope; this client only hides what the caller's scopes
// forbid (see useCan).
import { apiJSON, authFetch, HttpError } from "./auth";
import type {
  Approval,
  AttentionItem,
  GubernClient,
  Identity,
  ModelInfo,
  Output,
  RunCheckpoint,
  Connector,
  ConnectorInput,
  ToolPolicy,
  SandboxInfo,
  WorkspaceList,
  Skill,
  SkillInstall,
  SkillList,
  ContextInfo,
  Risk,
  SendOptions,
  SessionSummary,
  SystemSummary,
  ToolStep,
  TranscriptItem,
  DeviceInfo,
  DevicePairing,
  RemoteAccess,
  AutoApprove,
  EmergencyStop,
  EmergencyStopResult,
  FileEntry,
  GitStatus,
  Diagnostic,
  Diagnostics,
  SymbolQuery,
  SymbolResult,
  ModelRegistry,
  LocalModels,
  Hardware,
  ChatSearchHit,
  FileSearchHit,
  FileRoot,
  FilesAccess,
  FilesMode,
} from "./model";

/** One AI provider's circuit breaker, from GET /api/ai/cost. */
type WireProviderHealth = { name: string; host?: string; breaker: "closed" | "open" | "half-open"; consecutive_failures: number; open_until?: string; last_error?: string };

// ---- wire types -------------------------------------------------------------

interface WirePending {
  session_id: string;
  action_id: string;
  action_hash?: string;
  tool: string;
  risk: string;
  description: string;
  command?: string;
  preview?: string;
  workspace?: string;
  created_at: string;
  expires_at: string;
  human_required?: boolean;
  consequences?: { code: string; label: string; sentence: string }[];
  review_required?: string[];
}

interface WireApproval {
  id: string;
  session_id: string;
  tool: string;
  risk: string;
  description: string;
  command?: string;
  preview?: string;
  workspace?: string;
  action_hash: string;
  status: "pending" | "approved" | "rejected" | "expired" | "cancelled";
  expires_at: string;
  decided_at?: string;
  decided_by?: string;
  decided_via?: string;
  human_required?: boolean;
  consequences?: { code: string; label: string; sentence: string }[];
  review_required?: string[];
}

export interface WireEvent {
  type: string;
  run_id?: string;
  seq?: number;
  session_id?: string;
  step_id?: string;
  tool?: string;
  label?: string;
  status?: string;
  duration_ms?: number;
  output?: string;
  approval?: WirePending;
  decided_via?: string;
  decided_by?: string;
  text?: string;
  skill_hash?: string;
  image?: string;
  turn?: number;
  context?: ContextInfo;
  /** What the stored copy doesn't keep (replayed events): observed content. */
  withheld?: { field: string; bytes: number; sha256?: string }[];
  at?: number;
}

/** A context_compiled event becomes one row per run, updated in place to
 * show the latest turn (memory engine M1). Mutates items. */
export function applyContext(items: TranscriptItem[], ev: WireEvent, newId: string): void {
  if (!ev.context) return;
  const row: TranscriptItem = { kind: "context", id: newId, runId: ev.run_id, turn: ev.turn ?? 0, info: ev.context };
  const at = items.findIndex((i) => i.kind === "context" && i.runId === ev.run_id);
  if (at >= 0) items[at] = { ...row, id: items[at].id };
  else items.push(row);
}

/**
 * A replayed event keeps no observed content (owner decision 2026-11-17):
 * say so, with the size, instead of showing nothing.
 */
export function withheldNote(ev: WireEvent, field: string): string | undefined {
  const w = ev.withheld?.find((x) => x.field === field);
  if (!w) return undefined;
  const size = w.bytes >= 1024 ? `${Math.round(w.bytes / 1024)} KB` : `${w.bytes} bytes`;
  return `Output not kept after the run (${size}); live viewers saw it.`;
}

interface WireConnector {
  id: string;
  name: string;
  description?: string;
  transport: "stdio" | "http";
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  network?: "on" | "off";
  secret_env?: Record<string, string>;
  url?: string;
  local?: boolean;
  bearer_secret?: string;
  enabled: boolean;
  trust: string;
  version: number;
  created_at: string;
  last_connected?: string;
  last_error?: string;
  secrets_set?: Record<string, boolean>;
  status: {
    state: Connector["status"]["state"];
    server?: string;
    server_version?: string;
    protocol?: string;
    sandbox?: string;
    error?: string;
    stderr?: string;
    tools: { name: string; full_name: string; title?: string; description: string; policy: ToolPolicy; available: boolean; problem?: string }[] | null;
    guard?: { breaker: "closed" | "open" | "half-open"; open_until?: string; consecutive_failures: number; per_minute: number; calls_last_minute: number };
  };
}

function connectorFromWire(w: WireConnector): Connector {
  return {
    id: w.id,
    name: w.name,
    description: w.description,
    transport: w.transport,
    command: w.command,
    args: w.args,
    env: w.env,
    network: w.network,
    secretEnv: w.secret_env,
    url: w.url,
    local: w.local,
    bearerSecret: w.bearer_secret,
    enabled: w.enabled,
    trust: w.trust,
    version: w.version,
    createdAt: w.created_at,
    lastConnected: w.last_connected && !w.last_connected.startsWith("0001") ? w.last_connected : undefined,
    lastError: w.last_error || undefined,
    secretsSet: w.secrets_set ?? {},
    status: {
      state: w.status.state,
      server: w.status.server,
      serverVersion: w.status.server_version,
      protocol: w.status.protocol,
      sandbox: w.status.sandbox,
      error: w.status.error,
      stderr: w.status.stderr,
      guard: w.status.guard && {
        breaker: w.status.guard.breaker,
        openUntil: w.status.guard.open_until && !w.status.guard.open_until.startsWith("0001") ? w.status.guard.open_until : undefined,
        failures: w.status.guard.consecutive_failures,
        perMinute: w.status.guard.per_minute,
        lastMinute: w.status.guard.calls_last_minute,
      },
      tools: (w.status.tools ?? []).map((t) => ({
        name: t.name,
        fullName: t.full_name,
        title: t.title,
        description: t.description,
        policy: t.policy,
        available: t.available,
        problem: t.problem,
      })),
    },
  };
}

function connectorToWire(c: ConnectorInput) {
  return {
    id: c.id,
    ...(c.name ? { name: c.name } : {}),
    ...(c.description ? { description: c.description } : {}),
    transport: c.transport,
    ...(c.transport === "stdio"
      ? { command: c.command, args: c.args ?? [], env: c.env ?? {}, network: c.network ?? "off", secret_env: c.secretEnv ?? {} }
      : { url: c.url, local: !!c.local, ...(c.bearerSecret ? { bearer_secret: c.bearerSecret } : {}) }),
  };
}

interface WireSkill {
  name: string;
  description: string;
  scope: string;
  path: string;
  hash: string;
  license?: string;
  compatibility?: string;
  allowed_tools?: string[];
  enabled: boolean;
  pinned?: boolean;
  tampered?: boolean;
  source?: string;
  display_name?: string;
  tags?: string[];
  evals?: string;
  sidecar_error?: string;
}

const skillFromWire = (s: WireSkill): Skill => ({
  name: s.name,
  description: s.description,
  scope: s.scope,
  path: s.path,
  hash: s.hash,
  license: s.license,
  compatibility: s.compatibility,
  allowedTools: s.allowed_tools ?? [],
  enabled: s.enabled,
  pinned: s.pinned,
  tampered: s.tampered,
  source: s.source,
  displayName: s.display_name,
  tags: s.tags,
  evals: s.evals,
  sidecarError: s.sidecar_error,
});

interface WireRun {
  id: string;
  session_id: string;
  status: string;
  last_seq: number;
}

// ---- helpers ----------------------------------------------------------------

const risks: Risk[] = ["LOW RISK", "MEDIUM RISK", "HIGH RISK", "CRITICAL"];
const toRisk = (r: string): Risk => (risks.find((x) => r.toUpperCase().startsWith(x.split(" ")[0])) ?? "MEDIUM RISK");
const ms = (iso?: string) => (iso ? Date.parse(iso) : Date.now());
const viaLabel = (v?: string): Approval["decidedVia"] => (v === "telegram" || v === "slack" ? v : "dashboard");

function randomHex(bytes: number): string {
  const a = new Uint8Array(bytes);
  crypto.getRandomValues(a);
  return Array.from(a, (b) => b.toString(16).padStart(2, "0")).join("");
}

export const newSessionId = () => `s-${randomHex(8)}`;

/** Parses an SSE byte stream into events (id/event/data frames). */
export async function* readSSE(body: ReadableStream<Uint8Array>): AsyncGenerator<{ id?: string; event: string; data: string }> {
  const reader = body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  let id: string | undefined;
  let event = "message";
  let data: string[] = [];
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += dec.decode(value, { stream: true });
    let nl: number;
    while ((nl = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, nl).replace(/\r$/, "");
      buf = buf.slice(nl + 1);
      if (line === "") {
        if (data.length) yield { id, event, data: data.join("\n") };
        id = undefined;
        event = "message";
        data = [];
      } else if (line.startsWith(":")) {
        // heartbeat
      } else if (line.startsWith("id:")) id = line.slice(3).trim();
      else if (line.startsWith("event:")) event = line.slice(6).trim();
      else if (line.startsWith("data:")) data.push(line.slice(5).trimStart());
    }
  }
}

type FullApproval = Approval & { actionHash: string };

interface WireFilesAccess {
  available: boolean;
  mode: FilesMode;
  since?: string;
  changed_via?: string;
}

const filesFromWire = (b: WireFilesAccess): FilesAccess => ({
  available: b.available,
  mode: b.mode || "off",
  since: b.since ? Date.parse(b.since) : undefined,
  changedVia: b.changed_via || undefined,
});

// filesError turns a failed /api/files response into an HttpError with the
// server's reason (files-off, protected, exists, too-large, ...).
async function filesError(res: Response, what: string): Promise<HttpError> {
  let reason: string | undefined;
  let message: string | undefined;
  try {
    const b = (await res.json()) as { reason?: string; error?: string };
    reason = b.reason;
    message = b.error;
  } catch {
    /* not JSON */
  }
  return new HttpError(`/api/files (${what})`, res.status, reason, message);
}

interface WireAutoApprove {
  available: boolean;
  enabled: boolean;
  principal_id?: string;
  since?: string;
  changed_by?: string;
  changed_via?: string;
  decided?: number;
}

const autoFromWire = (b: WireAutoApprove): AutoApprove => ({
  available: b.available,
  enabled: b.enabled,
  principalId: b.principal_id || undefined,
  since: b.since ? Date.parse(b.since) : undefined,
  changedBy: b.changed_by || undefined,
  changedVia: b.changed_via || undefined,
  decided: b.decided ?? 0,
});

interface WireEmergency {
  stopped: boolean;
  by?: string;
  reason?: string;
  at?: string;
}

const emergencyFromWire = (b: WireEmergency): EmergencyStop => {
  const at = b.at ? Date.parse(b.at) : NaN;
  return {
    available: true,
    stopped: b.stopped,
    by: b.by || undefined,
    reason: b.reason || undefined,
    // Go writes the zero time when the stop has never been used.
    at: Number.isFinite(at) && at > 0 ? at : undefined,
  };
};

function approvalFromWire(a: WireApproval): FullApproval {
  return {
    id: a.id,
    sessionId: a.session_id,
    tool: a.tool,
    risk: toRisk(a.risk),
    description: a.description,
    command: a.command || undefined,
    preview: a.preview || undefined,
    workspace: a.workspace || "",
    requestedBy: `Session ${a.session_id}`,
    expiresAt: ms(a.expires_at),
    state: a.status === "cancelled" ? "expired" : a.status,
    decidedBy: a.decided_by || undefined,
    decidedVia: a.decided_by ? viaLabel(a.decided_via) : undefined,
    decidedAt: a.decided_at ? ms(a.decided_at) : undefined,
    actionHash: a.action_hash,
    humanRequired: a.human_required || undefined,
    consequences: a.consequences ?? [],
    reviewRequired: a.review_required?.length ? a.review_required : undefined,
  };
}

function approvalFromPending(p: WirePending): FullApproval {
  return {
    id: p.action_id,
    sessionId: p.session_id,
    tool: p.tool,
    risk: toRisk(p.risk),
    description: p.description,
    command: p.command || undefined,
    preview: p.preview || undefined,
    workspace: p.workspace || "",
    requestedBy: `Session ${p.session_id}`,
    expiresAt: ms(p.expires_at),
    state: "pending",
    actionHash: p.action_hash ?? "",
    humanRequired: p.human_required || undefined,
    consequences: p.consequences ?? [],
    reviewRequired: p.review_required?.length ? p.review_required : undefined,
  };
}

interface SessionPrefs {
  pinned: string[];
  removed: string[];
  titles: Record<string, string>;
}

const prefs = {
  read(): SessionPrefs {
    try {
      return { pinned: [], removed: [], titles: {}, ...JSON.parse(localStorage.getItem("gubern.sessionPrefs") ?? "{}") };
    } catch {
      return { pinned: [], removed: [], titles: {} };
    }
  },
  write(p: SessionPrefs) {
    try {
      localStorage.setItem("gubern.sessionPrefs", JSON.stringify(p));
    } catch {
      /* ignore */
    }
  },
};

// Statuses of a run still in progress (Phase 3 state machine).
const LIVE_RUN = new Set(["running", "waiting_approval", "verifying"]);

// ---- client -----------------------------------------------------------------

const EMPTY: TranscriptItem[] = [];

class HttpClient implements GubernClient {
  private transcripts: Record<string, TranscriptItem[]> = {};
  private approvals: Record<string, FullApproval> = {};
  private running = new Set<string>();
  private runOf: Record<string, string> = {};
  private lastSeq: Record<string, number> = {};
  private hydrated = new Set<string>();
  private fetchingApproval = new Set<string>();
  private listeners = new Set<() => void>();
  private nextLocal = 0;

  // ---- change notification ----
  subscribe = (l: () => void) => {
    this.listeners.add(l);
    return () => {
      this.listeners.delete(l);
    };
  };
  private changed() {
    this.listeners.forEach((l) => l());
  }
  private setTranscript(sid: string, items: TranscriptItem[]) {
    this.transcripts[sid] = items;
    this.changed();
  }
  private push(sid: string, item: TranscriptItem) {
    this.setTranscript(sid, [...(this.transcripts[sid] ?? []), item]);
  }
  private localId(p: string) {
    return `${p}-${++this.nextLocal}`;
  }

  // ---- reads ----
  whoami = async (): Promise<Identity> => {
    const me = await apiJSON<{ name: string; kind: string; scopes: string[] }>("/api/me");
    const s = new Set(me.scopes);
    const role = s.has("identity:manage") ? "admin" : s.has("agents:run") ? "operator" : "viewer";
    return { name: me.name, role, local: false, scopes: me.scopes, kind: me.kind };
  };

  summary = async (): Promise<SystemSummary> => {
    const [status, cost] = await Promise.all([
      apiJSON<{ routes: number }>("/api/status").catch(() => ({ routes: 0 })),
      apiJSON<{ total_usd: number; daily_budget: number; providers?: WireProviderHealth[] }>("/api/ai/cost").catch(() => ({ total_usd: 0, daily_budget: 0, providers: [] as WireProviderHealth[] })),
    ]);
    const health = await apiJSON<{ checks?: { healthy: boolean }[] }>("/api/healing/status").catch(() => ({ checks: [] as { healthy: boolean }[] }));
    const failing = (health.checks ?? []).filter((c) => !c.healthy).length;
    const paused = (cost.providers ?? [])
      .filter((p) => p.breaker === "open")
      .map((p) => ({ name: p.name, until: p.open_until ? Date.parse(p.open_until) : undefined, lastError: p.last_error }));
    return {
      worst: failing > 0 || paused.length > 0 ? "degraded" : "ok",
      routes: status.routes ?? 0,
      routesFailing: failing,
      nodes: 1,
      spendToday: cost.total_usd ?? 0,
      budgetDaily: cost.daily_budget ?? 0,
      providersPaused: paused,
      updatedAt: Date.now(),
    };
  };

  sessions = async (): Promise<SessionSummary[]> => {
    const [hist, pending] = await Promise.all([
      apiJSON<{ sessions: { session_id: string; summary: string; updated_at: string }[] }>("/api/agents/history").catch(() => ({ sessions: [] })),
      apiJSON<{ approvals: WireApproval[] }>("/api/approvals?status=pending").catch(() => ({ approvals: [] })),
    ]);
    const p = prefs.read();
    const needs = new Set(pending.approvals.map((a) => a.session_id));
    const seen = new Set<string>();
    const out: SessionSummary[] = [];
    for (const s of hist.sessions) {
      if (p.removed.includes(s.session_id)) continue;
      seen.add(s.session_id);
      out.push({
        id: s.session_id,
        title: p.titles[s.session_id] || s.summary || s.session_id,
        kind: "chat",
        status: needs.has(s.session_id) ? "needs-approval" : this.running.has(s.session_id) ? "running" : "done",
        updatedAt: ms(s.updated_at),
        pinned: p.pinned.includes(s.session_id),
      });
    }
    // Sessions started in this tab that the server has not listed yet.
    for (const sid of Object.keys(this.transcripts)) {
      if (seen.has(sid) || p.removed.includes(sid)) continue;
      const first = this.transcripts[sid].find((i) => i.kind === "user");
      out.push({
        id: sid,
        title: p.titles[sid] || (first && first.kind === "user" ? first.text.slice(0, 60) : sid),
        kind: "agent",
        status: needs.has(sid) ? "needs-approval" : this.running.has(sid) ? "running" : "done",
        updatedAt: Date.now(),
        pinned: p.pinned.includes(sid),
      });
    }
    return out.sort((a, b) => b.updatedAt - a.updatedAt);
  };

  attention = async (): Promise<AttentionItem[]> => {
    // A failed read is an error, never "nothing needs you": hiding a pending
    // approval behind an empty list would be worse than showing the failure.
    const body = await apiJSON<{ items: { id: string; kind: string; severity: AttentionItem["severity"]; title: string; detail?: string; href: string; at: string; expires_at?: string }[] }>("/api/attention");
    const kinds: Record<string, AttentionItem["kind"]> = { approval: "approval", checkpoint: "checkpoint", check: "node", slo: "route" };
    return body.items.map((i) => ({
      id: i.id,
      kind: kinds[i.kind] ?? "route",
      title: i.title,
      detail: i.detail ?? "",
      severity: i.severity,
      href: i.href,
      at: ms(i.at),
      expiresAt: i.expires_at ? ms(i.expires_at) : undefined,
    }));
  };

  outputs = async (): Promise<Output[]> => {
    const [jobs, reports] = await Promise.all([
      // 503 means Forge isn't configured on this server: no builds, not an error.
      apiJSON<{ jobs: WireForgeJob[] }>("/api/forge/jobs").catch((e: unknown) => {
        if (e instanceof HttpError && e.status === 503) return { jobs: [] };
        throw e;
      }),
      apiJSON<{ reports: { title: string; file_path: string; saved_at: string }[] }>("/api/research/reports"),
    ]);
    return outputsFromWire(jobs.jobs, reports.reports);
  };

  models = async (): Promise<ModelInfo[]> => {
    const body = await apiJSON<{ data: { id: string }[] }>("/v1/models").catch(() => ({ data: [] }));
    const list = body.data.map((m) => ({ id: m.id, label: m.id, purpose: "", provider: m.id.split(/[-/]/)[0] }));
    return list.length ? list : [{ id: "auto", label: "Auto", purpose: "The server picks the model", provider: "gubern" }];
  };

  // Names the server listed, so a submit only ever names a real workspace.
  private workspaceNames = new Set<string>();

  workspaces = async (): Promise<string[]> => {
    const b = await apiJSON<{ workspaces: { name: string; exists: boolean }[] }>("/api/workspaces");
    const names = b.workspaces.filter((w) => w.exists).map((w) => w.name);
    this.workspaceNames = new Set(names);
    return names.length ? names : ["default"];
  };

  connectors = async (): Promise<Connector[]> =>
    (await apiJSON<{ connectors: WireConnector[] }>("/api/mcp/connectors")).connectors.map(connectorFromWire);

  addConnector = async (c: ConnectorInput): Promise<Connector> =>
    connectorFromWire(
      await apiJSON<WireConnector>("/api/mcp/connectors", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(connectorToWire(c)),
      }),
    );

  enableConnector = async (id: string) => {
    const b = await apiJSON<{ approval_id: string }>(`/api/mcp/connectors/${encodeURIComponent(id)}/enable`, { method: "POST" });
    this.changed();
    return { approvalId: b.approval_id };
  };

  private connectorVoid = async (method: string, path: string, body?: unknown) => {
    const res = await authFetch(path, {
      method,
      ...(body === undefined ? {} : { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }),
    });
    if (!res.ok) {
      const b = (await res.json().catch(() => ({}))) as { error?: string };
      throw new HttpError(path, res.status, undefined, b.error);
    }
  };

  disableConnector = (id: string) => this.connectorVoid("POST", `/api/mcp/connectors/${encodeURIComponent(id)}/disable`);
  removeConnector = (id: string) => this.connectorVoid("DELETE", `/api/mcp/connectors/${encodeURIComponent(id)}`);
  setConnectorToolPolicy = (id: string, tool: string, policy: ToolPolicy) =>
    this.connectorVoid("PUT", `/api/mcp/connectors/${encodeURIComponent(id)}/tools/${encodeURIComponent(tool)}/policy`, { policy });
  setConnectorSecret = (id: string, name: string, value: string) =>
    this.connectorVoid("PUT", `/api/mcp/connectors/${encodeURIComponent(id)}/secrets/${encodeURIComponent(name)}`, { value });

  reconnectConnector = async (id: string): Promise<Connector> => {
    const path = `/api/mcp/connectors/${encodeURIComponent(id)}/reconnect`;
    const res = await authFetch(path, { method: "POST" });
    const b = (await res.json().catch(() => ({}))) as WireConnector & { error?: string; connector?: WireConnector };
    if (res.status === 502 && b.connector) return connectorFromWire(b.connector);
    if (!res.ok) throw new HttpError(path, res.status, undefined, b.error);
    return connectorFromWire(b);
  };

  workspaceList = async (): Promise<WorkspaceList> => {
    const b = await apiJSON<{
      workspaces: { name: string; path: string; default?: boolean; exists: boolean }[];
      terminal?: boolean;
      sandbox?: {
        label: string;
        adapter: string;
        level: SandboxInfo["level"];
        platform: string;
        mode: string;
        network: string;
        enforced: string[] | null;
        not_enforced: string[] | null;
        reason?: string;
      };
    }>("/api/workspaces");
    const s = b.sandbox;
    return {
      workspaces: b.workspaces.map((w) => ({ name: w.name, path: w.path, isDefault: !!w.default, exists: w.exists })),
      terminal: !!b.terminal,
      sandbox: s && {
        label: s.label,
        adapter: s.adapter,
        level: s.level,
        platform: s.platform,
        mode: s.mode,
        network: s.network,
        enforced: s.enforced ?? [],
        notEnforced: s.not_enforced ?? [],
        reason: s.reason || undefined,
      },
    };
  };

  removeWorkspace = async (name: string): Promise<void> => {
    const path = `/api/workspaces/${encodeURIComponent(name)}`;
    const res = await authFetch(path, { method: "DELETE" }); // 204, no body
    if (!res.ok) {
      const body = (await res.json().catch(() => ({}))) as { error?: string };
      throw new HttpError(path, res.status, undefined, body.error);
    }
    this.workspaceNames.delete(name);
    this.changed();
  };

  devices = async (): Promise<DeviceInfo[]> => {
    const b = await apiJSON<{
      devices: { id: string; label: string; principal_id: string; created_at: string; last_seen_at?: string; revoked_at?: string }[];
    }>("/api/devices");
    return b.devices.map((d) => ({
      id: d.id,
      label: d.label,
      principalId: d.principal_id,
      createdAt: Date.parse(d.created_at),
      lastSeenAt: d.last_seen_at ? Date.parse(d.last_seen_at) : undefined,
      revokedAt: d.revoked_at ? Date.parse(d.revoked_at) : undefined,
    }));
  };

  revokeDevice = async (id: string): Promise<void> => {
    await apiJSON(`/api/devices/${encodeURIComponent(id)}`, { method: "DELETE" });
    this.changed();
  };

  createDevicePairing = async (label: string): Promise<DevicePairing> => {
    const b = await apiJSON<{ qr: string; code: string; server_url: string; fingerprint?: string; warning?: string; expires_at: string }>(
      "/api/pairing",
      { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ purpose: "device", label }) },
    );
    return {
      link: b.qr,
      code: b.code,
      serverUrl: b.server_url,
      fingerprint: b.fingerprint,
      warning: b.warning,
      expiresAt: Date.parse(b.expires_at),
    };
  };

  remoteAccess = async (): Promise<RemoteAccess> => {
    const b = await apiJSON<{ machine?: { name: string; tls?: { listen: string; listens?: string[]; fingerprint: string; not_after: string; urls?: string[] } } }>("/api/status");
    const m = b.machine;
    return {
      machineName: m?.name ?? "",
      tls: m?.tls
        ? {
            listen: m.tls.listen,
            listens: m.tls.listens?.length ? m.tls.listens : [m.tls.listen],
            fingerprint: m.tls.fingerprint,
            notAfter: Date.parse(m.tls.not_after),
            urls: m.tls.urls ?? [],
          }
        : undefined,
    };
  };

  autoApprove = async (): Promise<AutoApprove> => autoFromWire(await apiJSON<WireAutoApprove>("/api/approvals/auto"));

  setAutoApprove = async (enabled: boolean): Promise<AutoApprove> => {
    const b = await apiJSON<WireAutoApprove>("/api/approvals/auto", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ enabled, via: "dashboard" }),
    });
    this.changed();
    return autoFromWire(b);
  };

  emergencyStop = async (): Promise<EmergencyStop> => {
    try {
      return emergencyFromWire(await apiJSON<WireEmergency>("/api/emergency-stop"));
    } catch (e) {
      // 503: this server has no agent runtime, so there is nothing to stop.
      if (e instanceof HttpError && e.status === 503) return { available: false, stopped: false };
      throw e;
    }
  };

  stopAllAgents = async (reason: string): Promise<EmergencyStopResult> => {
    const b = await apiJSON<{ state: WireEmergency; runs_cancelled: number; approvals_rejected: number }>("/api/emergency-stop", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ reason }),
    });
    this.changed();
    return { state: emergencyFromWire(b.state), runsCancelled: b.runs_cancelled ?? 0, approvalsRejected: b.approvals_rejected ?? 0 };
  };

  releaseEmergencyStop = async (): Promise<EmergencyStop> => {
    const b = await apiJSON<WireEmergency>("/api/emergency-stop/release", { method: "POST" });
    this.changed();
    return emergencyFromWire(b);
  };

  filesAccess = async (): Promise<FilesAccess> => filesFromWire(await apiJSON<WireFilesAccess>("/api/files/access"));

  setFilesAccess = async (mode: FilesMode): Promise<FilesAccess> => {
    const b = await apiJSON<WireFilesAccess>("/api/files/access", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ mode, via: "dashboard" }),
    });
    this.changed();
    return filesFromWire(b);
  };

  fileRoots = async (): Promise<FileRoot[]> => (await apiJSON<{ roots: FileRoot[] }>("/api/files/roots")).roots ?? [];

  listFiles = async (path: string) => {
    const b = await apiJSON<{ path: string; entries: (Omit<FileEntry, "modified"> & { modified: string })[] }>(`/api/files/list?path=${encodeURIComponent(path)}`);
    return { path: b.path, entries: (b.entries ?? []).map((e) => ({ ...e, modified: Date.parse(e.modified) })) };
  };

  readFile = async (path: string): Promise<Blob> => {
    const res = await authFetch(`/api/files/content?path=${encodeURIComponent(path)}`);
    if (!res.ok) throw await filesError(res, "read");
    return res.blob();
  };

  writeFile = async (path: string, data: Blob | string, overwrite: boolean): Promise<void> => {
    const res = await authFetch(`/api/files/content?path=${encodeURIComponent(path)}${overwrite ? "&overwrite=1" : ""}`, {
      method: "PUT",
      headers: { "Content-Type": "application/octet-stream" },
      body: data,
    });
    if (!res.ok) throw await filesError(res, "write");
  };

  makeFolder = async (path: string): Promise<void> => {
    await apiJSON("/api/files/mkdir", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ path }) });
  };

  renameFile = async (from: string, to: string): Promise<void> => {
    await apiJSON("/api/files/rename", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ from, to }) });
  };

  deleteFile = async (path: string): Promise<void> => {
    await apiJSON(`/api/files/content?path=${encodeURIComponent(path)}`, { method: "DELETE" });
  };

  workHere = async (path: string): Promise<string> => {
    const b = await apiJSON<{ workspace: { name: string } }>("/api/files/workspace", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path }),
    });
    this.workspaceNames.add(b.workspace.name);
    this.changed();
    return b.workspace.name;
  };

  gitStatus = async (workspace: string): Promise<GitStatus> => {
    const b = await apiJSON<{ status: { branch: string; upstream?: string; ahead: number; behind: number; files: GitStatus["files"]; clean: boolean; last_hash?: string; last_subject?: string } }>(
      `/api/workspaces/${encodeURIComponent(workspace)}/git`,
    );
    const s = b.status;
    return { branch: s.branch, upstream: s.upstream, ahead: s.ahead, behind: s.behind, files: s.files ?? [], clean: s.clean, lastHash: s.last_hash, lastSubject: s.last_subject };
  };

  gitDiff = async (workspace: string, file: string): Promise<string> =>
    (await apiJSON<{ diff: string }>(`/api/workspaces/${encodeURIComponent(workspace)}/git/diff?file=${encodeURIComponent(file)}`)).diff;

  gitCommit = async (workspace: string, message: string, files: string[]): Promise<string> => {
    const b = await apiJSON<{ commit: string }>(`/api/workspaces/${encodeURIComponent(workspace)}/git/commit`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(files.length ? { message, files } : { message }),
    });
    return b.commit;
  };

  gitPush = async (workspace: string) => {
    const b = await apiJSON<{ approval_id: string }>(`/api/workspaces/${encodeURIComponent(workspace)}/git/push`, { method: "POST" });
    this.changed();
    return { approvalId: b.approval_id };
  };

  modelRegistry = (): Promise<ModelRegistry> => apiJSON<ModelRegistry>("/api/models");
  evaluateModel = async (model: string): Promise<ModelRegistry> => {
    const b = await apiJSON<ModelRegistry>("/api/models/evaluate", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ model }) });
    this.changed();
    return b;
  };

  probeModels = async (): Promise<ModelRegistry> => {
    const b = await apiJSON<ModelRegistry>("/api/models/probe", { method: "POST" });
    this.changed();
    return b;
  };
  setModelRoles = async (roles: Record<string, string[]>): Promise<ModelRegistry> => {
    const b = await apiJSON<ModelRegistry>("/api/models/roles", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ roles }) });
    this.changed();
    return b;
  };
  setModelsOffline = async (offline: boolean): Promise<ModelRegistry> => {
    const b = await apiJSON<ModelRegistry>("/api/models/offline", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ offline }) });
    this.changed();
    return b;
  };

  localModels = (): Promise<LocalModels> => apiJSON<LocalModels>("/api/models/local");
  requestLocalModel = async (model: string, remove: boolean): Promise<{ approvalId: string }> => {
    const b = await apiJSON<{ approval_id: string }>(`/api/models/local/${remove ? "remove" : "pull"}`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ model }),
    });
    this.changed();
    return { approvalId: b.approval_id };
  };
  hardware = (): Promise<Hardware> => apiJSON<Hardware>("/api/models/hardware");

  diagnostics = async (workspace: string, file: string): Promise<Diagnostics> => {
    const b = await apiJSON<{ diagnostics?: Diagnostic[]; note?: string }>(
      `/api/workspaces/${encodeURIComponent(workspace)}/diagnostics?file=${encodeURIComponent(file)}`,
    );
    return { items: b.diagnostics ?? [], note: b.note };
  };

  symbol = async (workspace: string, file: string, line: number, col: number, what: SymbolQuery): Promise<SymbolResult> => {
    const q = new URLSearchParams({ file, line: String(line), col: String(col), what });
    const b = await apiJSON<{ locations?: SymbolResult["locations"]; hover?: string; note?: string }>(
      `/api/workspaces/${encodeURIComponent(workspace)}/symbol?${q}`,
    );
    return { locations: b.locations ?? [], hover: b.hover, note: b.note };
  };

  searchChats = async (q: string): Promise<ChatSearchHit[]> => {
    const b = await apiJSON<{ chats: { session_id: string; title: string; role: string; snippet: string; at: string }[] }>(`/api/search?q=${encodeURIComponent(q)}`);
    return (b.chats ?? []).map((c) => ({ sessionId: c.session_id, title: c.title, role: c.role, snippet: c.snippet, at: Date.parse(c.at) }));
  };

  searchFiles = async (root: string, q: string, content: boolean) => {
    const b = await apiJSON<{ hits: (Omit<FileSearchHit, "modified"> & { modified: string })[]; partial: boolean }>(
      `/api/files/search?path=${encodeURIComponent(root)}&q=${encodeURIComponent(q)}${content ? "&content=1" : ""}`,
    );
    return { hits: (b.hits ?? []).map((h) => ({ ...h, modified: Date.parse(h.modified) })), partial: !!b.partial };
  };

  addWorkspace = async (path: string): Promise<string> => {
    const b = await apiJSON<{ workspace: { name: string } }>("/api/workspaces", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path }),
    });
    this.workspaceNames.add(b.workspace.name);
    this.changed();
    return b.workspace.name;
  };

  skills = async (): Promise<SkillList> => {
    const b = await apiJSON<{ skills: WireSkill[]; problems: { path: string; error: string }[] }>("/api/skills");
    return { skills: b.skills.map(skillFromWire), problems: b.problems ?? [] };
  };

  skill = async (name: string) => {
    const b = await apiJSON<{ skill: WireSkill; body: string }>(`/api/skills/${encodeURIComponent(name)}`);
    return { skill: skillFromWire(b.skill), body: b.body };
  };

  setSkillEnabled = async (name: string, enabled: boolean): Promise<Skill> => {
    const b = await apiJSON<{ skill: WireSkill }>(`/api/skills/${encodeURIComponent(name)}/${enabled ? "enable" : "disable"}`, { method: "POST" });
    this.changed();
    return skillFromWire(b.skill);
  };

  installSkill = async (source: string): Promise<SkillInstall> => {
    const b = await apiJSON<{ approval_id: string; session_id: string; source: string; tree_hash: string; skill: WireSkill; files: { path: string; size: number; sha256: string }[] }>(
      "/api/skills/install",
      { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ source }) },
    );
    this.changed();
    return { approvalId: b.approval_id, sessionId: b.session_id, source: b.source, treeHash: b.tree_hash, skill: skillFromWire(b.skill), files: b.files };
  };

  // ---- live views ----
  transcript = (sid: string): TranscriptItem[] => {
    if (!this.hydrated.has(sid)) {
      this.hydrated.add(sid);
      void this.hydrate(sid);
    }
    return this.transcripts[sid] ?? EMPTY;
  };

  approval = (id: string): Approval | undefined => {
    const a = this.approvals[id];
    if (!a && !this.fetchingApproval.has(id)) {
      this.fetchingApproval.add(id);
      void apiJSON<WireApproval>(`/api/approvals/${encodeURIComponent(id)}`)
        .then((w) => {
          this.approvals[id] = approvalFromWire(w);
          this.changed();
        })
        .catch(() => undefined);
    }
    return a;
  };

  questions = () => undefined;
  plan = () => undefined;
  isRunning = (sid: string) => this.running.has(sid);

  private async hydrate(sid: string) {
    try {
      const hist = await apiJSON<{ messages: { role: string; content: string; timestamp: string }[] }>(`/api/agents/history/${encodeURIComponent(sid)}`);
      const items: TranscriptItem[] = hist.messages.map((m, i) =>
        m.role === "user" ? { kind: "user", id: `h-${i}`, text: m.content, at: ms(m.timestamp) } : { kind: "assistant", id: `h-${i}`, text: m.content, at: ms(m.timestamp) },
      );
      // Keep anything this tab added while history loaded.
      this.setTranscript(sid, [...items, ...(this.transcripts[sid] ?? [])]);
    } catch {
      /* new session, or no access: nothing to show */
    }
    try {
      const pend = await apiJSON<{ approvals: WireApproval[] }>(`/api/approvals?status=pending&session_id=${encodeURIComponent(sid)}`);
      for (const w of pend.approvals) {
        if (this.approvals[w.id]) continue;
        this.approvals[w.id] = approvalFromWire(w);
        this.push(sid, { kind: "approval", id: this.localId("ap"), approvalId: w.id });
      }
    } catch {
      /* ignore */
    }
    // Reattach to a run still going (e.g. after a page reload).
    try {
      const runs = await apiJSON<{ runs: WireRun[] }>(`/api/runs?session_id=${encodeURIComponent(sid)}&limit=1`);
      const run = runs.runs[0];
      if (run && LIVE_RUN.has(run.status) && !this.runOf[sid]) {
        this.runOf[sid] = run.id;
        this.running.add(sid);
        this.changed();
        void this.follow(sid, run.id);
      } else if (run && run.status === "interrupted") {
        this.push(sid, { kind: "interrupted", id: this.localId("int"), runId: run.id });
      }
    } catch {
      /* ignore */
    }
  }

  // ---- event handling ----
  private apply(sid: string, ev: WireEvent) {
    if (ev.seq && ev.run_id) {
      if (ev.seq <= (this.lastSeq[ev.run_id] ?? 0)) return; // duplicate after a resume
      this.lastSeq[ev.run_id] = ev.seq;
    }
    const items = [...(this.transcripts[sid] ?? [])];
    const last = items[items.length - 1];
    switch (ev.type) {
      case "text": {
        if (last && last.kind === "assistant" && last.streaming) {
          items[items.length - 1] = { ...last, text: last.text + (ev.text ?? "") };
        } else {
          items.push({ kind: "assistant", id: this.localId("a"), text: ev.text ?? "", at: Date.now(), streaming: true });
        }
        break;
      }
      case "tool_start": {
        const step: ToolStep = { id: ev.step_id ?? this.localId("st"), tool: ev.tool ?? "tool", label: ev.label ?? ev.tool ?? "", status: "running", startedAt: Date.now() };
        if (last && last.kind === "tools") items[items.length - 1] = { ...last, steps: [...last.steps, step] };
        else items.push({ kind: "tools", id: this.localId("t"), tool: step.tool, steps: [step] });
        break;
      }
      case "tool_output": {
        for (let i = items.length - 1; i >= 0; i--) {
          const it = items[i];
          if (it.kind !== "tools") continue;
          const idx = it.steps.findIndex((s) => s.id === ev.step_id);
          if (idx < 0) continue;
          const steps = [...it.steps];
          const live = (steps[idx].live ?? "") + (ev.text ?? "");
          steps[idx] = { ...steps[idx], live: live.length > 8192 ? live.slice(-8192) : live };
          items[i] = { ...it, steps };
          break;
        }
        break;
      }
      case "tool_end": {
        for (let i = items.length - 1; i >= 0; i--) {
          const it = items[i];
          if (it.kind !== "tools") continue;
          const idx = it.steps.findIndex((s) => s.id === ev.step_id);
          if (idx < 0) continue;
          const steps = [...it.steps];
          steps[idx] = {
            ...steps[idx],
            status: ev.status === "failed" ? "failed" : ev.status === "waiting" ? "running" : "ok",
            durationMs: ev.duration_ms,
            detail: ev.output || withheldNote(ev, "output") || steps[idx].detail,
          };
          items[i] = { ...it, steps };
          break;
        }
        break;
      }
      case "browser_step": {
        items.push({
          kind: "browser",
          id: this.localId("br"),
          url: ev.label ?? "",
          title: ev.text ?? "",
          image: ev.image?.startsWith("data:image/jpeg;base64,") ? ev.image : undefined,
          status: ev.status ?? "ok",
          note: ev.output || (ev.withheld?.some((w) => w.field === "image") ? "Screenshot not kept after the run." : undefined),
        });
        break;
      }
      case "checkpoint_created": {
        if (ev.run_id && ev.status && ev.status !== "0" && !items.some((i) => i.kind === "changes" && i.runId === ev.run_id)) {
          items.push({ kind: "changes", id: this.localId("chg"), runId: ev.run_id });
        }
        break;
      }
      case "read_only_notice": {
        const text = ev.text || "This chat is read only: nothing on this computer was changed.";
        // "change": a change was asked for or claimed, so offer to allow
        // changes; otherwise a plain question, said quietly (FG-4).
        if (ev.status === "info") items.push({ kind: "status", id: this.localId("s"), text: "Read only · nothing changed", tone: "ai" });
        else items.push({ kind: "readonly", id: this.localId("ro"), text });
        break;
      }
      case "context_compiled": {
        applyContext(items, ev, this.localId("ctx"));
        break;
      }
      case "skill_activated": {
        if (ev.label) items.push({ kind: "skill", id: this.localId("sk"), name: ev.label, hash: ev.skill_hash ?? "" });
        break;
      }
      case "approval_required": {
        if (ev.approval) {
          const a = approvalFromPending({ ...ev.approval, session_id: ev.approval.session_id || sid });
          const known = this.approvals[a.id];
          if (!known) items.push({ kind: "approval", id: this.localId("ap"), approvalId: a.id });
          // A decision may have arrived first (another channel); keep it.
          if (!known || known.state === "pending") this.approvals[a.id] = a;
        }
        break;
      }
      case "approval_decided": {
        const id = ev.approval?.action_id;
        if (id && this.approvals[id]) {
          const st = ev.status === "approved" ? "approved" : ev.status === "rejected" ? "rejected" : "expired";
          this.approvals[id] = { ...this.approvals[id], state: st, decidedBy: ev.decided_by, decidedVia: viaLabel(ev.decided_via), decidedAt: Date.now() };
        }
        break;
      }
      case "run_finished": {
        for (let i = items.length - 1; i >= 0; i--) {
          const it = items[i];
          if (it.kind === "assistant" && it.streaming) items[i] = { ...it, streaming: false };
        }
        if (ev.status === "cancelled") items.push({ kind: "status", id: this.localId("s"), text: "Stopped.", tone: "warning" });
        if (ev.status === "failed") items.push({ kind: "status", id: this.localId("s"), text: "The run failed.", tone: "danger" });
        if (ev.status === "completed") items.push({ kind: "status", id: this.localId("s"), text: "Completed and verified.", tone: "ai" });
        if (ev.status === "partial") items.push({ kind: "status", id: this.localId("s"), text: "Finished, but not verified: treat the result as partial.", tone: "warning" });
        this.running.delete(sid);
        break;
      }
      case "check_result": {
        const passed = ev.status === "passed";
        items.push({
          kind: "status",
          id: this.localId("s"),
          text: passed ? `Check passed: ${ev.label ?? ""}` : `Check failed (${ev.text ?? "attempt"}): ${ev.label ?? ""}`,
          tone: passed ? "ai" : "warning",
        });
        break;
      }
      default:
        return;
    }
    this.setTranscript(sid, items);
  }

  /** Consumes a run stream; on a dropped connection resumes from the last event. */
  private async consume(sid: string, runId: string, body: ReadableStream<Uint8Array>) {
    for await (const frame of readSSE(body)) {
      if (frame.event === "done") {
        this.running.delete(sid);
        this.changed();
        return true;
      }
      try {
        this.apply(sid, JSON.parse(frame.data) as WireEvent);
      } catch {
        /* malformed frame */
      }
    }
    void runId;
    return false;
  }

  private async follow(sid: string, runId: string) {
    let delay = 1000;
    while (this.running.has(sid) && this.runOf[sid] === runId) {
      try {
        const res = await authFetch(`/api/runs/${encodeURIComponent(runId)}/events`, {
          headers: { Accept: "text/event-stream", "Last-Event-ID": String(this.lastSeq[runId] ?? 0) },
        });
        if (res.status === 401 || res.status === 403 || res.status === 404) break;
        if (res.ok && res.body && (await this.consume(sid, runId, res.body))) return;
        delay = 1000;
      } catch {
        /* network drop: retry */
      }
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 10_000);
    }
    this.running.delete(sid);
    this.changed();
  }

  // ---- actions ----
  send = async (sessionId: string | undefined, text: string, opts: SendOptions): Promise<string> => {
    const sid = sessionId ?? newSessionId();
    const prefix = opts.mode === "agent" ? "/agent " : opts.mode === "team" ? "/team " : opts.mode === "research" ? "research " : "";
    this.hydrated.add(sid);
    this.push(sid, { kind: "user", id: this.localId("u"), text, at: Date.now() });
    this.running.add(sid);
    this.changed();
    const res = await authFetch("/api/agents/submit?events=1", {
      method: "POST",
      headers: { "Content-Type": "application/json", Accept: "text/event-stream", "Idempotency-Key": randomHex(12) },
      body: JSON.stringify({
        message: prefix + text,
        session_id: sid,
        ...((opts.mode === "agent" || opts.mode === "team") && opts.check?.trim() ? { check: opts.check.trim() } : {}),
        ...((opts.mode === "agent" || opts.mode === "team") && opts.network ? { network: opts.network } : {}),
        ...(opts.workspace && opts.workspace !== "default" && this.workspaceNames.has(opts.workspace) ? { workspace: opts.workspace } : {}),
        ...(opts.access && !opts.grantId ? { mode: opts.access } : {}),
        ...(opts.grantId ? { grant_id: opts.grantId } : {}),
      }),
    }).catch(() => undefined);
    if (!res || !res.ok || !res.body) {
      this.running.delete(sid);
      const why = !res ? "The server could not be reached." : res.status === 403 ? "You do not have permission to run agents here." : `The server refused the request (${res.status}).`;
      this.push(sid, { kind: "status", id: this.localId("s"), text: why, tone: "danger" });
      return sid;
    }
    const runId = res.headers.get("X-Gubern-Run-Id") ?? "";
    this.runOf[sid] = runId;
    void this.consume(sid, runId, res.body).then((finished) => {
      if (!finished && runId) void this.follow(sid, runId);
    });
    return sid;
  };

  runChanges = async (runId: string): Promise<RunCheckpoint[]> =>
    (await apiJSON<{ checkpoints: RunCheckpoint[] }>(`/api/runs/${encodeURIComponent(runId)}/changes`)).checkpoints;

  runDiff = async (runId: string, step: number): Promise<string> =>
    (await apiJSON<{ diff: string }>(`/api/runs/${encodeURIComponent(runId)}/changes/${step}`)).diff;

  restoreRun = async (runId: string, step: number, files?: string[]) => {
    const b = await apiJSON<{ approval_id: string; files: string[] }>(`/api/runs/${encodeURIComponent(runId)}/restore`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(files?.length ? { step, files } : { step }),
    });
    this.changed();
    return { approvalId: b.approval_id, files: b.files };
  };

  resumeRun = async (sid: string, fromRunId: string): Promise<void> => {
    this.setTranscript(
      sid,
      (this.transcripts[sid] ?? []).filter((i) => !(i.kind === "interrupted" && i.runId === fromRunId)),
    );
    this.running.add(sid);
    this.changed();
    const res = await authFetch(`/api/runs/${encodeURIComponent(fromRunId)}/resume`, {
      method: "POST",
      headers: { Accept: "text/event-stream" },
    }).catch(() => undefined);
    if (!res || !res.ok || !res.body) {
      this.running.delete(sid);
      let why = "The server could not be reached.";
      if (res) {
        const body = (await res.json().catch(() => ({}))) as { error?: string };
        why = res.status === 409 ? `That run can no longer be resumed: ${body.error ?? "conflict"}.` : `The server refused (${res.status}).`;
      }
      this.push(sid, { kind: "status", id: this.localId("s"), text: why, tone: "danger" });
      return;
    }
    const runId = res.headers.get("X-Gubern-Run-Id") ?? "";
    this.runOf[sid] = runId;
    void this.consume(sid, runId, res.body).then((finished) => {
      if (!finished && runId) void this.follow(sid, runId);
    });
  };

  stop = (sid: string) => {
    const runId = this.runOf[sid];
    if (runId) void authFetch(`/api/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST" });
  };

  decide = async (approvalId: string, approve: boolean): Promise<void> => {
    let a = this.approvals[approvalId];
    if (!a || !a.actionHash) {
      a = approvalFromWire(await apiJSON<WireApproval>(`/api/approvals/${encodeURIComponent(approvalId)}`));
    }
    try {
      const res = await apiJSON<{ approval: WireApproval }>(`/api/approvals/${encodeURIComponent(approvalId)}/decision`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ approved: approve, action_hash: a.actionHash, via: "dashboard" }),
      });
      this.approvals[approvalId] = approvalFromWire(res.approval);
      this.changed();
    } catch (e) {
      // Someone else decided first, it expired, or it changed: show the truth.
      try {
        this.approvals[approvalId] = approvalFromWire(await apiJSON<WireApproval>(`/api/approvals/${encodeURIComponent(approvalId)}`));
        this.changed();
      } catch {
        /* ignore */
      }
      if (e instanceof HttpError && e.status === 409) return;
      throw e;
    }
  };

  answer = () => undefined;
  skipQuestion = () => undefined;

  rename = (sid: string, title: string) => {
    const p = prefs.read();
    p.titles[sid] = title;
    prefs.write(p);
    this.changed();
  };
  setPinned = (sid: string, pinned: boolean) => {
    const p = prefs.read();
    p.pinned = pinned ? [...new Set([...p.pinned, sid])] : p.pinned.filter((x) => x !== sid);
    prefs.write(p);
    this.changed();
  };
  remove = (sid: string) => {
    const p = prefs.read();
    p.removed = [...new Set([...p.removed, sid])];
    prefs.write(p);
    this.changed();
  };
}

export const httpClient: GubernClient = new HttpClient();

/** A Forge job as GET /api/forge/jobs returns it (the fields Outputs uses). */
export interface WireForgeJob {
  id: string;
  message: string;
  state: string;
  session_id?: string;
  created_at?: string;
  updated_at?: string;
}

/** Outputs from research reports and Forge jobs, newest first. Every time
 * shown is one the server recorded: a job without one is left out rather
 * than given an invented time. */
export function outputsFromWire(jobs: WireForgeJob[], reports: { title: string; file_path: string; saved_at: string }[]): Output[] {
  const out: Output[] = reports.map((r) => ({ id: `report:${r.file_path}`, title: r.title, type: "report" as const, at: ms(r.saved_at) }));
  for (const j of jobs) {
    const at = Date.parse(j.updated_at || j.created_at || "");
    if (!Number.isFinite(at) || at <= 0) continue;
    out.push({
      id: `job:${j.id}`,
      title: `Forge: ${j.message.slice(0, 60)} (${j.state})`,
      type: "build",
      at,
      sessionId: j.session_id || undefined,
    });
  }
  return out.sort((a, b) => b.at - a.at);
}
