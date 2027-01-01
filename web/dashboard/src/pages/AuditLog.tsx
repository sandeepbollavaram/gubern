import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ShieldCheck } from "lucide-react";
import { authFetch } from "../data/auth";
import { auditQuery, verifyMessage, type AuditFilter } from "../lib/audit";

interface AuditEntry {
  seq: number;
  timestamp: string;
  actor: string;
  action: string;
  resource: string;
  detail?: Record<string, unknown>;
}

async function fetchAudit(f: AuditFilter): Promise<AuditEntry[]> {
  const path = auditQuery(f);
  const res = await authFetch(path);
  if (!res.ok) throw new Error(`${path} returned ${res.status}`);
  const body = (await res.json()) as { entries?: AuditEntry[] };
  return body.entries ?? [];
}

export function AuditLog() {
  const [verifyMsg, setVerifyMsg] = useState("");
  const [filter, setFilter] = useState<AuditFilter>({ actor: "", action: "", since: "" });
  const { data: entries = [], isError, error } = useQuery({
    queryKey: ["audit", filter],
    queryFn: () => fetchAudit(filter),
  });

  const verify = async () => {
    const res = await authFetch("/api/audit/verify", { method: "POST" });
    let body: { valid?: boolean; error?: string } | null = null;
    try {
      body = (await res.json()) as { valid?: boolean; error?: string };
    } catch {
      /* not JSON */
    }
    setVerifyMsg(verifyMessage(res.status, body));
  };

  const input = "rounded-md border border-border bg-card px-3 py-1.5 text-sm";
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-3">
        <input
          placeholder="Actor"
          aria-label="Filter by actor"
          value={filter.actor}
          onChange={(e) => setFilter({ ...filter, actor: e.target.value })}
          className={input}
        />
        <input
          placeholder="Action"
          aria-label="Filter by action"
          value={filter.action}
          onChange={(e) => setFilter({ ...filter, action: e.target.value })}
          className={input}
        />
        <input
          type="date"
          aria-label="Entries since"
          value={filter.since}
          onChange={(e) => setFilter({ ...filter, since: e.target.value })}
          className={input}
        />
        <div className="ml-auto flex gap-2">
          <button
            onClick={verify}
            className="inline-flex items-center gap-1 rounded-md border border-border px-3 py-1.5 text-sm hover:bg-accent"
          >
            <ShieldCheck size={16} /> Verify integrity
          </button>
        </div>
      </div>

      {verifyMsg && <div className="rounded-md border border-border bg-card px-3 py-2 text-sm">{verifyMsg}</div>}

      {isError ? (
        <div role="alert" className="rounded-xl border border-danger/40 bg-card p-4 text-sm text-danger">
          Couldn't load the audit log: {(error as Error).message}
        </div>
      ) : entries.length === 0 ? (
        <div className="rounded-xl border border-border bg-card p-8 text-center text-muted-foreground">No audit entries match.</div>
      ) : (
        <div className="overflow-hidden rounded-lg border border-border">
          <table className="w-full text-sm">
            <thead className="bg-muted/40 text-left text-xs uppercase text-muted-foreground">
              <tr>
                <th className="px-3 py-2">Seq</th>
                <th className="px-3 py-2">Time</th>
                <th className="px-3 py-2">Actor</th>
                <th className="px-3 py-2">Action</th>
                <th className="px-3 py-2">Resource</th>
              </tr>
            </thead>
            <tbody>
              {entries.map((e, i) => (
                <tr key={`${e.seq}-${i}`} className="border-t border-border">
                  <td className="px-3 py-2 font-mono">{e.seq}</td>
                  <td className="px-3 py-2 text-muted-foreground">{e.timestamp}</td>
                  <td className="px-3 py-2">{e.actor}</td>
                  <td className="px-3 py-2 font-mono">{e.action}</td>
                  <td className="px-3 py-2">{e.resource}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
