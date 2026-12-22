import { useEffect, useRef, useState } from "react";
import { CheckCircle2, Clock, ShieldQuestion, XCircle } from "lucide-react";
import { client, useApproval, useCan } from "../../data/client";
import { useUIStore } from "../../store";
import { Button, Countdown, RiskBadge } from "../../ui/primitives";
import { cx, relative } from "../../ui/util";
import { reviewGate, SUMMARY_TARGET_CHARS } from "./reviewGate";

// ApprovalCard implements UX spec F4. It shows what will run, where, who
// asked and the deadline. For high and critical risk, Approve needs a
// deliberate second click: at least 0.5 s after the first (so a reflex
// double-click cannot approve) and within 6 s (long enough for touch and
// assistive tech). A and R decide when the card has focus. Decisions made
// elsewhere (Telegram, Slack) update it live.
const CONFIRM_MIN_MS = 500;
const CONFIRM_WINDOW_MS = 6000;

export function ApprovalCard({ approvalId, highlight }: { approvalId: string; highlight?: boolean }) {
  const a = useApproval(approvalId);
  const canDecide = useCan("approvals:decide");
  const toast = useUIStore((s) => s.toast);
  const [armedAt, setArmedAt] = useState<number | null>(null);
  const [armedLeft, setArmedLeft] = useState(0);
  const armed = armedAt !== null;
  const [busy, setBusy] = useState<"approve" | "reject" | null>(null);
  // Review (R15): the full command, the changes and the consequences in
  // sentences. Some approvals can only be approved once it was opened.
  const [reviewOpen, setReviewOpen] = useState(false);
  const box = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (armedAt === null) return;
    const tick = setInterval(() => {
      const left = CONFIRM_WINDOW_MS - (Date.now() - armedAt);
      if (left <= 0) setArmedAt(null);
      else setArmedLeft(Math.ceil(left / 1000));
    }, 250);
    return () => clearInterval(tick);
  }, [armedAt]);
  useEffect(() => {
    if (highlight) box.current?.scrollIntoView({ block: "center" });
  }, [highlight]);

  if (!a) return null;
  const strict = a.risk === "HIGH RISK" || a.risk === "CRITICAL";
  const gate = reviewGate(a, reviewOpen);
  const cmdShort = a.command && a.command.length > SUMMARY_TARGET_CHARS && !reviewOpen ? a.command.slice(0, SUMMARY_TARGET_CHARS) + "…" : a.command;

  const decide = async (approve: boolean) => {
    if (!canDecide) return;
    if (approve && !gate.approveEnabled) return; // Review first (R15)
    if (approve && strict) {
      const now = Date.now();
      if (armedAt === null) {
        setArmedAt(now);
        setArmedLeft(CONFIRM_WINDOW_MS / 1000);
        return;
      }
      if (now - armedAt < CONFIRM_MIN_MS) return; // a double-click, not a decision
    }
    setBusy(approve ? "approve" : "reject");
    try {
      await client.decide(a.id, approve);
      toast({ text: approve ? `Approved ${a.tool}` : `Rejected ${a.tool}. Nothing was run.`, tone: approve ? "success" : "info" });
    } catch (e) {
      toast({ text: `Couldn't record the decision: ${(e as Error).message}`, tone: "error" });
    } finally {
      setBusy(null);
      setArmedAt(null);
    }
  };

  if (a.state !== "pending") {
    const via = a.decidedVia && a.decidedVia !== "dashboard" ? ` in ${a.decidedVia[0].toUpperCase()}${a.decidedVia.slice(1)}` : "";
    const who = a.decidedBy === "you" ? "you" : a.decidedBy;
    const line =
      a.state === "approved"
        ? `Approved by ${who}${via}`
        : a.state === "rejected"
          ? `Rejected by ${who}${via}`
          : "Expired. Rejected automatically after 10 minutes.";
    const Icon = a.state === "approved" ? CheckCircle2 : a.state === "rejected" ? XCircle : Clock;
    return (
      <div className="flex items-center gap-2 rounded-xl border border-border bg-surface px-3 py-2 text-[13px] text-muted animate-fade-in">
        <Icon className={cx("h-4 w-4", a.state === "approved" ? "text-success" : a.state === "rejected" ? "text-muted" : "text-warning")} aria-hidden />
        <span>
          <span className="font-medium text-foreground">{a.tool}</span> · {line}
          {a.decidedAt && <> · {relative(a.decidedAt)}</>}
        </span>
      </div>
    );
  }

  return (
    <div
      ref={box}
      tabIndex={0}
      role="group"
      aria-label={`Approval needed: ${a.tool}, ${a.risk.toLowerCase()}`}
      onKeyDown={(e) => {
        if (e.target !== e.currentTarget) return;
        if (e.key === "a" || e.key === "A") void decide(true);
        if (e.key === "r" || e.key === "R") void decide(false);
      }}
      className={cx(
        "rounded-xl border bg-surface shadow-sm outline-none focus-visible:ring-2 focus-visible:ring-ring",
        strict ? "border-danger/50" : "border-warning/50",
        highlight && "animate-flash",
      )}
    >
      <div className="flex items-center gap-2 border-b border-border px-4 py-2.5">
        <ShieldQuestion className="h-4 w-4 text-warning" aria-hidden />
        <span className="text-sm font-semibold">Approval needed</span>
        <span className="flex-1" />
        <RiskBadge risk={a.risk} />
      </div>
      <div className="space-y-2.5 px-4 py-3 text-sm">
        <p>
          <span className="font-mono text-[13px] font-medium">{a.tool}</span>
          <span className="text-muted"> in </span>
          <span className="font-mono text-[13px]">{a.workspace}</span>
          <span className="text-muted">: </span>
          <bdi className="text-muted">{a.description}</bdi>
        </p>
        {/* Consequence chips come from the server (R15), never the model. */}
        {(a.consequences?.length ?? 0) > 0 && (
          <ul className="flex flex-wrap gap-1.5" aria-label="What this will do">
            {a.consequences!.map((c) => (
              <li
                key={c.code}
                title={c.sentence}
                className={cx(
                  "rounded-full border px-2 py-0.5 text-[12px] font-medium",
                  c.code === "irreversible" || c.code === "leaves-machine" ? "border-danger/50 text-danger" : "border-border text-foreground",
                )}
              >
                {c.label}
              </li>
            ))}
          </ul>
        )}
        {/* Command and preview wrap (nothing is off-screen) and show
            characters in their stored order: right-to-left letters can't
            visually swap the numbers around them (doc 38 §13.20 I2, I3). */}
        {/* Both, when both exist: the command says what runs, the preview
            what changes (a configuration change's diff). Approving binds
            exactly what is shown. */}
        {a.command && (
          <pre
            dir="ltr"
            className="whitespace-pre-wrap break-all rounded-lg border border-border bg-background px-3 py-2 font-mono text-[13px] leading-relaxed [unicode-bidi:bidi-override]"
          >
            <span className="select-none text-muted">$ </span>
            {cmdShort}
          </pre>
        )}
        {cmdShort !== a.command && <p className="text-[12px] text-muted">The full command is in Review.</p>}
        {a.preview && (!gate.needsReview || reviewOpen) && (
          <pre
            dir="ltr"
            className="max-h-80 overflow-auto whitespace-pre-wrap break-all rounded-lg border border-border bg-background px-3 py-2 font-mono text-[13px] leading-relaxed [unicode-bidi:bidi-override]"
          >
            {a.preview}
          </pre>
        )}
        {!a.command && !a.preview && (
          <p className="rounded border border-warning/40 bg-warning/10 px-3 py-2 text-[13px] text-warning">
            This request came with no details. Reject it unless you expected it.
          </p>
        )}
        {a.humanRequired && (
          <p className="rounded border border-warning/40 bg-warning/10 px-3 py-2 text-[13px] text-warning">
            Asked because the run read content from outside (a web page or a connector), which may try to steer the agent.
            Only a person can decide this; auto-approve doesn't apply.
          </p>
        )}
        <button
          type="button"
          aria-expanded={reviewOpen}
          onClick={() => setReviewOpen((v) => !v)}
          className="text-[13px] font-medium text-primary underline-offset-2 hover:underline"
        >
          {reviewOpen ? "Hide review" : "Review details ›"}
        </button>
        {reviewOpen && (
          <div className="space-y-1.5 rounded-lg border border-border bg-background px-3 py-2 text-[13px]" aria-label="Review">
            {(a.consequences?.length ?? 0) > 0 ? (
              <ul className="list-disc space-y-0.5 pl-4">
                {a.consequences!.map((c) => (
                  <li key={c.code}>{c.sentence}</li>
                ))}
              </ul>
            ) : (
              <p className="text-muted">The server listed no particular consequences for this action.</p>
            )}
            <p className="text-muted">
              Risk {a.risk.toLowerCase()} · tool <span className="font-mono">{a.tool}</span>
              {a.actionHash && <> · action <span className="font-mono">{a.actionHash.slice(0, 12)}</span></>}
            </p>
          </div>
        )}
        <p className="text-[13px] text-muted">
          Requested by {a.requestedBy} · Expires in <Countdown until={a.expiresAt} />. It's rejected automatically if nobody decides.
        </p>
      </div>
      {!canDecide && a.state === "pending" && (
        <p className="border-t border-border px-4 py-2.5 text-[13px] text-muted">
          You can see this request, but deciding it needs a person with permission to approve on this session.
        </p>
      )}
      <div className={cx("flex items-center gap-2 border-t border-border px-4 py-2.5", !canDecide && "hidden")}>
        <Button variant="secondary" busy={busy === "reject"} disabled={!!busy} onClick={() => void decide(false)}>
          Reject <span className="ml-1 font-mono text-[11px] text-muted">R</span>
        </Button>
        <Button
          variant={strict ? (armed ? "danger" : "secondary") : "primary"}
          busy={busy === "approve"}
          disabled={!!busy || !gate.approveEnabled}
          onClick={() => void decide(true)}
          aria-live="polite"
        >
          {!gate.approveEnabled ? "Open Review to approve" : armed ? `Click again to approve (${armedLeft}s)` : "Approve"}{" "}
          <span className="ml-1 font-mono text-[11px] opacity-70">A</span>
        </Button>
        {!gate.approveEnabled && <span className="text-[12px] text-muted">Review first: {gate.why}.</span>}
        {strict && !armed && <span className="text-[12px] text-muted">High risk: approve takes two clicks.</span>}
      </div>
    </div>
  );
}
