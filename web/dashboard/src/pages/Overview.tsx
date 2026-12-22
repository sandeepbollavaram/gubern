import {
  BarChart,
  Bar,
  XAxis,
  YAxis,
  ResponsiveContainer,
  Cell,
  Tooltip,
  CartesianGrid,
} from "recharts";
import { StatCard } from "../components/ui/StatCard";
import { MetricCard } from "../components/ui/MetricCard";
import { RouteBadge } from "../components/ui/RouteBadge";
import { StatusDot } from "../components/ui/StatusDot";
import { useHealth, useStatus, useAudit, useRoutes, useSpendHistory } from "../lib/hooks";
import { formatMs } from "../types";

// relTime renders an ISO timestamp as a compact relative string.
function relTime(iso: string): string {
  const secs = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
  if (secs < 60) return "just now";
  if (secs < 3600) return `${Math.floor(secs / 60)}m ago`;
  if (secs < 86400) return `${Math.floor(secs / 3600)}h ago`;
  return `${Math.floor(secs / 86400)}d ago`;
}

export function Overview() {
  const { data: health } = useHealth();
  const { data: status } = useStatus();
  const { data: auditEntries = [] } = useAudit(8);
  const { routes } = useRoutes();
  const { data: spend, isError: spendError } = useSpendHistory(7);
  const activeConns = routes.reduce((sum, r) => sum + r.active, 0);
  const mtlsOn = Boolean(status?.trust_domain);
  // Everything below is measured: the routes' own requests over the last
  // five minutes, and the AI spend the server recorded per day.
  const measured = routes.filter((r) => r.traffic);
  const requests = measured.reduce((n, r) => n + (r.traffic?.requests ?? 0), 0);
  const errors = measured.reduce((n, r) => n + (r.traffic?.errors ?? 0), 0);
  const slowest = measured.reduce<{ name: string; p95: number } | null>(
    (m, r) => (r.traffic?.p95_ms != null && (!m || r.traffic.p95_ms > m.p95) ? { name: r.name, p95: r.traffic.p95_ms } : m),
    null,
  );
  const days = (spend ?? []).map((d, i, all) => ({
    day: i === all.length - 1 ? "Today" : new Date(d.date + "T12:00:00").toLocaleDateString(undefined, { weekday: "short" }),
    usd: d.usd,
    requests: d.requests,
  }));
  const week = days.reduce((s, d) => s + d.usd, 0);

  return (
    <div className="space-y-6">
      {/* Stat cards: measured over the last five minutes */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <StatCard label="Requests, 5 min" value={measured.length ? requests.toLocaleString() : "—"} />
        <StatCard label="Slowest p95" value={slowest ? `${formatMs(slowest.p95)} · ${slowest.name}` : "—"} />
        <StatCard label="Active connections" value={activeConns} />
        <StatCard label="Error rate, 5 min" value={requests > 0 ? `${((errors / requests) * 100).toFixed(1)}%` : "—"} />
      </div>

      {/* AI spend per day, as the server recorded it */}
      <div className="rounded-xl border border-border bg-card p-4">
        <div className="mb-3 flex items-baseline justify-between text-sm font-medium text-muted-foreground">
          <span>AI spend · last 7 days</span>
          {days.length > 0 && <span className="font-mono text-secondary-foreground">${week.toFixed(2)}</span>}
        </div>
        {spendError ? (
          <p className="text-sm text-muted">Spend history isn't available from this server.</p>
        ) : days.every((d) => d.usd === 0 && d.requests === 0) ? (
          // Nothing recorded yet: say so rather than draw empty axes (M-8).
          <p className="text-sm text-muted">No AI requests recorded in the last 7 days.</p>
        ) : (
          <div className="h-56">
            <ResponsiveContainer width="100%" height="100%">
              <BarChart data={days}>
                <CartesianGrid vertical={false} stroke="hsl(var(--border))" />
                <XAxis dataKey="day" tick={{ fontSize: 11, fill: "hsl(var(--muted))" }} axisLine={false} tickLine={false} />
                <YAxis tick={{ fontSize: 11, fill: "hsl(var(--muted))" }} width={44} axisLine={false} tickLine={false} tickFormatter={(v: number) => `$${v.toFixed(2)}`} />
                <Tooltip
                  cursor={{ fill: "hsl(var(--surface-2))" }}
                  contentStyle={{ background: "hsl(var(--surface-3))", border: "1px solid hsl(var(--border))", borderRadius: 10, fontSize: 12 }}
                  formatter={(v) => [`$${Number(v).toFixed(2)}`, "Spend"]}
                />
                <Bar dataKey="usd" radius={[4, 4, 0, 0]} animationDuration={360}>
                  {days.map((_, i) => (
                    <Cell key={i} fill={i === days.length - 1 ? "hsl(var(--primary))" : "hsl(var(--primary) / 0.55)"} />
                  ))}
                </Bar>
              </BarChart>
            </ResponsiveContainer>
          </div>
        )}
      </div>

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
        {/* Cluster nodes */}
        <div className="rounded-xl border border-border bg-card p-4">
          <div className="mb-3 text-sm font-medium text-muted-foreground">Cluster nodes</div>
          <div className="space-y-3">
            <div className="flex items-center justify-between text-sm">
              <div className="flex items-center gap-2">
                <StatusDot status={health ? "green" : "gray"} />
                <span className="font-medium">{status?.node_id || health?.cluster_name || "—"}</span>
              </div>
              <div className="font-mono text-muted-foreground">{health ? `${health.version} · up ${health.uptime}` : "—"}</div>
            </div>
          </div>
        </div>

        {/* Active routes */}
        <div className="rounded-xl border border-border bg-card p-4">
          <div className="mb-3 text-sm font-medium text-muted-foreground">Active routes</div>
          {routes.length === 0 ? (
            <div className="text-sm text-muted-foreground">No routes configured.</div>
          ) : (
            <div className="space-y-2">
              {routes.map((r) => (
                <div key={r.name} className="flex items-center justify-between text-sm">
                  <div className="flex items-center gap-2">
                    <RouteBadge protocol={r.protocol} />
                    <span className="font-medium">{r.name}</span>
                  </div>
                  <span className="font-mono text-muted-foreground">
                    {r.active} active{r.traffic?.p95_ms != null ? ` · p95 ${formatMs(r.traffic.p95_ms)}` : ""}
                  </span>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>

      {/* Recent events — live audit log */}
      <div className="rounded-xl border border-border bg-card p-4">
        <div className="mb-3 text-sm font-medium text-muted-foreground">Recent events</div>
        {auditEntries.length === 0 ? (
          <div className="text-sm text-muted-foreground">No recent events.</div>
        ) : (
          <div className="space-y-2">
            {auditEntries.map((e) => (
              <div key={e.seq} className="flex items-center gap-3 text-sm">
                <StatusDot status="green" />
                <span>
                  <span className="font-medium">{e.action}</span>
                  <span className="text-muted-foreground"> · {e.resource}</span>
                </span>
                <span className="ml-auto text-xs text-muted-foreground">{relTime(e.timestamp)}</span>
              </div>
            ))}
          </div>
        )}
      </div>

      {/* Security snapshot — live status */}
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <MetricCard label="TLS provider" value={status?.tls_provider ?? "—"} />
        <MetricCard label="Audit entries" value={status ? String(status.audit_entry_count) : "—"} />
        <MetricCard label="mTLS status" value={mtlsOn ? "on" : "off"} />
        <MetricCard label="Plugins" value={status ? String(status.plugin_count) : "—"} />
      </div>
    </div>
  );
}
