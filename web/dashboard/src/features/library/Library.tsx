import { useEffect, useState } from "react";
import { useNavigate } from "react-router";
import { CalendarClock, FileText, Hammer, Plus, ShieldCheck, Sparkles, Timer } from "lucide-react";
import { getAutonomy, listGrants, renewGrant, revokeGrant, type Grant, type SlotRun } from "../../data/autonomy";
import { useOutputs } from "../../data/client";
import { scheduleText } from "../../lib/schedule";
import type { Output } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, Dialog, EmptyState, InlineError, RelTime, Skeleton } from "../../ui/primitives";
import { cx, titleCase } from "../../ui/util";
import { PageHeader } from "./PageHeader";

const ICON: Record<Output["type"], typeof FileText> = { report: FileText, build: Hammer, config: Sparkles, file: FileText };

export function Outputs() {
  const { data, isLoading, isError, refetch } = useOutputs();
  const navigate = useNavigate();
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-5xl px-5 py-8">
        <PageHeader title="Outputs" body="Reports, builds and generated configs from agent runs." />
        {isError ? (
          <InlineError message="Couldn't load outputs." onRetry={() => void refetch()} />
        ) : isLoading ? (
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {Array.from({ length: 6 }, (_, i) => (
              <Skeleton key={i} className="h-32" />
            ))}
          </div>
        ) : data?.length ? (
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {data.map((o) => {
              const Icon = ICON[o.type];
              return (
                <button
                  key={o.id}
                  type="button"
                  onClick={() => o.sessionId && navigate(`/chat/${o.sessionId}`)}
                  className="flex cursor-pointer gap-3 rounded-xl border border-border bg-surface p-4 text-left transition-colors duration-150 hover:border-primary/50"
                >
                  <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg bg-surface-2">
                    <Icon className="h-5 w-5 text-ai-foreground" aria-hidden />
                  </span>
                  <span className="min-w-0">
                    <span className="block text-sm font-medium">{o.title}</span>
                    <span className="mt-1 block text-[12px] text-muted">
                      {titleCase(o.type)} · <RelTime at={o.at} />
                    </span>
                  </span>
                </button>
              );
            })}
          </div>
        ) : (
          <EmptyState
            icon={<Sparkles className="h-9 w-9" />}
            title="No outputs yet"
            body="When an agent writes a report or builds something, it appears here."
          />
        )}
      </div>
    </div>
  );
}

const TEMPLATES = [
  { icon: ShieldCheck, title: "Nightly health report", body: "Check every route and node, and send a summary to Telegram.", when: "Every 24 hours" },
  { icon: CalendarClock, title: "Certificate expiry check", body: "Warn when any TLS certificate expires within 14 days.", when: "Every 7 days" },
  { icon: Hammer, title: "Dependency audit", body: "Run govulncheck and npm audit; report anything new.", when: "Every 7 days" },
  { icon: Timer, title: "Budget watch", body: "Alert when AI spend passes 80% of the monthly budget.", when: "Every hour" },
];

// Automations are L4 (Continuous) schedules: durable, bounded grants that run
// an agent task on an interval under the governed engine (owner decision
// Q-4; /api/autonomy/grants). This page lists them from the server; they
// are created in a chat's Autonomy card, at this computer, after the person
// reviews the whole envelope.

const STATE_TONE: Record<string, string> = {
  active: "bg-success/15 text-success",
  revoked: "bg-muted/15 text-muted",
  expired: "bg-muted/15 text-muted",
  used: "bg-muted/15 text-muted",
};

function AutomationHistory({ g }: { g: Grant }) {
  const [runs, setRuns] = useState<SlotRun[] | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let live = true;
    getAutonomy(g.session_id, { grantId: g.id })
      .then((v) => live && setRuns(v.schedule_history ?? []))
      .catch(() => live && setFailed(true));
    return () => {
      live = false;
    };
  }, [g.id, g.session_id]);
  if (failed) return <p className="mt-2 text-[12px] text-danger">Couldn't load the run history.</p>;
  if (!runs) return <Skeleton className="mt-2 h-10" />;
  if (!runs.length) return <p className="mt-2 text-[12px] text-muted">No runs yet.</p>;
  return (
    <ul className="mt-2 space-y-1 text-[12px]">
      {runs.slice(0, 10).map((r) => (
        <li key={r.slot} className="flex flex-wrap items-center gap-2">
          <span className={cx("rounded px-1.5 py-0.5 font-medium", r.status === "done" ? "bg-success/15 text-success" : r.status === "failed" ? "bg-danger/15 text-danger" : "bg-muted/15 text-muted")}>
            {r.status}
          </span>
          <RelTime at={Date.parse(r.started_at)} />
          {r.attempts > 1 && <span className="text-muted">{r.attempts} attempts</span>}
          {r.error && <span className="truncate text-danger">{r.error}</span>}
        </li>
      ))}
    </ul>
  );
}

export function Automations() {
  const toast = useUIStore((s) => s.toast);
  const navigate = useNavigate();
  const [grants, setGrants] = useState<Grant[] | null>(null);
  const [error, setError] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const [confirmRevoke, setConfirmRevoke] = useState<Grant | null>(null);
  const [reload, setReload] = useState(0);

  useEffect(() => {
    let live = true;
    listGrants()
      .then((gs) => live && setGrants(gs.filter((g) => g.level === "L4")))
      .catch(() => live && setError(true));
    return () => {
      live = false;
    };
  }, [reload]);

  const create = () => {
    toast({
      text: "Describe the task in a new chat, then open its Autonomy card and choose L4 Continuous to schedule it. Schedules are created at this computer, after you review what they may do.",
      tone: "info",
    });
    navigate("/", { state: { focusComposer: true } });
  };

  const revoke = async (g: Grant) => {
    setConfirmRevoke(null);
    try {
      await revokeGrant(g.id);
      toast({ text: "Automation stopped. It won't run again.", tone: "success" });
    } catch {
      toast({ text: "Couldn't stop the automation.", tone: "error" });
    }
    setReload((n) => n + 1);
  };

  const renew = async (g: Grant) => {
    try {
      await renewGrant(g.id, 30);
      toast({ text: "Automation renewed for 30 days.", tone: "success" });
    } catch {
      toast({ text: "Couldn't renew the automation.", tone: "error" });
    }
    setReload((n) => n + 1);
  };

  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-4xl px-5 py-8">
        <PageHeader
          title="Automations"
          body="Agent tasks that run on a schedule (L4 Continuous), each within the limits you approved."
          action={
            <Button variant="primary" icon={<Plus className="h-4 w-4" />} onClick={create}>
              New automation
            </Button>
          }
        />
        {error ? (
          <InlineError
            message="Couldn't load automations."
            onRetry={() => {
              setError(false);
              setReload((n) => n + 1);
            }}
          />
        ) : grants === null ? (
          <Skeleton className="h-24" />
        ) : grants.length === 0 ? (
          <EmptyState icon={<Timer className="h-9 w-9" />} title="No automations yet" body="Describe a task in a chat, then schedule it from the chat's Autonomy card." />
        ) : (
          <ul className="space-y-3">
            {grants.map((g) => {
              const state = g.state ?? "active";
              return (
                <li key={g.id} className="rounded-xl border border-border bg-surface p-4">
                  <div className="flex flex-wrap items-start gap-3">
                    <Timer className="mt-0.5 h-5 w-5 shrink-0 text-muted" aria-hidden />
                    <div className="min-w-0 flex-1">
                      <p className="text-sm font-medium">{g.task || "Scheduled task"}</p>
                      <p className="mt-0.5 flex flex-wrap items-center gap-2 text-[12px] text-muted">
                        <span className={cx("rounded px-1.5 py-0.5 font-medium", STATE_TONE[state] ?? STATE_TONE.expired)}>{state}</span>
                        <span>{scheduleText(g)}</span>
                        {g.next_runs?.[0] && (
                          <span title={g.next_runs.map((t) => new Date(t).toLocaleString()).join(", ")}>
                            next <RelTime at={Date.parse(g.next_runs[0])} />
                          </span>
                        )}
                        <span>
                          {state === "active" ? "until " : "ended "}
                          <RelTime at={Date.parse(g.expires_at)} />
                        </span>
                        {typeof g.uses === "number" && <span>{g.uses} runs</span>}
                      </p>
                    </div>
                    <div className="flex flex-wrap gap-2">
                      <Button variant="ghost" onClick={() => navigate(`/chat/${g.session_id}`)}>
                        Open chat
                      </Button>
                      <Button variant="ghost" onClick={() => setOpen(open === g.id ? null : g.id)}>
                        {open === g.id ? "Hide runs" : "Runs"}
                      </Button>
                      {state === "active" && (
                        <>
                          <Button variant="ghost" onClick={() => void renew(g)}>
                            Renew
                          </Button>
                          <Button variant="ghost" onClick={() => setConfirmRevoke(g)}>
                            Stop
                          </Button>
                        </>
                      )}
                    </div>
                  </div>
                  {open === g.id && <AutomationHistory g={g} />}
                </li>
              );
            })}
          </ul>
        )}
        <div className="mt-8 border-t border-dashed border-border pt-6">
          <h2 className="mb-1 text-[13px] font-semibold">Examples</h2>
          <p className="mb-3 text-[12px] text-muted">Tasks that work well as automations. Describe one in a chat to set it up.</p>
          <ul className="grid gap-3 sm:grid-cols-2">
            {TEMPLATES.map((t) => (
              <li key={t.title} className="flex gap-3 rounded-xl border border-border bg-surface p-4">
                <t.icon className="mt-0.5 h-5 w-5 shrink-0 text-muted" aria-hidden />
                <span>
                  <span className="block text-sm font-medium">{t.title}</span>
                  <span className="mt-0.5 block text-[13px] text-muted">{t.body}</span>
                  <span className="mt-2 flex items-center gap-1 text-[12px] text-muted">
                    <CalendarClock className="h-3.5 w-3.5" aria-hidden />
                    {t.when}
                  </span>
                </span>
              </li>
            ))}
          </ul>
        </div>
        <Dialog open={confirmRevoke !== null} onClose={() => setConfirmRevoke(null)} title="Stop this automation?">
          <p className="text-sm">It won't run again. Runs already in progress finish or are stopped by the emergency stop.</p>
          <div className="mt-4 flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setConfirmRevoke(null)}>
              Cancel
            </Button>
            <Button variant="danger" onClick={() => confirmRevoke && void revoke(confirmRevoke)}>
              Stop automation
            </Button>
          </div>
        </Dialog>
      </div>
    </div>
  );
}

