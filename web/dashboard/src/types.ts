// TypeScript types mirroring Gubern's Go management API responses.

/** Measured requests over the last few minutes (api.TrafficSummary). The
 * times are absent when there were no requests to measure. */
export interface TrafficSummary {
  window_seconds: number;
  requests: number;
  errors: number;
  p50_ms?: number;
  p95_ms?: number;
}

/** "142 ms", "2.1 s". */
export function formatMs(ms: number): string {
  return ms >= 1000 ? `${(ms / 1000).toFixed(ms >= 10000 ? 0 : 1)} s` : `${Math.round(ms)} ms`;
}

// RouteHealth mirrors api.RouteHealth (GET /api/routes).
export interface RouteHealth {
  name: string;
  protocol: string;
  listen: string;
  active: number;
  /** HTTP routes: each backend's state from the proxy's health tracking. */
  backends?: BackendHealth[];
  /** HTTP routes: measured traffic over the recent window. */
  traffic?: TrafficSummary;
}

// BackendHealth mirrors api.BackendHealth.
export interface BackendHealth {
  addr: string;
  state: "healthy" | "degraded" | "ejected" | "half-open" | "down";
  consecutive_failures: number;
  ejections?: number;
  ejected_until?: string;
  last_error?: string;
  traffic?: TrafficSummary;
}

/** A route's overall health from its backends: all fine, some out, all out,
 * or unknown (no backend data, e.g. tcp/udp routes). */
export function routeHealthLevel(r: RouteHealth): "green" | "amber" | "red" | "gray" {
  const bs = r.backends ?? [];
  if (bs.length === 0) return "gray";
  const out = bs.filter((b) => b.state === "ejected" || b.state === "down").length;
  if (out === bs.length) return "red";
  if (out > 0 || bs.some((b) => b.state !== "healthy")) return "amber";
  return "green";
}

// HealthResponse mirrors api.healthResponse (GET /health).
export interface HealthResponse {
  status: string;
  version: string;
  config_hash: string;
  cluster_name: string;
  uptime: string;
  routes?: RouteHealth[];
}

// StatusInfo mirrors api.StatusInfo (GET /api/status).
export interface StatusInfo {
  node_id: string;
  trust_domain: string;
  tls_provider: string;
  secret_backend: string;
  policy_default: boolean;
  plugin_count: number;
  audit_entry_count: number;
  cluster_name: string;
  version: string;
}

// AuditEntry mirrors audit.Entry (GET /api/audit entries[]).
export interface AuditEntry {
  seq: number;
  timestamp: string;
  actor: string;
  action: string;
  resource: string;
  detail?: Record<string, unknown>;
  hash: string;
}

// ClusterInfo is a derived view of cluster state for the UI.
export interface ClusterInfo {
  name: string;
  nodes: NodeInfo[];
}

// NodeInfo describes a single cluster node for the Nodes page.
export interface NodeInfo {
  id: string;
  status: "running" | "stopped";
  leader: boolean;
  protocols: string[];
  uptime: string;
}

// HealingStatus mirrors GET /api/healing/status (M14 self-healing).
export interface HealingCheck {
  name: string;
  healthy: boolean;
  latency_ms: number;
  last_check: string;
  consecutive_failures: number;
}
export interface HealingSLOAlert {
  route_name: string;
  target: number;
  current: number;
  burn_rate: number;
  alert_level: string;
}
export interface HealingStatus {
  healthy: boolean;
  checks: HealingCheck[];
  slo_alerts: HealingSLOAlert[];
  recovery_stats: { total_events: number; actions_executed: number };
}

// TeamAgent mirrors api.TeamAgentInfo (GET /api/team/agents).
export interface TeamAgent {
  id: string;
  name: string;
  role: string;
  status: string;
  capabilities?: string[];
}

// AgentCatalogEntry mirrors GET /api/agents/catalog entries.
export interface AgentCatalogEntry {
  id: string;
  name: string;
  role: string;
  description?: string;
  version?: string;
  capabilities?: string[];
  tools?: string[];
  permission_profile?: string;
  eval_notes?: string;
}

// OrchRun mirrors api.OrchRunSummary — recent runs including done/failed.
export interface OrchRun {
  id: string;
  goal: string;
  session_id: string;
  status: string;
}

// OrchTask mirrors api.OrchTaskInfo (GET /api/orchestration/runs/{id}/tasks).
export interface OrchTask {
  id: string;
  name: string;
  agent_type: string;
  input?: string;
  depends_on?: string[];
  state: string;
  result?: string;
  error?: string;
  meta?: Record<string, unknown>;
  max_attempts?: number;
  attempts?: number;
  verification_criteria?: string;
  started_at?: string;
  finished_at?: string;
}
