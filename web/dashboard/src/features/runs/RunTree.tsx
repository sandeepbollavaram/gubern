import { useEffect, useState } from "react";
import { GitBranch, OctagonX } from "lucide-react";
import { cancelRun, listRuns, runEvents, runTree, treeLive, type RunEvent, type RunNode, type RunRecord } from "../../data/runs";
import { getAutonomy, type AutonomyView } from "../../data/autonomy";
import { usingMock } from "../../data/client";
import { Button } from "../../ui/primitives";
import { cx } from "../../ui/util";

// The run tree of a chat (R3 G-2, durable). Every run, child run and figure
// shown comes from the server's records: nothing is inferred in the browser.
// It refreshes every few seconds only while some run in the tree is still
// going, and on demand.

const STATUS_TONE: Record<string, string> = {
  done: "text-success",
  running: "text-primary",
  waiting_approval: "text-warning",
  verifying: "text-primary",
  failed: "text-danger",
  cancelled: "text-muted",
  interrupted: "text-warning",
};

function when(s?: string) {
  return s ? new Date(s).toLocaleTimeString() : "—";
}

function Node({ n, depth, selected, onSelect }: { n: RunNode; depth: number; selected: string; onSelect: (id: string) => void }) {
  return (
    <li>
      <button
        type="button"
        onClick={() => onSelect(n.id)}
        aria-current={selected === n.id ? "true" : undefined}
        className={cx("flex w-full cursor-pointer items-center gap-2 rounded px-2 py-1 text-left text-[13px] hover:bg-accent", selected === n.id && "bg-selected")}
        style={{ paddingLeft: 8 + depth * 18 }}
      >
        {depth > 0 && <GitBranch className="h-3.5 w-3.5 shrink-0 text-muted" aria-hidden />}
        <span className="min-w-0 flex-1 truncate">{n.title || n.id}</span>
        <span className={cx("shrink-0 text-[12px]", STATUS_TONE[n.status] ?? "text-muted")}>{n.status.replace("_", " ")}</span>
        <span className="w-20 shrink-0 text-right text-[12px] tabular-nums text-muted">{n.tokens.toLocaleString()} tok</span>
      </button>
      {n.children.length > 0 && (
        <ul aria-label={`Child runs of ${n.title || n.id}`}>
          {n.children.map((c) => (
            <Node key={c.id} n={c} depth={depth + 1} selected={selected} onSelect={onSelect} />
          ))}
        </ul>
      )}
    </li>
  );
}

function find(n: RunNode, id: string): RunNode | undefined {
  if (n.id === id) return n;
  for (const c of n.children) {
    const f = find(c, id);
    if (f) return f;
  }
  return undefined;
}

/** The runs of one chat, as trees, with the selected run's timeline. */
export function RunTree({ sessionId }: { sessionId: string }) {
  const [limit, setLimit] = useState(10);
  const [runs, setRuns] = useState<RunRecord[] | null>(null);
  const [rootId, setRootId] = useState("");
  const [tree, setTree] = useState<RunNode | null>(null);
  const [selected, setSelected] = useState("");
  const [events, setEvents] = useState<RunEvent[]>([]);
  const [auto, setAuto] = useState<AutonomyView | null>(null);
  const [error, setError] = useState("");
  const [tick, setTick] = useState(0);

  // The chat's runs (paged) and its autonomy level, which every child inherits.
  useEffect(() => {
    let live = true;
    Promise.all([listRuns(sessionId, limit), getAutonomy(sessionId).catch(() => null)])
      .then(([rs, a]) => {
        if (!live) return;
        setRuns(rs);
        setAuto(a);
        setRootId((cur) => cur || rs[0]?.id || "");
      })
      .catch(() => live && setError("The runs couldn't be loaded."));
    return () => {
      live = false;
    };
  }, [sessionId, limit, tick]);

  // The selected root's tree.
  useEffect(() => {
    if (!rootId) return;
    let live = true;
    runTree(rootId)
      .then(({ tree: t }) => {
        if (!live) return;
        setTree(t);
        setSelected((cur) => (cur && find(t, cur) ? cur : t.id));
      })
      .catch(() => live && setError("The run tree couldn't be loaded."));
    return () => {
      live = false;
    };
  }, [rootId, tick]);

  // The selected run's own timeline.
  useEffect(() => {
    if (!selected) return;
    let live = true;
    runEvents(selected)
      .then(({ events: e }) => live && setEvents(e.filter((x) => x.type !== "text")))
      .catch(() => live && setEvents([]));
    return () => {
      live = false;
    };
  }, [selected, tick]);

  // Refresh only while something in the tree is still going.
  const going = !!tree && treeLive(tree);
  useEffect(() => {
    if (!going) return;
    const t = setInterval(() => setTick((n) => n + 1), 4000);
    return () => clearInterval(t);
  }, [going]);

  if (usingMock) return null;
  if (error)
    return (
      <p role="alert" className="text-[13px] text-danger">
        {error}{" "}
        <button type="button" className="underline" onClick={() => (setError(""), setTick((n) => n + 1))}>
          Retry
        </button>
      </p>
    );
  if (!runs) return <p className="text-[13px] text-muted">Loading runs…</p>;
  if (runs.length === 0) return <p className="text-[13px] text-muted">This chat has no recorded runs yet.</p>;

  const sel = tree ? find(tree, selected) : undefined;
  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2 text-[13px]">
        <label className="flex items-center gap-1">
          <span className="text-muted">Run</span>
          <select value={rootId} onChange={(e) => (setRootId(e.target.value), setSelected(""))} className="h-8 rounded border border-border bg-background px-2" aria-label="Run">
            {runs.map((r) => (
              <option key={r.id} value={r.id}>
                {(r.title || r.id).slice(0, 60)} · {r.status}
              </option>
            ))}
          </select>
        </label>
        {runs.length >= limit && (
          <Button size="sm" variant="ghost" onClick={() => setLimit(limit + 10)}>
            Older runs
          </Button>
        )}
        <Button size="sm" variant="ghost" onClick={() => setTick((n) => n + 1)}>
          Refresh
        </Button>
        {auto && (
          <span className="text-muted">
            Children inherit this chat's level: <strong>{auto.level}</strong> {auto.level_name}
          </span>
        )}
      </div>
      {tree && (
        <ul aria-label="Run tree" className="rounded border border-border p-1">
          <Node n={tree} depth={0} selected={selected} onSelect={setSelected} />
        </ul>
      )}
      {sel && (
        <section aria-label="Selected run" className="space-y-2 rounded border border-border p-3 text-[13px]">
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
            <strong className="min-w-0 truncate">{sel.title || sel.id}</strong>
            <span className={STATUS_TONE[sel.status] ?? "text-muted"}>{sel.status.replace("_", " ")}</span>
            <span className="text-muted">
              {when(sel.started_at)} → {when(sel.ended_at)}
            </span>
            {sel.parent_id && <span className="text-muted">child of {sel.parent_id.slice(0, 12)}</span>}
          </div>
          <p className="text-muted">
            {sel.turns} model turns · {sel.tokens.toLocaleString()} tokens · {sel.steps} tool steps · {sel.approvals_requested} approvals asked
            {sel.outcome ? ` · outcome: ${sel.outcome}` : ""}
          </p>
          {!sel.parent_id && LIVE_STATUSES.has(sel.status) && (
            <div className="flex items-center gap-2">
              <Button size="sm" variant="danger" onClick={() => void cancelRun(sel.id).then(() => setTick((n) => n + 1))}>
                Cancel this run
              </Button>
              <span className="flex items-center gap-1 text-[12px] text-muted">
                <OctagonX className="h-3.5 w-3.5" aria-hidden /> Cancelling a run stops its child runs too; the emergency stop (Inbox) stops every run.
              </span>
            </div>
          )}
          <ol aria-label="Timeline" className="max-h-64 space-y-0.5 overflow-y-auto font-mono text-[12px]">
            {events.length === 0 && <li className="text-muted">No events recorded for this run.</li>}
            {events.map((e, i) => (
              <li key={`${e.seq ?? i}-${e.type}`} className="flex gap-2">
                <span className="w-16 shrink-0 text-muted">{e.at ? new Date(e.at).toLocaleTimeString() : ""}</span>
                <span className="w-36 shrink-0">{e.type}</span>
                <span className="min-w-0 truncate text-muted">{e.tool ?? ""} {e.label ?? ""} {e.status ?? ""} {e.text ?? ""}</span>
              </li>
            ))}
          </ol>
        </section>
      )}
    </div>
  );
}

const LIVE_STATUSES = new Set(["running", "waiting_approval", "verifying"]);
