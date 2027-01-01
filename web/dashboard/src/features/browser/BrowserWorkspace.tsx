import { useEffect, useState } from "react";
import { Ban, Globe, MousePointer2, Power, ShieldCheck } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import {
  closeBrowserSession,
  browserView,
  previewFor,
  useBrowserApprovals,
  useBrowserSession,
  useBrowserSessions,
  useBrowserSteps,
  type BrowserSession,
  type BrowserStep,
} from "../../data/browser";
import { useCan, usingMock } from "../../data/client";
import { useUIStore } from "../../store";
import { Button, Dialog, EmptyState, InlineError, RelTime, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { ApprovalCard } from "../chat/ApprovalCard";
import { PageHeader } from "../library/PageHeader";

// The browser workspace (doc 37): the agents' browser sessions, live. Every
// value shown comes from the server (sessions, their history, the run's
// browser steps, pending approvals); the cursor in the pictures is drawn by
// the server. The view refreshes every few seconds only while this page is
// visible; nothing here acts on a page except Close, which asks first.

const ms = (iso: string) => new Date(iso).getTime();

export function BrowserWorkspace() {
  const sessions = useBrowserSessions();
  const [selected, setSelected] = useState<string | undefined>();
  const list = sessions.data?.sessions ?? [];
  const current = selected && list.some((s) => s.id === selected) ? selected : list[0]?.id;

  if (usingMock) {
    return <EmptyState icon={<Globe className="h-9 w-9 text-muted" />} title="Browser" body="Not available in the demo data." />;
  }
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-7xl px-5 py-8">
        <PageHeader
          title="Browser"
          body="Agents' browser sessions. Reading a page needs no approval; every click, keystroke and navigation is shown here first and runs only after you approve it."
        />
        {sessions.isLoading && <Skeleton className="h-64 w-full" />}
        {sessions.isError && <InlineError message="Couldn't load the browser sessions." onRetry={() => void sessions.refetch()} />}
        {sessions.data && !sessions.data.available && (
          <EmptyState icon={<Globe className="h-9 w-9 text-muted" />} title="The browser isn't available" body="Install Chrome or Edge and set agents.local_tools.browser to auto." />
        )}
        {sessions.data?.available && list.length === 0 && (
          <EmptyState
            icon={<Globe className="h-9 w-9 text-muted" />}
            title="No browser sessions"
            body="A session opens when an agent asks to open a page and you approve it. It closes when the run is cancelled, after five idle minutes, or on the emergency stop."
          />
        )}
        {list.length > 0 && (
          <div className="grid gap-5 lg:grid-cols-[16rem_1fr]">
            <nav aria-label="Browser sessions" className="space-y-1">
              {list.map((s) => (
                <button
                  key={s.id}
                  type="button"
                  onClick={() => setSelected(s.id)}
                  aria-current={s.id === current ? "true" : undefined}
                  className={cx(
                    "w-full cursor-pointer rounded-lg border px-3 py-2 text-left text-[13px] transition-colors",
                    s.id === current ? "border-primary bg-surface-2" : "border-border bg-surface hover:bg-surface-2",
                  )}
                >
                  <span className="block truncate font-medium">{s.title || s.origin || "New session"}</span>
                  <span className="block truncate font-mono text-[11px] text-muted">{s.origin || "no page yet"}</span>
                  <span className="mt-1 flex items-center gap-2 text-[11px] text-muted">
                    <StateDot state={s.state} detached={s.detached} />
                    <RelTime at={ms(s.last_used)} />
                  </span>
                </button>
              ))}
              {sessions.data?.limits && (
                <p className="px-1 pt-2 text-[11px] text-muted">
                  {list.length} of {sessions.data.limits.max_sessions} sessions · idle sessions close after {Math.round(sessions.data.limits.idle_timeout_s / 60)} min
                </p>
              )}
            </nav>
            {current && <SessionView id={current} />}
          </div>
        )}
      </div>
    </div>
  );
}

function StateDot({ state, detached }: { state: BrowserSession["state"]; detached: boolean }) {
  const label = state === "ready" ? (detached ? "waiting for the conversation" : "running") : state;
  return (
    <span className="inline-flex items-center gap-1">
      <span aria-hidden className={cx("h-2 w-2 rounded-full", state === "ready" ? (detached ? "bg-warning" : "bg-success") : "bg-danger")} />
      {label}
    </span>
  );
}

function useVisible(): boolean {
  const [visible, setVisible] = useState(() => typeof document === "undefined" || document.visibilityState === "visible");
  useEffect(() => {
    const on = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", on);
    return () => document.removeEventListener("visibilitychange", on);
  }, []);
  return visible;
}

function SessionView({ id }: { id: string }) {
  const q = useBrowserSession(id);
  const s = q.data && q.data !== "gone" ? q.data : undefined;
  const steps = useBrowserSteps(s?.binding.run_id, s?.id);
  const approvals = useBrowserApprovals();
  const visible = useVisible();
  const [view, setView] = useState<string | null>(null);
  const [viewErr, setViewErr] = useState(false);
  const [closing, setClosing] = useState(false);
  const canClose = useCan("runs:write");
  const toast = useUIStore((st) => st.toast);
  const qc = useQueryClient();

  // The live view: bounded refresh while visible; object URLs are revoked.
  useEffect(() => {
    if (!s || s.state !== "ready" || !visible) return;
    let live = true;
    let last: string | null = null;
    const load = async () => {
      const url = await browserView(id).catch(() => null);
      if (!live) {
        if (url) URL.revokeObjectURL(url);
        return;
      }
      setViewErr(url === null);
      if (url) {
        setView(url);
        if (last) URL.revokeObjectURL(last);
        last = url;
      }
    };
    void load();
    const t = setInterval(() => void load(), 3000);
    return () => {
      live = false;
      clearInterval(t);
      if (last) URL.revokeObjectURL(last);
    };
  }, [id, s?.state, visible]); // eslint-disable-line react-hooks/exhaustive-deps

  if (q.isLoading) return <Skeleton className="h-96 w-full" />;
  if (q.data === "gone") {
    return <EmptyState icon={<Ban className="h-9 w-9 text-muted" />} title="This session ended" body="It was closed, went idle, or its browser stopped. Its profile was deleted." />;
  }
  if (q.isError || !s) return <InlineError message="Couldn't load the session." onRetry={() => void q.refetch()} />;

  const all = steps.data ?? [];
  const pending = (approvals.data ?? []).filter((a) => a.actionId && all.some((st) => st.browser.action_id === a.actionId));
  const recent = [...all].reverse().slice(0, 40);

  const doClose = async () => {
    setClosing(false);
    try {
      const r = await closeBrowserSession(id);
      toast({ text: r.cleanup_verified ? "Session closed; its browser stopped and its profile was deleted." : "Session closed, but cleanup couldn't be verified.", tone: r.cleanup_verified ? "success" : "error" });
    } catch {
      toast({ text: "The session couldn't be closed.", tone: "error" });
    }
    void qc.invalidateQueries({ queryKey: ["browser"] });
  };

  return (
    <section aria-label="Browser session" className="min-w-0 space-y-4">
      <header className="flex flex-wrap items-center gap-3 rounded-xl border border-border bg-surface px-4 py-3">
        <Globe className="h-4 w-4 text-muted" aria-hidden />
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-medium" title={s.url}>
            {s.url || "about:blank"}
          </p>
          <p className="truncate text-[12px] text-muted">
            Origin <span className="font-mono">{s.origin || "—"}</span> · run <span className="font-mono">{s.binding.run_id}</span> · <StateDot state={s.state} detached={s.detached} />
          </p>
        </div>
        {canClose && (
          <Button size="sm" variant="danger" icon={<Power className="h-4 w-4" />} onClick={() => setClosing(true)}>
            Close session
          </Button>
        )}
      </header>

      <div className="grid gap-4 xl:grid-cols-[1fr_22rem]">
        <div className="space-y-4">
          <figure className="overflow-hidden rounded-xl border border-border bg-surface-2">
            {view && !viewErr ? (
              <img src={view} alt={`The page in the session, with the agent's cursor: ${s.title || s.url}`} className="block h-auto w-full" />
            ) : (
              <div className="flex aspect-[16/10] items-center justify-center text-[13px] text-muted">
                {s.state !== "ready" ? "The browser isn't running." : viewErr ? "The page can't be shown right now." : visible ? "Loading the page…" : "Paused while this tab is hidden."}
              </div>
            )}
            <figcaption className="flex items-center gap-2 border-t border-border px-3 py-2 text-[11px] text-muted">
              <MousePointer2 className="h-3.5 w-3.5" aria-hidden />
              The blue pointer is the agent's cursor, drawn by Gubern; a red ring marks a click.
            </figcaption>
          </figure>

          {pending.length > 0 && (
            <section aria-label="Waiting for your approval" className="space-y-3">
              <h3 className="text-[13px] font-semibold">Waiting for your approval</h3>
              {pending.map((a) => (
                <PendingAction key={a.id} approvalId={a.id} preview={previewFor(all, a.actionId)} />
              ))}
            </section>
          )}
        </div>

        <aside className="space-y-4">
          <section aria-label="Security" className="rounded-xl border border-border bg-surface px-4 py-3 text-[12px]">
            <h3 className="mb-2 flex items-center gap-2 text-[13px] font-semibold">
              <ShieldCheck className="h-4 w-4 text-success" aria-hidden />
              Security
            </h3>
            <ul className="space-y-1 text-muted">
              <li>Isolated profile; deleted when the session closes.</li>
              <li>Downloads and uploads blocked; one tab; pop-ups closed.</li>
              <li>Private and internal addresses blocked.</li>
              <li>Agents can't type into password, code, card or account fields.</li>
              <li>
                Approved origins:{" "}
                {(s.approved_origins ?? []).length ? (
                  (s.approved_origins ?? []).map((o) => (
                    <span key={o} className="mr-1 font-mono text-foreground">
                      {o}
                    </span>
                  ))
                ) : (
                  <span>none</span>
                )}
              </li>
              <li>Navigations blocked (unapproved origin): {s.blocked_navigations}</li>
              <li>
                Browser memory: {s.memory_mib > 0 ? `${s.memory_mib} MiB in ${s.processes} processes (checked every 30 s; closed above 1.5 GiB)` : "not measured yet"}
              </li>
              <li>
                Closes if idle until <RelTime at={ms(s.idle_until)} />
              </li>
            </ul>
          </section>
          <section aria-label="Browser actions" className="rounded-xl border border-border bg-surface px-4 py-3">
            <h3 className="mb-2 text-[13px] font-semibold">Actions</h3>
            {steps.isError && <p className="text-[12px] text-danger">The run's actions couldn't be loaded.</p>}
            {recent.length === 0 && !steps.isError && <p className="text-[12px] text-muted">Nothing yet.</p>}
            <ol className="space-y-2">
              {recent.map((st, i) => (
                <StepRow key={`${st.seq ?? i}-${st.browser.action_id ?? ""}`} step={st} />
              ))}
            </ol>
          </section>
          {(s.history ?? []).some((h) => h.status === "blocked" || h.status === "refused" || h.kind === "crash") && (
            <section aria-label="Blocked by policy" className="rounded-xl border border-border bg-surface px-4 py-3">
              <h3 className="mb-2 text-[13px] font-semibold">Blocked by policy</h3>
              <ul className="space-y-1 text-[12px] text-muted">
                {(s.history ?? [])
                  .filter((h) => h.status === "blocked" || h.status === "refused" || h.kind === "crash")
                  .slice(-10)
                  .map((h, i) => (
                    <li key={i}>
                      <span className="font-mono">{h.kind}</span> {h.origin && <span className="font-mono">{h.origin}</span>} — {h.detail}
                    </li>
                  ))}
              </ul>
            </section>
          )}
        </aside>
      </div>

      <Dialog open={closing} onClose={() => setClosing(false)} title="Close this browser session?" className="max-w-md">
        <div className="px-5 py-4 text-sm">The browser stops and its profile (cookies, storage, history) is deleted. The agent would need a new approval to open a page again.</div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setClosing(false)}>
            Cancel
          </Button>
          <Button variant="danger" onClick={() => void doClose()}>
            Close session
          </Button>
        </div>
      </Dialog>
    </section>
  );
}

function PendingAction({ approvalId, preview }: { approvalId: string; preview?: BrowserStep }) {
  return (
    <div className="space-y-2 rounded-xl border border-warning/60 bg-surface p-3">
      {preview?.image && (
        <figure>
          <img src={preview.image} alt={`Preview: ${preview.browser.detail ?? preview.browser.action}`} className="block h-auto w-full rounded-lg border border-border" />
          <figcaption className="mt-1 text-[12px] text-muted">
            Preview — nothing has happened yet. {preview.browser.by_coordinates && <strong className="text-warning">Target chosen by screen position, not by element.</strong>}
          </figcaption>
        </figure>
      )}
      <ApprovalCard approvalId={approvalId} />
    </div>
  );
}

const RESULT_TONE: Record<string, string> = {
  executed: "text-success",
  observed: "text-muted",
  previewed: "text-warning",
  refused: "text-danger",
  stale: "text-danger",
  failed: "text-danger",
  closed: "text-muted",
};

function StepRow({ step }: { step: BrowserStep }) {
  const b = step.browser;
  return (
    <li className="text-[12px]">
      <div className="flex items-center gap-2">
        <span className={cx("font-medium", RESULT_TONE[b.result] ?? "text-muted")}>{b.result}</span>
        <span className="font-mono">{b.action}</span>
        {b.class === "consequential" && <span className="rounded bg-danger/15 px-1 text-[11px] text-danger">consequential</span>}
        {b.by_coordinates && <span className="rounded bg-warning/15 px-1 text-[11px] text-warning">by position</span>}
        {step.at && (
          <span className="ml-auto text-muted">
            <RelTime at={step.at} />
          </span>
        )}
      </div>
      {(b.detail || b.origin) && <p className="truncate text-muted">{b.detail || b.origin}</p>}
      {b.new_origin && <p className="truncate text-warning">new origin {b.new_origin}</p>}
    </li>
  );
}
