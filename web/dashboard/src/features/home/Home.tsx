import { useLocation, useNavigate, Link } from "react-router";
import { AlertTriangle, CheckCircle2, Route as RouteIcon, ShieldAlert, XCircle } from "lucide-react";
import { client, useAttention, useCan, useIdentity, useSummary } from "../../data/client";
import type { AttentionItem } from "../../data/model";
import { useUIStore } from "../../store";
import { Composer } from "../chat/Composer";
import { GubernMark } from "../../app/GubernMark";
import { Countdown, InlineError, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";

function greeting() {
  const h = new Date().getHours();
  return h < 5 ? "Working late" : h < 12 ? "Good morning" : h < 18 ? "Good afternoon" : "Good evening";
}

// StatusLine answers "is everything OK?" in one sentence, worst state first
// (UX spec F2).
function StatusLine() {
  const { data, isLoading, isError, refetch } = useSummary();
  if (isLoading) return <Skeleton className="mx-auto h-5 w-96" />;
  if (isError || !data) return <InlineError message="Couldn't load system status." onRetry={() => void refetch()} />;
  const Icon = data.worst === "ok" ? CheckCircle2 : data.worst === "degraded" ? AlertTriangle : XCircle;
  const lead =
    data.worst === "ok"
      ? "All systems healthy"
      : data.routesFailing > 0
        ? `${data.routesFailing} route${data.routesFailing === 1 ? "" : "s"} need${data.routesFailing === 1 ? "s" : ""} attention`
        : (data.providersPaused?.length ?? 0) > 0
          ? `${data.providersPaused![0].name} paused after repeated failures`
          : "Degraded";
  const paused = data.providersPaused ?? [];
  return (
    <p className="flex flex-wrap items-center justify-center gap-x-2 text-sm text-muted">
      <span
        className={cx(
          "inline-flex items-center gap-1.5 font-medium",
          data.worst === "ok" ? "text-success" : data.worst === "degraded" ? "text-warning" : "text-danger",
        )}
      >
        <Icon className="h-4 w-4" aria-hidden />
        {lead}
      </span>
      {paused.length > 0 && data.routesFailing > 0 && (
        <>
          <span aria-hidden>·</span>
          <span className="text-warning" title={paused.map((p) => p.lastError).filter(Boolean).join(" · ") || undefined}>
            {paused.map((p) => p.name).join(", ")} paused
          </span>
        </>
      )}
      <span aria-hidden>·</span>
      <Link to="/operate/routes" className="hover:text-foreground">
        {data.routes} routes
      </Link>
      <span aria-hidden>·</span>
      <Link to="/operate/nodes" className="hover:text-foreground">
        {data.nodes} nodes
      </Link>
      <span aria-hidden>·</span>
      <Link to="/operate" className="hover:text-foreground">
        ${data.spendToday.toFixed(2)} today of ${data.budgetDaily}
      </Link>
    </p>
  );
}

function AttentionRow({ a }: { a: AttentionItem }) {
  const navigate = useNavigate();
  const Icon = a.kind === "approval" ? ShieldAlert : a.kind === "route" ? RouteIcon : AlertTriangle;
  return (
    <li className="flex items-center gap-3 rounded-xl border border-border bg-surface px-3.5 py-2.5">
      <Icon className={cx("h-4 w-4 shrink-0", a.severity === "high" || a.severity === "critical" ? "text-danger" : "text-warning")} aria-hidden />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-sm">{a.title}</span>
        <span className="block truncate font-mono text-[12px] text-muted">{a.detail}</span>
      </span>
      {a.expiresAt && (
        <span className="shrink-0 text-[12px] text-muted">
          <Countdown until={a.expiresAt} /> left
        </span>
      )}
      <button
        type="button"
        onClick={() => navigate(a.href)}
        className="h-8 shrink-0 cursor-pointer rounded bg-surface-2 px-3 text-[13px] font-medium hover:bg-accent"
      >
        {a.kind === "approval" ? "Review" : a.kind === "question" ? "Answer" : "Open"}
      </button>
    </li>
  );
}

// Starters: the simplest real tasks, one click each, with what the chat may
// do set to what the task needs (redesign 2026-12-14).
const STARTERS: { title: string; body: string; prompt: string; access: "operate" | "assist" }[] = [
  {
    title: "Fix a failing test",
    body: "Runs the tests, proposes a fix, asks before changing files.",
    prompt: "Run the tests in this workspace. If any fail, find out why and fix them.",
    access: "operate",
  },
  {
    title: "Explain a folder",
    body: "Reads only. Nothing on this computer changes.",
    prompt: "Explain what this workspace contains and how it is organised.",
    access: "assist",
  },
  {
    title: "Check this computer",
    body: "Looks at services and recent errors; any command waits for you.",
    prompt: "Check this computer's services and recent errors, and tell me what needs attention.",
    access: "assist",
  },
];


export function Home() {
  const { data: me } = useIdentity();
  const canRun = useCan("agents:run");
  const { data: attention, isError: attentionError, refetch: refetchAttention } = useAttention();
  const navigate = useNavigate();
  const location = useLocation();
  const focus = (location.state as { focusComposer?: boolean } | null)?.focusComposer;

  const start = async (text: string, check?: string, network?: "on" | "off", access?: "operate" | "assist") => {
    // A starter's access applies to the chat it starts, not to every later
    // chat from this browser (FG-7): the saved choice is left as it was.
    const prefs = useUIStore.getState();
    const id = await client.send(undefined, text, { mode: prefs.mode, model: prefs.model, workspace: prefs.workspace, check, network, access: access ?? (prefs.access || undefined) });
    navigate(`/chat/${id}`);
  };

  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto flex max-w-3xl flex-col px-5 pb-16 pt-[14vh]">
        <h1 className="mb-2 flex items-center justify-center gap-3 text-[32px] font-semibold tracking-tight">
          <GubernMark className="h-9 w-9" />
          What should we work on?
        </h1>
        <p className="mb-6 text-center text-sm text-muted">
          {greeting()}
          {me ? `, ${me.name}` : ""}. Gubern asks you before it changes anything.
        </p>

        {canRun ? (
          <Composer draftKey="new" autoFocus={focus ?? true} onSend={(t, o) => void start(t, o.check, o.network)} placeholder="Ask Gubern, or describe a task. / for commands, @ for files" />
        ) : (
          <p className="rounded-xl border border-border bg-surface px-4 py-3 text-center text-[13px] text-muted">
            Your key can read Gubern but not run agents. Ask the owner for an operator key.
          </p>
        )}

        {canRun && (
          <div className="mt-4 grid grid-cols-1 gap-3 sm:grid-cols-3">
            {STARTERS.map((st) => (
              <button
                key={st.title}
                type="button"
                onClick={() => void start(st.prompt, undefined, undefined, st.access)}
                className="flex cursor-pointer flex-col gap-1 rounded-xl border border-border bg-surface p-3.5 text-left transition-colors duration-150 hover:border-primary/50"
              >
                <span className="text-sm font-semibold">{st.title}</span>
                <span className="text-[13px] leading-snug text-muted">{st.body}</span>
              </button>
            ))}
          </div>
        )}

        <div className="mt-8">
          <StatusLine />
        </div>

        {attentionError && (
          <div className="mt-10">
            <InlineError message="Couldn't check what needs you. Pending approvals may not be shown." onRetry={() => void refetchAttention()} />
          </div>
        )}

        {attention && attention.length > 0 && (
          <section className="mt-10" aria-labelledby="needs-you">
            <div className="mb-2 flex items-center justify-between">
              <h2 id="needs-you" className="text-[13px] font-semibold">
                Needs you <span className="text-muted">({attention.length})</span>
              </h2>
              <Link to="/inbox" className="text-[13px] text-muted hover:text-foreground">
                View inbox
              </Link>
            </div>
            <ul className="space-y-2">
              {attention.slice(0, 4).map((a) => (
                <AttentionRow key={a.id} a={a} />
              ))}
            </ul>
          </section>
        )}

      </div>
    </div>
  );
}
