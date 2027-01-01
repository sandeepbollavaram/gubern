import type { RouteHealth } from "../../types";
import { formatMs } from "../../types";
import { routeHealthLevel } from "../../types";

function healthTitle(r: RouteHealth): string {
  const bs = r.backends ?? [];
  if (bs.length === 0) return "No backend health data for this route";
  const out = bs.filter((b) => b.state === "ejected" || b.state === "down").length;
  return out === 0 ? `${bs.length} of ${bs.length} backends in rotation` : `${bs.length - out} of ${bs.length} backends in rotation`;
}
import { ProtocolBadge } from "./ProtocolBadge";
import { StatusDot } from "../ui/StatusDot";

interface Props {
  routes: RouteHealth[];
  onRowClick: (route: RouteHealth) => void;
}

// RouteTable renders the routes list with their measured traffic. Routes are
// edited in gubern.cue (or the Route builder); a click opens the details.
export function RouteTable({ routes, onRowClick }: Props) {
  if (routes.length === 0) {
    return (
      <div className="rounded-xl border border-border bg-card p-8 text-center text-muted-foreground">
        No routes match the current filter.
      </div>
    );
  }
  return (
    <div className="overflow-hidden rounded-lg border border-border">
      <table className="w-full text-sm">
        <thead className="bg-muted/40 text-left text-xs uppercase tracking-wide text-muted-foreground">
          <tr>
            <th className="px-4 py-2">Name</th>
            <th className="px-4 py-2">Protocol</th>
            <th className="px-4 py-2">Listen</th>
            <th className="px-4 py-2">Active conns</th>
            <th className="px-4 py-2" title="95th percentile response time, last 5 minutes">p95</th>
            <th className="px-4 py-2" title="Failed requests, last 5 minutes">Errors</th>
            <th className="px-4 py-2">Health</th>
          </tr>
        </thead>
        <tbody>
          {routes.map((r) => (
            <tr
              key={r.name}
              onClick={() => onRowClick(r)}
              className="cursor-pointer border-t border-border hover:bg-accent/40"
            >
              <td className="px-4 py-2 font-medium">{r.name}</td>
              <td className="px-4 py-2">
                <ProtocolBadge protocol={r.protocol} />
              </td>
              <td className="px-4 py-2 font-mono text-muted-foreground">{r.listen}</td>
              <td className="px-4 py-2">{r.active}</td>
              <td className="px-4 py-2 font-mono text-secondary-foreground">{r.traffic?.p95_ms != null ? formatMs(r.traffic.p95_ms) : "–"}</td>
              <td className={`px-4 py-2 font-mono ${r.traffic && r.traffic.errors > 0 ? "text-warning-text" : "text-secondary-foreground"}`}>
                {r.traffic && r.traffic.requests > 0 ? `${((r.traffic.errors / r.traffic.requests) * 100).toFixed(1)}%` : "–"}
              </td>
              <td className="px-4 py-2" title={healthTitle(r)}>
                <StatusDot status={routeHealthLevel(r)} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
