import { useCallback, useEffect, useState } from "react";
import { AlertTriangle, CheckCircle2, ChevronDown, ChevronRight, Clock, OctagonX, ShieldCheck, Zap } from "lucide-react";
import { useNavigate } from "react-router";
import {
  createGrant,
  getAutonomy,
  listGrants,
  renewGrant,
  reviewGrant,
  revokeGrant,
  setLevel,
  type AutonomyView,
  type Capabilities,
  type Grant,
  type GrantDraft,
  type Level,
} from "../../data/autonomy";
import { client, useAutoApprove, usingMock } from "../../data/client";
import { Button, Dialog } from "../../ui/primitives";
import { useUIStore } from "../../store";
import { cx } from "../../ui/util";

// The autonomy card (owner decision Q-4). Everything it shows comes from
// the server: the effective level, what it lets the model do, the
// envelope of an authorized run, and the stop and approval state. Raising
// a level shows what the new level allows (computed by the server) and
// asks for confirmation; L3 and L4 show their whole envelope before they
// are created.

const SOURCE: Record<string, string> = {
  chat: "set for this chat",
  person: "your default for new chats",
  server: "this server's default",
  grant: "an authorized run",
};

function CapList({ title, items, tone, open: initial }: { title: string; items: string[]; tone: "ok" | "warn" | "muted"; open?: boolean }) {
  const [open, setOpen] = useState(!!initial);
  return (
    <div className="rounded border border-border">
      <button
        type="button"
        onClick={() => setOpen(!open)}
        aria-expanded={open}
        className="flex w-full cursor-pointer items-center gap-2 px-3 py-2 text-left text-[13px] hover:bg-accent"
      >
        {open ? <ChevronDown className="h-3.5 w-3.5" aria-hidden /> : <ChevronRight className="h-3.5 w-3.5" aria-hidden />}
        <span className={cx("font-medium", tone === "ok" && "text-success", tone === "warn" && "text-warning")}>{title}</span>
        <span className="ml-auto text-muted">{items.length}</span>
      </button>
      {open && (
        <div className="flex flex-wrap gap-1 border-t border-border px-3 py-2">
          {items.length === 0 ? (
            <span className="text-[12px] text-muted">None</span>
          ) : (
            items.map((t) => (
              <code key={t} className="rounded bg-surface-2 px-1.5 py-0.5 text-[12px]">
                {t}
              </code>
            ))
          )}
        </div>
      )}
    </div>
  );
}

function CapView({ caps }: { caps: Capabilities }) {
  return (
    <div className="space-y-2">
      <CapList title="Runs without asking" items={caps.free} tone="ok" />
      <CapList title="Asks you first" items={caps.approval} tone="warn" open={caps.approval.length > 0 && caps.approval.length < 12} />
      <CapList title="Never at this level" items={caps.prohibited} tone="muted" />
      {caps.commands && caps.commands.length > 0 && (
        <p className="text-[12px] text-muted">
          Pre-authorized commands:{" "}
          {caps.commands.map((c) => (
            <code key={c} className="mr-1 rounded bg-surface-2 px-1">
              {c}
            </code>
          ))}
        </p>
      )}
      <ul className="list-disc space-y-1 pl-5 text-[12px] text-secondary-foreground">
        {caps.notes.map((n) => (
          <li key={n}>{n}</li>
        ))}
      </ul>
    </div>
  );
}

function Envelope({ g }: { g: Grant }) {
  const rows: [string, string][] = [
    ["Task", g.task],
    ["Workspace", g.workspace || "the server's default"],
    ["Operations", g.operations.join(", ")],
    ["Network", g.network],
    ["Token budget", g.token_budget.toLocaleString()],
    ["Model turns", String(g.max_steps)],
    ["Delegation", `depth ${g.max_depth}, ${g.max_fanout} per parent`],
    ["Verification", g.check || "none"],
    ["Ends", new Date(g.expires_at).toLocaleString()],
  ];
  if (g.level === "L4")
    rows.push([
      "Starts",
      g.trigger === "file"
        ? `when files in ${g.watch} change, up to ${g.max_retries ?? 0} retries`
        : g.trigger === "git"
          ? `when ${(g.watch ?? "").replace(/^git:/, "")} gets a new commit, up to ${g.max_retries ?? 0} retries`
          : `every ${g.interval_minutes} min, up to ${g.max_retries ?? 0} retries`,
    ]);
  return (
    <table className="w-full text-[13px]">
      <tbody>
        {rows.map(([k, v]) => (
          <tr key={k} className="border-b border-border last:border-0">
            <td className="w-32 py-1 pr-3 align-top text-muted">{k}</td>
            <td className="py-1 font-mono text-[12px]">{v}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function GrantForm({ sessionId, level, tools, onDone }: { sessionId: string; level: "L3" | "L4"; tools: string[]; onDone: (g: Grant) => void }) {
  const [d, setD] = useState<GrantDraft>({
    level,
    session_id: sessionId,
    task: "",
    operations: [],
    commands: [],
    network: "off",
    token_budget: 100_000,
    max_steps: 10,
    max_depth: 0,
    max_fanout: 0,
    minutes: 30,
    days: 7,
    interval_minutes: 60,
    max_retries: 1,
  });
  // How an L4 automation starts: on an interval, or when files change in a
  // folder of a workspace (E6 stage 2).
  const [starts, setStarts] = useState<"interval" | "file" | "git">("interval");
  const [review, setReview] = useState<{ grant: Grant; capabilities: Capabilities } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const num = (k: keyof GrantDraft) => (e: React.ChangeEvent<HTMLInputElement>) => setD({ ...d, [k]: Number(e.target.value) });
  // Only the fields of this level go to the server: an L3 run has a time
  // limit and no schedule; an L4 schedule has an interval, days and retries.
  const payload = (): GrantDraft =>
    level === "L3"
      ? { ...d, interval_minutes: undefined, days: undefined, max_retries: undefined, event_source: undefined, watch: undefined }
      : starts !== "interval"
        ? { ...d, minutes: undefined, interval_minutes: undefined, event_source: starts }
        : { ...d, minutes: undefined, event_source: undefined, watch: undefined };
  const doReview = async () => {
    setBusy(true);
    setError("");
    const r = await reviewGrant(payload());
    setBusy(false);
    if (r.ok) setReview({ grant: r.grant, capabilities: r.capabilities });
    else setError(r.message);
  };
  const doCreate = async () => {
    setBusy(true);
    const r = await createGrant(payload());
    setBusy(false);
    if (r.ok) onDone(r.grant);
    else setError(r.message);
  };
  if (review) {
    return (
      <div className="space-y-3">
        <p className="text-sm font-semibold">Review the authorization</p>
        <Envelope g={review.grant} />
        <CapView caps={review.capabilities} />
        {error && <p role="alert" className="text-[13px] text-danger">{error}</p>}
        <div className="flex gap-2">
          <Button variant="ghost" onClick={() => setReview(null)}>
            Back
          </Button>
          <Button variant="danger" busy={busy} onClick={() => void doCreate()}>
            {level === "L3" ? "Authorize this run" : "Authorize this schedule"}
          </Button>
        </div>
      </div>
    );
  }
  const field = "h-8 w-full rounded border border-border bg-background px-2 text-[13px]";
  return (
    <div className="space-y-3 text-[13px]">
      <label className="block">
        <span className="text-muted">Task (the run may do only this)</span>
        <textarea value={d.task} onChange={(e) => setD({ ...d, task: e.target.value })} className="mt-1 h-20 w-full rounded border border-border bg-background p-2" aria-label="Task" />
      </label>
      <fieldset>
        <legend className="text-muted">Operations it may run without asking (high-risk ones still ask you)</legend>
        <div className="mt-1 flex max-h-32 flex-wrap gap-x-3 gap-y-1 overflow-y-auto">
          {tools.map((t) => (
            <label key={t} className="flex items-center gap-1">
              <input
                type="checkbox"
                checked={d.operations.includes(t)}
                onChange={(e) => setD({ ...d, operations: e.target.checked ? [...d.operations, t] : d.operations.filter((x) => x !== t) })}
              />
              <code className="text-[12px]">{t}</code>
            </label>
          ))}
        </div>
      </fieldset>
      <label className="block">
        <span className="text-muted">Exact commands it may run without asking (one per line)</span>
        <textarea
          value={d.commands.join("\n")}
          onChange={(e) => setD({ ...d, commands: e.target.value.split("\n").map((s) => s.trim()).filter(Boolean) })}
          className="mt-1 h-14 w-full rounded border border-border bg-background p-2 font-mono"
          aria-label="Pre-authorized commands"
        />
      </label>
      <div className="grid grid-cols-2 gap-2 sm:grid-cols-3">
        <label>
          <span className="text-muted">Token budget</span>
          <input type="number" value={d.token_budget} onChange={num("token_budget")} className={field} />
        </label>
        <label>
          <span className="text-muted">Model turns</span>
          <input type="number" value={d.max_steps} onChange={num("max_steps")} className={field} />
        </label>
        <label>
          <span className="text-muted">Child depth</span>
          <input type="number" value={d.max_depth} onChange={num("max_depth")} className={field} />
        </label>
        <label>
          <span className="text-muted">Children per parent</span>
          <input type="number" value={d.max_fanout} onChange={num("max_fanout")} className={field} />
        </label>
        <label>
          <span className="text-muted">Network</span>
          <select value={d.network} onChange={(e) => setD({ ...d, network: e.target.value as "on" | "off" })} className={field}>
            <option value="off">off</option>
            <option value="on">on</option>
          </select>
        </label>
        {level === "L3" ? (
          <label>
            <span className="text-muted">Time limit (minutes)</span>
            <input type="number" value={d.minutes} onChange={num("minutes")} className={field} />
          </label>
        ) : (
          <>
            <label>
              <span className="text-muted">Starts</span>
              <select value={starts} onChange={(e) => setStarts(e.target.value as "interval" | "file" | "git")} className={field}>
                <option value="interval">on a schedule</option>
                <option value="file">when files change</option>
                <option value="git">when a branch gets a commit</option>
              </select>
            </label>
            {starts === "interval" ? (
              <label>
                <span className="text-muted">Every (minutes)</span>
                <input type="number" value={d.interval_minutes} onChange={num("interval_minutes")} className={field} />
              </label>
            ) : (
              <>
                <label>
                  <span className="text-muted">Workspace</span>
                  <input value={d.workspace ?? ""} onChange={(e) => setD({ ...d, workspace: e.target.value })} placeholder="default" className={field} />
                </label>
                <label>
                  <span className="text-muted">{starts === "git" ? "Branch" : "Watch (folder or *.ext in it)"}</span>
                  <input
                    value={d.watch ?? ""}
                    onChange={(e) => setD({ ...d, watch: e.target.value })}
                    placeholder={starts === "git" ? "main" : "inbox"}
                    className={field}
                  />
                </label>
              </>
            )}
            <label>
              <span className="text-muted">For (days)</span>
              <input type="number" value={d.days} onChange={num("days")} className={field} />
            </label>
            <label>
              <span className="text-muted">Retries</span>
              <input type="number" value={d.max_retries} onChange={num("max_retries")} className={field} />
            </label>
          </>
        )}
      </div>
      <label className="block">
        <span className="text-muted">Verification command (optional; must pass for the run to count as done)</span>
        <input value={d.check ?? ""} onChange={(e) => setD({ ...d, check: e.target.value || undefined })} className={cx(field, "font-mono")} />
      </label>
      {error && (
        <p role="alert" className="text-danger">
          {error}
        </p>
      )}
      <Button variant="primary" busy={busy} disabled={!d.task.trim() || d.operations.length === 0} onClick={() => void doReview()}>
        Review…
      </Button>
    </div>
  );
}

/** The card, for one chat. */
export function AutonomyCard({ sessionId }: { sessionId: string }) {
  const [view, setView] = useState<AutonomyView | null>(null);
  const [grants, setGrants] = useState<Grant[]>([]);
  const [error, setError] = useState("");
  const [confirm, setConfirm] = useState<{ level: Level; caps: Capabilities } | null>(null);
  const [form, setForm] = useState<"L3" | "L4" | null>(null);
  const [busy, setBusy] = useState(false);
  const { data: auto } = useAutoApprove();
  const toast = useUIStore((s) => s.toast);
  const navigate = useNavigate();

  // Reloads bump a counter; the effect does the fetching.
  const [nonce, setNonce] = useState(0);
  const load = useCallback(async () => setNonce((n) => n + 1), []);
  useEffect(() => {
    let live = true;
    Promise.all([getAutonomy(sessionId), listGrants().catch(() => [] as Grant[])])
      .then(([v, gs]) => {
        if (!live) return;
        setError("");
        setView(v);
        setGrants(gs.filter((g) => g.session_id === sessionId));
      })
      .catch(() => live && setError("The autonomy settings couldn't be loaded."));
    return () => {
      live = false;
    };
  }, [sessionId, nonce]);

  if (usingMock) return null;
  if (error) {
    return (
      <p role="alert" className="text-[13px] text-danger">
        {error}{" "}
        <button type="button" className="underline" onClick={() => void load()}>
          Retry
        </button>
      </p>
    );
  }
  if (!view) return <p className="text-[13px] text-muted">Loading the autonomy level…</p>;

  const allTools = [...view.capabilities.free, ...view.capabilities.approval, ...view.capabilities.prohibited].sort();
  const current = Number(view.level.slice(1));
  const pick = async (lvl: Level) => {
    const target = Number(lvl.slice(1));
    if (target === current) return;
    setBusy(true);
    try {
      if (target > current) {
        const pv = await getAutonomy(sessionId, { preview: lvl });
        if (pv.preview) setConfirm({ level: lvl, caps: pv.preview });
        return;
      }
      const r = await setLevel(sessionId, lvl, false);
      if (r.ok) {
        toast({ text: `This chat is now ${lvl}.`, tone: "success" });
        await load();
      } else toast({ text: r.message, tone: "error" });
    } finally {
      setBusy(false);
    }
  };
  const raise = async () => {
    if (!confirm) return;
    setBusy(true);
    const r = await setLevel(sessionId, confirm.level, true);
    setBusy(false);
    setConfirm(null);
    if (r.ok) {
      toast({ text: `This chat is now ${confirm.level}.`, tone: "success" });
      await load();
    } else toast({ text: r.message, tone: "error" });
  };

  return (
    <section aria-label="Autonomy" className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <span className="rounded-full border border-primary/40 bg-primary/10 px-2.5 py-0.5 text-sm font-semibold">
          {view.level} · {view.level_name}
        </span>
        <span className="text-[13px] text-muted">
          {SOURCE[view.source] ?? view.source}
          {view.intent ? ` · intent ${view.intent}` : ""}
          {!view.durable && " · kept in memory only"}
        </span>
      </div>

      <div className="flex flex-wrap gap-3 text-[13px]">
        {view.emergency_stopped ? (
          <span className="flex items-center gap-1 text-danger">
            <OctagonX className="h-4 w-4" aria-hidden /> Emergency stop is on: nothing runs.
          </span>
        ) : (
          <span className="flex items-center gap-1 text-muted">
            <CheckCircle2 className="h-4 w-4 text-success" aria-hidden /> Not stopped
          </span>
        )}
        <span className="flex items-center gap-1 text-muted">
          <Clock className="h-4 w-4" aria-hidden /> {view.pending_approvals} waiting for approval
        </span>
        {auto?.enabled ? (
          <span className="flex items-center gap-1 text-danger">
            <Zap className="h-4 w-4" aria-hidden /> Auto-approve is on (never for escalations or authorized runs)
          </span>
        ) : (
          <span className="flex items-center gap-1 text-muted">
            <ShieldCheck className="h-4 w-4" aria-hidden /> Approvals ask a person
          </span>
        )}
        <button type="button" className="text-danger underline" onClick={() => navigate("/inbox")}>
          Stop controls
        </button>
      </div>

      <CapView caps={view.capabilities} />

      <p className="text-[12px] text-muted">
        Limits: {String(view.limits.run_tokens ?? view.limits.default_run_tokens)} tokens and {String(view.limits.default_run_minutes)} minutes a run; child runs{" "}
        {String(view.limits.max_depth ?? view.limits.default_child_depth)} deep.
      </p>

      <div>
        <p className="mb-1 text-[13px] font-medium">Change this chat's level</p>
        <div className="flex flex-wrap gap-2">
          {view.levels
            .filter((l) => !l.needs_grant)
            .map((l) => (
              <Button key={l.level} size="sm" variant={l.level === view.level ? "primary" : "secondary"} busy={busy} onClick={() => void pick(l.level)}>
                {l.level} {l.name}
              </Button>
            ))}
          <Button size="sm" variant="secondary" onClick={() => setForm("L3")}>
            L3 Authorize a run…
          </Button>
          <Button size="sm" variant="secondary" onClick={() => setForm("L4")}>
            L4 Schedule…
          </Button>
        </div>
        {view.level === "L0" && <p className="mt-1 text-[12px] text-warning">Manual: you start every action with a command; the model only answers.</p>}
      </div>

      {grants.length > 0 && (
        <div className="space-y-2">
          <p className="text-[13px] font-medium">Authorized runs and schedules</p>
          {grants.map((g) => (
            <div key={g.id} className="rounded border border-border p-2 text-[13px]">
              <div className="flex items-center gap-2">
                <span className="font-semibold">{g.level}</span>
                <span className="min-w-0 flex-1 truncate">{g.task}</span>
                <span className={cx("rounded px-1.5 text-[12px]", g.state === "active" ? "bg-success/15 text-success" : "bg-surface-2 text-muted")}>{g.state}</span>
              </div>
              <div className="mt-1 flex gap-2">
                {g.state === "active" && g.level === "L3" && (
                  <Button
                    size="sm"
                    onClick={() => {
                      void client.send(sessionId, g.task, { mode: "chat", model: "", workspace: g.workspace ? "" : "default", grantId: g.id });
                      void load();
                    }}
                  >
                    Start the run
                  </Button>
                )}
                {g.state === "active" && g.level === "L4" && (
                  <Button size="sm" onClick={() => void renewGrant(g.id, 7).then(load)}>
                    Renew 7 days
                  </Button>
                )}
                {g.state === "active" && (
                  <Button size="sm" variant="danger" onClick={() => void revokeGrant(g.id).then(load)}>
                    Revoke
                  </Button>
                )}
              </div>
            </div>
          ))}
        </div>
      )}

      <Dialog open={!!confirm} onClose={() => setConfirm(null)} title={`Raise this chat to ${confirm?.level ?? ""}?`} className="max-w-lg">
        <div className="space-y-3 px-5 py-4 text-sm">
          <p className="flex items-center gap-2 text-warning">
            <AlertTriangle className="h-4 w-4" aria-hidden /> The model will be able to do more in this chat. This is what the server will allow:
          </p>
          {confirm && <CapView caps={confirm.caps} />}
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setConfirm(null)}>
            Cancel
          </Button>
          <Button variant="danger" busy={busy} onClick={() => void raise()}>
            Raise to {confirm?.level}
          </Button>
        </div>
      </Dialog>

      <Dialog open={!!form} onClose={() => setForm(null)} title={form === "L4" ? "Schedule continuous runs (L4)" : "Authorize an autonomous run (L3)"} className="max-w-2xl">
        <div className="max-h-[70vh] overflow-y-auto px-5 py-4">
          {form && (
            <GrantForm
              sessionId={sessionId}
              level={form}
              tools={allTools}
              onDone={(g) => {
                setForm(null);
                toast({ text: g.level === "L3" ? "Authorized. Start the run when you're ready." : "Schedule authorized.", tone: "success" });
                void load();
              }}
            />
          )}
        </div>
      </Dialog>
    </section>
  );
}
