import { useState } from "react";
import { GitBranch, GitCommitHorizontal, RefreshCw, Upload } from "lucide-react";
import { useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { client } from "../../data/client";
import { useUIStore } from "../../store";
import { Button, InlineError, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";

// The Git panel for one workspace (owner's request, 2026-11-14): branch and
// upstream, changed files with their diffs, a commit, and a push that first
// asks for an approval (it leaves this computer).

const REASON: Record<string, string> = {
  "not-a-repo": "This folder has no git repository.",
  "no-git": "Git isn't installed on this computer.",
  "nothing-to-commit": "Nothing to commit.",
  "no-upstream": "This branch has no upstream to push to.",
};
const why = (e: unknown) => REASON[(e as { reason?: string }).reason ?? ""] ?? (e as Error).message;

export function GitPanel({ workspace }: { workspace: string }) {
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const navigate = useNavigate();
  const status = useQuery({ queryKey: ["gubern", "git", workspace], queryFn: () => client.gitStatus(workspace) });
  const [open, setOpen] = useState<string | undefined>();
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [msg, setMsg] = useState("");
  const [busy, setBusy] = useState<"commit" | "push" | undefined>();
  const diff = useQuery({ queryKey: ["gubern", "git-diff", workspace, open], queryFn: () => client.gitDiff(workspace, open!), enabled: !!open });
  const refresh = () => void qc.invalidateQueries({ queryKey: ["gubern", "git", workspace] });

  if (status.isLoading) return <Skeleton className="h-24" />;
  if (status.error) return <InlineError message={why(status.error)} onRetry={() => void status.refetch()} />;
  const st = status.data!;

  const commit = async () => {
    setBusy("commit");
    try {
      const hash = await client.gitCommit(workspace, msg, [...picked]);
      toast({ text: `Committed ${hash}`, tone: "success" });
      setMsg("");
      setPicked(new Set());
      refresh();
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setBusy(undefined);
    }
  };
  const push = async () => {
    setBusy("push");
    try {
      const { approvalId } = await client.gitPush(workspace);
      toast({ text: "Push asked for. It runs once the approval is decided.", tone: "info" });
      navigate(`/inbox?approval=${encodeURIComponent(approvalId)}`);
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setBusy(undefined);
    }
  };

  return (
    <div className="space-y-3 rounded-lg border border-border bg-background p-3 text-[13px]">
      <div className="flex flex-wrap items-center gap-2">
        <GitBranch className="h-4 w-4 text-primary" aria-hidden />
        <span className="font-semibold">{st.branch || "(no branch)"}</span>
        <span className="font-mono text-[12px] text-muted">{st.upstream ? `→ ${st.upstream}` : "no upstream"}</span>
        {st.ahead > 0 && <span className="rounded bg-primary/15 px-1.5 font-mono text-[11px] text-primary">↑{st.ahead}</span>}
        {st.behind > 0 && <span className="rounded bg-warning/15 px-1.5 font-mono text-[11px] text-warning">↓{st.behind}</span>}
        <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-muted">{st.lastHash && `${st.lastHash} ${st.lastSubject}`}</span>
        <button type="button" aria-label="Refresh" onClick={refresh} className="cursor-pointer rounded p-1 text-muted hover:bg-surface-2">
          <RefreshCw className="h-3.5 w-3.5" />
        </button>
        {st.upstream && st.ahead > 0 && (
          <Button size="sm" busy={busy === "push"} icon={<Upload className="h-3.5 w-3.5" />} onClick={() => void push()}>
            Push {st.ahead} (asks for approval)
          </Button>
        )}
      </div>
      {st.files.length === 0 ? (
        <p className="text-muted">Nothing changed since the last commit.</p>
      ) : (
        <>
          <ul className="divide-y divide-border rounded-md border border-border">
            {st.files.map((f) => (
              <li key={f.path}>
                <div className="flex items-center gap-2 px-2 py-1.5">
                  <input
                    type="checkbox"
                    aria-label={`Include ${f.path}`}
                    checked={picked.has(f.path)}
                    onChange={(e) =>
                      setPicked((s) => {
                        const n = new Set(s);
                        if (e.target.checked) n.add(f.path);
                        else n.delete(f.path);
                        return n;
                      })
                    }
                  />
                  <button type="button" onClick={() => setOpen(open === f.path ? undefined : f.path)} className="min-w-0 flex-1 cursor-pointer truncate text-left font-mono text-[12px] hover:underline">
                    {f.path}
                  </button>
                  <span className={cx("text-[11px]", f.status.trim() === "??" || f.status.trim() === "A" ? "text-success" : f.status.trim() === "D" ? "text-danger" : "text-warning")}>
                    {f.status.trim() === "??" ? "new" : f.status.trim() === "D" ? "deleted" : f.status.trim() === "A" ? "added" : "changed"}
                  </span>
                </div>
                {open === f.path && (
                  <pre className="max-h-72 overflow-auto border-t border-border px-3 py-2 font-mono text-[12px] leading-relaxed">
                    {(diff.data ?? "Loading…").split("\n").map((l, i) => (
                      <span
                        key={i}
                        className={cx(
                          "block",
                          l.startsWith("+") && !l.startsWith("+++") ? "text-success" : l.startsWith("-") && !l.startsWith("---") ? "text-danger" : l.startsWith("@@") ? "text-ai-foreground" : "text-muted",
                        )}
                      >
                        {l || " "}
                      </span>
                    ))}
                  </pre>
                )}
              </li>
            ))}
          </ul>
          <div className="flex gap-2">
            <input
              value={msg}
              onChange={(e) => setMsg(e.target.value)}
              placeholder="Commit message: what changed, and why"
              aria-label="Commit message"
              className="h-8 min-w-0 flex-1 rounded-md border border-border bg-surface px-2 text-[13px] outline-none focus:border-primary"
            />
            <Button size="sm" variant="primary" busy={busy === "commit"} disabled={!msg.trim()} icon={<GitCommitHorizontal className="h-3.5 w-3.5" />} onClick={() => void commit()}>
              {picked.size ? `Commit ${picked.size}` : "Commit all"}
            </Button>
          </div>
          <p className="text-[12px] text-muted">Commits stay on this computer; nothing is pushed until a push is approved.</p>
        </>
      )}
    </div>
  );
}
