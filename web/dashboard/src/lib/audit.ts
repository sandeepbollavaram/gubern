// Helpers for the audit log page (src/pages/AuditLog.tsx), kept apart from
// the component so they can be tested and fast refresh keeps working.

export interface AuditFilter {
  actor: string;
  action: string;
  since: string; // yyyy-mm-dd from the date input, or ""
}

// auditQuery builds GET /api/audit's query from the filter; the server applies
// actor, action and since (RFC 3339).
export function auditQuery(f: AuditFilter, limit = 100): string {
  const q = new URLSearchParams({ limit: String(limit) });
  if (f.actor.trim()) q.set("actor", f.actor.trim());
  if (f.action.trim()) q.set("action", f.action.trim());
  if (f.since) q.set("since", new Date(`${f.since}T00:00:00`).toISOString());
  return `/api/audit?${q.toString()}`;
}

// verifyMessage turns POST /api/audit/verify's answer into what the person
// sees. A chain that doesn't verify is reported in the server's own words
// ("cannot be verified with this key" is not an accusation of tampering), and
// a request that failed is reported as a failed request, not as a verdict.
export function verifyMessage(status: number, body: { valid?: boolean; error?: string } | null): string {
  if (body && typeof body.valid === "boolean") {
    return body.valid ? "Audit chain verified." : `Not verified: ${body.error ?? "the chain does not verify"}`;
  }
  return `Couldn't run verification (${status}${body?.error ? `: ${body.error}` : ""}).`;
}
