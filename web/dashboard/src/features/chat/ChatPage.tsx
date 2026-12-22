import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useNavigate, useParams, useSearchParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { ArrowDown, BookOpen, Eye, Globe, ChevronDown, ChevronRight, GitCommitHorizontal, PauseCircle, Paperclip, Undo2, Download, ListChecks, Pencil, Pin, Trash2 } from "lucide-react";
import { splitAttachments } from "../../lib/commands";
import { client, useCan, useIsRunning, usePlan, useQuestions, useSessions, useTranscript } from "../../data/client";
import type { ContextInfo, TranscriptItem, ViewMode } from "../../data/model";
import { useUIStore } from "../../store";
import { RichText } from "../../ui/RichText";
import { Dialog, EmptyState, MenuItem, Popover, StatusIcon } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { ApprovalCard } from "./ApprovalCard";
import { AutonomyCard } from "../autonomy/AutonomyCard";
import { RunTree } from "../runs/RunTree";
import { Composer } from "./Composer";
import { QuestionTray } from "./QuestionTray";
import { ToolGroup } from "./ToolGroup";

function BrowserCard({ item }: { item: Extract<TranscriptItem, { kind: "browser" }> }) {
  return (
    <div className="overflow-hidden rounded-xl border border-border bg-surface text-[13px]">
      <div className="flex items-center gap-2 border-b border-border px-4 py-2.5">
        <Globe className="h-4 w-4 text-muted" aria-hidden />
        <span className="min-w-0 flex-1 truncate">
          <span className="font-medium">{item.title || "Page"}</span>
          <span className="ml-2 font-mono text-[12px] text-muted">{item.url}</span>
        </span>
        <span className={cx("text-[12px]", item.status === "ok" ? "text-muted" : "text-danger")}>
          {item.status === "ok" ? "Opened in the agent's browser" : "Couldn't open"}
        </span>
      </div>
      {item.image && (
        <img src={item.image} alt={`Screenshot of ${item.title || item.url}`} className="block max-h-96 w-full bg-background object-contain object-top" />
      )}
      {item.note && <p className="border-t border-border px-4 py-2 text-[12px] text-muted">{item.note}</p>}
    </div>
  );
}

/**
 * After a read-only run that asked for (or claimed) a change. The server says
 * nothing changed; the person may raise this browser's access for new
 * messages. Only their click does it; the run itself can't.
 */
function ReadOnlyCard({ text }: { text: string }) {
  const access = useUIStore((s) => s.access);
  const setPref = useUIStore((s) => s.setPref);
  const allowed = access === "operate";
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-xl border border-warning/40 bg-warning/10 px-4 py-3 text-[13px]">
      <Eye className="h-4 w-4 shrink-0 text-warning" aria-hidden />
      <div className="min-w-0 flex-1">
        <p className="font-medium">{text}</p>
        <p className="text-muted">
          {allowed
            ? "Changes are allowed for your next messages. Gubern still asks you before each change. Send the request again."
            : "Whatever the reply above says, no file was created, edited or deleted and no command ran."}
        </p>
      </div>
      {!allowed && (
        <button
          type="button"
          onClick={() => setPref("access", "operate")}
          className="cursor-pointer rounded-lg bg-primary px-3 py-1.5 text-[13px] font-medium text-white transition-opacity duration-150 hover:opacity-90"
        >
          Allow changes
        </button>
      )}
    </div>
  );
}

function ChangesCard({ runId }: { runId: string }) {
  const { data: cps } = useQuery({ queryKey: ["gubern", "changes", runId], queryFn: () => client.runChanges(runId) });
  const [open, setOpen] = useState<number | undefined>();
  const [diff, setDiff] = useState("");
  const [asked, setAsked] = useState(false);
  // Claude Code-style review, file by file: kept, or an undo asked for.
  const [kept, setKept] = useState<Set<string>>(new Set());
  const [undone, setUndone] = useState<Set<string>>(new Set());
  const canRun = useCan("agents:run");
  const toast = useUIStore((s) => s.toast);
  const steps = (cps ?? []).filter((c) => c.step > 0 && c.files.length > 0);
  if (!steps.length) return null;
  const files = new Set(steps.flatMap((c) => c.files.map((f) => f.slice(2))));
  const undoFile = async (path: string) => {
    try {
      await client.restoreRun(runId, 0, [path]);
      setUndone((s) => new Set(s).add(path));
      toast({ text: `Undo of ${path} requested. Approve it in the Inbox (or on your phone).`, tone: "info" });
    } catch (e) {
      toast({ text: `Couldn't request the undo: ${(e as Error).message}`, tone: "error" });
    }
  };
  const show = async (step: number) => {
    if (open === step) return setOpen(undefined);
    setOpen(step);
    setDiff("Loading…");
    setDiff((await client.runDiff(runId, step).catch(() => "Couldn't load the diff.")) || "No changes.");
  };
  return (
    <div className="rounded-xl border border-border bg-surface text-[13px]">
      <div className="flex flex-wrap items-center gap-2 border-b border-border px-4 py-2.5">
        <GitCommitHorizontal className="h-4 w-4 text-muted" aria-hidden />
        <span className="font-medium">
          Changed {files.size} file{files.size === 1 ? "" : "s"}
        </span>
        <span className="text-muted">· checkpointed in git, your branch untouched</span>
        {canRun && (
          <button
            type="button"
            disabled={asked}
            onClick={async () => {
              try {
                await client.restoreRun(runId, 0);
                setAsked(true);
                toast({ text: "Undo requested. Approve it in the Inbox (or on your phone) to restore the files.", tone: "info" });
              } catch {
                toast({ text: "Couldn't request the undo.", tone: "error" });
              }
            }}
            className="ml-auto flex cursor-pointer items-center gap-1 rounded-md border border-border px-2 py-1 text-[12px] hover:border-warning/60 hover:text-warning disabled:opacity-60"
          >
            <Undo2 className="h-3.5 w-3.5" aria-hidden />
            {asked ? "Waiting for approval" : "Undo these changes"}
          </button>
        )}
      </div>
      <ul>
        {steps.map((c) => (
          <li key={c.step} className="border-b border-border last:border-b-0">
            {c.files.map((f, i) => {
              const path = f.slice(2);
              return (
                <div key={f} className="group flex items-center gap-2 px-4 py-1.5 hover:bg-accent">
                  <button
                    type="button"
                    onClick={() => void show(c.step)}
                    aria-expanded={open === c.step}
                    className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left"
                  >
                    <ChevronRight
                      className={cx("h-3.5 w-3.5 shrink-0 text-muted transition-transform", open === c.step && "rotate-90", i > 0 && "invisible")}
                      aria-hidden
                    />
                    <span className={cx("truncate font-mono text-[12px]", (kept.has(path) || undone.has(path)) && "text-muted", undone.has(path) && "line-through")}>
                      <span className={cx("mr-1.5", f.startsWith("A") ? "text-success" : f.startsWith("D") ? "text-danger" : "text-warning")}>{f[0]}</span>
                      {path}
                    </span>
                  </button>
                  {undone.has(path) ? (
                    <span className="text-[11px] text-warning">undo asked</span>
                  ) : kept.has(path) ? (
                    <span className="text-[11px] text-success">kept</span>
                  ) : canRun ? (
                    <span className="flex items-center gap-1 opacity-70 group-hover:opacity-100">
                      <button
                        type="button"
                        onClick={() => setKept((s) => new Set(s).add(path))}
                        className="cursor-pointer rounded border border-border px-1.5 py-0.5 text-[11px] hover:border-success/60 hover:text-success"
                      >
                        Keep
                      </button>
                      <button
                        type="button"
                        onClick={() => void undoFile(path)}
                        className="cursor-pointer rounded border border-border px-1.5 py-0.5 text-[11px] hover:border-danger/60 hover:text-danger"
                      >
                        Undo
                      </button>
                    </span>
                  ) : null}
                </div>
              );
            })}
            {open === c.step && (
              <pre className="max-h-80 overflow-auto border-t border-border bg-background px-4 py-2 font-mono text-[12px] leading-relaxed">
                {diff.split("\n").map((l, i) => (
                  <span
                    key={i}
                    className={cx("block", l.startsWith("+") && !l.startsWith("+++") ? "text-success" : l.startsWith("-") && !l.startsWith("---") ? "text-danger" : l.startsWith("@@") ? "text-ai-foreground" : "")}
                  >
                    {l || " "}
                  </span>
                ))}
              </pre>
            )}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** How the latest turn's prompt was built (memory engine M1): the tiers,
 * their sizes and why each is in. Structure only, never content. */
function ContextRow({ turn, info }: { turn: number; info: ContextInfo }) {
  const dropped = info.tiers.reduce((n, t) => n + (t.dropped ?? 0), 0);
  const pct = info.budget > 0 ? Math.round(info.pressure * 100) : null;
  return (
    <details className="rounded-lg border border-border bg-surface px-3 py-1.5 text-[12px] text-muted">
      <summary className="cursor-pointer select-none">
        Context for turn {turn}: {info.tokens.toLocaleString()} tokens
        {pct !== null ? ` of ${info.budget.toLocaleString()} (${pct}%)` : " (model window unknown, nothing left out)"}
        {dropped > 0 ? ` · ${dropped} older messages left out` : ""}
        {info.switch ? ` · ${info.switch}` : ""}
      </summary>
      {(info.model || info.window) && (
        <p className="mt-1">
          {info.model ? `Model: ${info.model}` : ""}
          {info.model && info.window ? " · " : ""}
          {info.window ? `Window: ${info.window.toLocaleString()} tokens` : ""}
        </p>
      )}
      <table className="mt-1.5 w-full text-left">
        <thead>
          <tr className="text-[11px] uppercase tracking-wide">
            <th className="py-0.5 pr-3 font-medium">Tier</th>
            <th className="py-0.5 pr-3 font-medium">Messages</th>
            <th className="py-0.5 pr-3 font-medium">Tokens</th>
            <th className="py-0.5 font-medium">Why</th>
          </tr>
        </thead>
        <tbody>
          {info.tiers.map((t) => (
            <tr key={t.tier}>
              <td className="py-0.5 pr-3">
                {t.tier}. {t.name}
              </td>
              <td className="py-0.5 pr-3">{t.dropped ? `${t.messages} (${t.dropped} left out)` : t.messages}</td>
              <td className="py-0.5 pr-3">{t.tokens.toLocaleString()}</td>
              <td className="py-0.5">{t.why}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {info.ledger && Object.keys(info.ledger).length > 0 && (
        <p className="mt-1">
          Run ledger:{" "}
          {Object.entries(info.ledger)
            .map(([k, v]) => `${v} ${k}`)
            .join(", ")}
        </p>
      )}
    </details>
  );
}

function InterruptedCard({ sessionId, runId }: { sessionId: string; runId: string }) {
  const canRun = useCan("agents:run");
  const [busy, setBusy] = useState(false);
  return (
    <div className="flex flex-wrap items-center gap-3 rounded-xl border border-warning/40 bg-warning/5 px-4 py-3 text-[14px]">
      <PauseCircle className="h-5 w-5 shrink-0 text-warning" aria-hidden />
      <p className="min-w-0 flex-1">
        The server stopped during this run. Resuming picks up from its last step; nothing that may already have run is repeated.
      </p>
      {canRun && (
        <button
          type="button"
          disabled={busy}
          onClick={() => {
            setBusy(true);
            void client.resumeRun(sessionId, runId).finally(() => setBusy(false));
          }}
          className="cursor-pointer rounded-lg bg-primary px-3 py-1.5 text-[13px] font-medium text-white transition-opacity duration-150 hover:opacity-90 disabled:opacity-60"
        >
          {busy ? "Resuming…" : "Resume"}
        </button>
      )}
    </div>
  );
}

function Item({
  item,
  viewMode,
  highlightApproval,
  sessionId,
}: {
  item: TranscriptItem;
  viewMode: ViewMode;
  highlightApproval?: string;
  sessionId: string;
}) {
  switch (item.kind) {
    case "user":
      return (
        <div className="flex justify-end">
          <div
            className={cx(
              "max-w-[85%] rounded-xl bg-surface-2 px-4 py-2.5 text-[15px] leading-relaxed",
              item.queued && "border border-dashed border-border opacity-70",
            )}
          >
            <UserText text={item.text} />
            {item.queued && <p className="mt-1 text-[12px] text-muted">Will send after this step</p>}
          </div>
        </div>
      );
    case "assistant":
      return (
        <div className="text-[15px]">
          <RichText text={item.text || " "} streaming={item.streaming} />
        </div>
      );
    case "tools":
      return <ToolGroup tool={item.tool} steps={item.steps} viewMode={viewMode} />;
    case "changes":
      return <ChangesCard runId={item.runId} />;
    case "browser":
      return <BrowserCard item={item} />;
    case "interrupted":
      return <InterruptedCard sessionId={sessionId} runId={item.runId} />;
    case "readonly":
      return <ReadOnlyCard text={item.text} />;
    case "skill":
      return (
        <p className="inline-flex items-center gap-1.5 rounded-full bg-ai/15 px-2.5 py-0.5 text-[12px] font-medium text-ai-foreground" title={item.hash ? `SKILL.md ${item.hash.slice(0, 16)}` : undefined}>
          <BookOpen className="h-3.5 w-3.5" aria-hidden />
          Using skill <span className="font-mono">{item.name}</span>
        </p>
      );
    case "context":
      return <ContextRow turn={item.turn} info={item.info} />;
    case "approval":
      return <ApprovalCard approvalId={item.approvalId} highlight={item.approvalId === highlightApproval} />;
    case "status":
      return (
        <p
          className={cx(
            "inline-flex items-center gap-2 rounded-full px-2.5 py-0.5 text-[12px] font-medium",
            item.tone === "warning" ? "bg-warning/15 text-warning" : item.tone === "danger" ? "bg-danger/15 text-danger" : "bg-ai/15 text-ai-foreground",
          )}
        >
          <span className="h-1.5 w-1.5 rounded-full bg-current" aria-hidden />
          {item.text}
        </p>
      );
    case "answers":
      return (
        <dl className="rounded-xl border border-border bg-surface px-4 py-2.5 text-[13px]">
          {item.pairs.map((p) => (
            <div key={p.label} className="flex gap-2 py-0.5">
              <dt className="text-muted">{p.label}:</dt>
              <dd>{p.value}</dd>
            </div>
          ))}
        </dl>
      );
  }
}

function exportMarkdown(title: string, items: TranscriptItem[]) {
  const lines = [`# ${title}`, ""];
  for (const i of items) {
    if (i.kind === "user") lines.push(`**You:** ${i.text}`, "");
    if (i.kind === "assistant") lines.push(i.text, "");
    if (i.kind === "tools") lines.push(...i.steps.map((s) => `- ${s.status === "failed" ? "✗" : "✓"} ${s.label}`), "");
  }
  const url = URL.createObjectURL(new Blob([lines.join("\n")], { type: "text/markdown" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = `${title.replace(/[^\w-]+/g, "-").slice(0, 60)}.md`;
  a.click();
  URL.revokeObjectURL(url);
}

// Keyed by session id so each conversation starts with fresh local state
// (view mode, tray, scroll) instead of resetting it in effects.
export function ChatPage() {
  const { id = "" } = useParams();
  return <Conversation key={id} id={id} />;
}

function Conversation({ id }: { id: string }) {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const items = useTranscript(id);
  const running = useIsRunning(id);
  const canRun = useCan("agents:run");
  const questions = useQuestions(id);
  const plan = usePlan(id);
  const { data: sessions } = useSessions();
  const session = sessions?.find((s) => s.id === id);
  const defaultView = useUIStore((s) => s.viewMode);
  const [viewMode, setViewMode] = useState<ViewMode>(defaultView);
  const [trayClosed, setTrayClosed] = useState(false);
  const togglePanel = useUIStore((s) => s.togglePanel);
  const panel = useUIStore((s) => s.panel);
  const openPanel = useUIStore((s) => s.openPanel);
  const toast = useUIStore((s) => s.toast);
  const scroller = useRef<HTMLDivElement | null>(null);
  const [atBottom, setAtBottom] = useState(true);
  const [renaming, setRenaming] = useState(false);
  const [autonomyOpen, setAutonomyOpen] = useState(false);
  const [runsOpen, setRunsOpen] = useState(false);
  const [draftTitle, setDraftTitle] = useState("");
  // Long runs open their progress panel by default.
  useEffect(() => {
    if (plan && !panel) openPanel({ type: "run", sessionId: id });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, !!plan]);

  // Stick to the bottom while output streams, unless the user scrolled up.
  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && atBottom) el.scrollTop = el.scrollHeight;
  }, [items, atBottom]);

  const openQuestions = questions && Object.keys(questions.answers).length < questions.questions.length ? questions : undefined;
  const title = session?.title ?? "Conversation";
  const currentStep = plan ? plan.steps.findIndex((s) => s.status === "current") + 1 : 0;

  const send = (text: string, { queue, check, network }: { queue: boolean; check?: string; network?: "on" | "off" }) => {
    if (running && !queue) client.stop(id);
    // The composer's mode (Agent, Chat, Team) applies to follow-ups too; it
    // used to be fixed to Agent here, so the picker did nothing in a chat.
    void client.send(id, text, { mode: useUIStore.getState().mode, model: useUIStore.getState().model, workspace: useUIStore.getState().workspace, check, network, access: useUIStore.getState().access || undefined });
    setAtBottom(true);
  };

  if (!session && sessions) {
    return <EmptyState icon={<ListChecks className="h-8 w-8" />} title="This conversation doesn't exist" body="It may have been deleted." />;
  }

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border px-4">
        {session && session.status !== "done" && <StatusIcon status={session.status} />}
        {renaming ? (
          <form
            className="min-w-0 flex-1"
            onSubmit={(e) => {
              e.preventDefault();
              if (draftTitle.trim()) client.rename(id, draftTitle.trim());
              setRenaming(false);
            }}
          >
            <input
              autoFocus
              aria-label="Conversation name"
              value={draftTitle}
              onChange={(e) => setDraftTitle(e.target.value)}
              onBlur={() => setRenaming(false)}
              onKeyDown={(e) => e.key === "Escape" && setRenaming(false)}
              className="h-8 w-full max-w-md rounded border border-primary bg-surface px-2 text-[15px] font-medium outline-none"
            />
          </form>
        ) : (
          <Popover
            label="Conversation actions"
            width="w-64"
            trigger={({ toggle, ref, open }) => (
              <button
                ref={ref}
                type="button"
                onClick={toggle}
                aria-expanded={open}
                className="flex min-w-0 cursor-pointer items-center gap-1 rounded px-2 py-1 text-[15px] font-medium hover:bg-accent"
              >
                <span className="truncate">{title}</span>
                <ChevronDown className="h-4 w-4 shrink-0 text-muted" aria-hidden />
              </button>
            )}
          >
            {(close) => (
              <>
                <p className="px-2.5 pb-1 pt-1.5 text-[12px] text-muted">Activity view</p>
                {(["normal", "thinking", "verbose"] as const).map((v) => (
                  <MenuItem
                    key={v}
                    checked={viewMode === v}
                    onSelect={() => (setViewMode(v), close())}
                    hint={
                      v === "normal"
                        ? "Steps collapsed; results shown"
                        : v === "thinking"
                          ? "Also shows the agent's reasoning"
                          : "Every tool call and its output"
                    }
                  >
                    <span className="capitalize">{v}</span>
                  </MenuItem>
                ))}
                <div className="my-1 border-t border-border" />
                <MenuItem icon={<Pin className="h-4 w-4" />} onSelect={() => (client.setPinned(id, !session?.pinned), close())}>
                  {session?.pinned ? "Unpin" : "Pin"}
                </MenuItem>
                <MenuItem
                  icon={<Pencil className="h-4 w-4" />}
                  onSelect={() => {
                    close();
                    setDraftTitle(title);
                    setRenaming(true);
                  }}
                >
                  Rename
                </MenuItem>
                <MenuItem icon={<Download className="h-4 w-4" />} onSelect={() => (close(), exportMarkdown(title, items))}>
                  Export as Markdown
                </MenuItem>
                <MenuItem
                  danger
                  icon={<Trash2 className="h-4 w-4" />}
                  onSelect={() => {
                    close();
                    client.remove(id);
                    toast({ text: `Deleted “${title}”`, tone: "info" });
                    navigate("/");
                  }}
                >
                  Delete
                </MenuItem>
              </>
            )}
          </Popover>
        )}
        <span className="flex-1" />
        <button
          type="button"
          onClick={() => setRunsOpen(true)}
          className="flex h-8 cursor-pointer items-center gap-1.5 rounded border border-border px-2.5 text-[13px] hover:bg-accent"
        >
          Runs
        </button>
        <Dialog open={runsOpen} onClose={() => setRunsOpen(false)} title="Runs in this chat" className="max-w-3xl">
          <div className="max-h-[75vh] overflow-y-auto px-5 py-4">{runsOpen && <RunTree sessionId={id} />}</div>
        </Dialog>
        <button
          type="button"
          onClick={() => setAutonomyOpen(true)}
          className="flex h-8 cursor-pointer items-center gap-1.5 rounded border border-border px-2.5 text-[13px] hover:bg-accent"
        >
          Autonomy
        </button>
        <Dialog open={autonomyOpen} onClose={() => setAutonomyOpen(false)} title="Autonomy for this chat" className="max-w-2xl">
          <div className="max-h-[75vh] overflow-y-auto px-5 py-4">{autonomyOpen && <AutonomyCard sessionId={id} />}</div>
        </Dialog>
        {plan && (
          <button
            type="button"
            onClick={() => togglePanel({ type: "run", sessionId: id })}
            aria-pressed={panel?.type === "run"}
            className="flex h-8 cursor-pointer items-center gap-1.5 rounded border border-border px-2.5 text-[13px] hover:bg-accent"
          >
            <ListChecks className="h-4 w-4 text-primary" aria-hidden />
            Step {currentStep} of {plan.steps.length}
          </button>
        )}
      </header>

      <div
        ref={scroller}
        onScroll={(e) => {
          const el = e.currentTarget;
          setAtBottom(el.scrollHeight - el.scrollTop - el.clientHeight < 80);
        }}
        className="relative flex-1 overflow-y-auto"
      >
        <div className="mx-auto max-w-3xl space-y-5 px-5 py-6" aria-live="polite" aria-relevant="additions">
          {items.map((item) => (
            <Item key={item.id} item={item} viewMode={viewMode} highlightApproval={params.get("approval") ?? undefined} sessionId={id} />
          ))}
        </div>
      </div>

      <div className="relative shrink-0 px-5 pb-4">
        {!atBottom && (
          <button
            type="button"
            onClick={() => setAtBottom(true)}
            className="absolute -top-12 left-1/2 flex -translate-x-1/2 cursor-pointer items-center gap-1 rounded-full border border-border bg-surface px-3 py-1.5 text-[12px] shadow-lg hover:bg-accent"
          >
            <ArrowDown className="h-3.5 w-3.5" aria-hidden />
            Latest
          </button>
        )}
        <div className="mx-auto max-w-3xl">
          {openQuestions && !trayClosed && <QuestionTray set={openQuestions} onClose={() => setTrayClosed(true)} />}
          {!canRun ? (
            <p className="rounded-xl border border-border bg-surface px-4 py-3 text-center text-[13px] text-muted">
              You can read this session. Sending needs permission to run agents.
            </p>
          ) : (
          <Composer
            draftKey={id}
            running={running}
            onSend={send}
            onStop={() => client.stop(id)}
            placeholder={openQuestions && !trayClosed ? "Or reply in your own words…" : "Reply"}
            compact={!!openQuestions && !trayClosed}
          />
          )}
          <p className="mt-1.5 text-center text-[11px] text-muted">Gubern's agent can make mistakes. Changes outside the workspace always ask first.</p>
        </div>
      </div>
    </div>
  );
}

// A sent message: what the person wrote, with "@" attachments as chips (the
// file text travels inline for the agent; the bubble doesn't repeat it).
function UserText({ text }: { text: string }) {
  const { body, files } = splitAttachments(text);
  return (
    <>
      {body}
      {files.length > 0 && (
        <span className="mt-2 flex flex-wrap gap-1.5">
          {files.map((f, i) => (
            <span key={`${f}-${i}`} className="inline-flex items-center gap-1 rounded-full bg-surface-3 px-2 py-0.5 text-[12px] text-secondary-foreground">
              <Paperclip className="h-3 w-3" aria-hidden />
              {f}
            </span>
          ))}
        </span>
      )}
    </>
  );
}
