import { useEffect, useRef, useState } from "react";
import { Link, useParams } from "react-router";
import { useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ArrowLeft, ChevronDown, ChevronRight, CircleAlert, FileText, Folder, Info, Lock, RefreshCw, Save, TriangleAlert } from "lucide-react";
import { client, useWorkspaceList } from "../../data/client";
import type { Diagnostic, Diagnostics, FileEntry, SymbolQuery, SymbolResult } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, EmptyState, IconButton, InlineError, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { GitPanel } from "../library/GitPanel";
import { MAX_EDIT, isTextFile, offsetOfLine, positionAt, relativeTo, sortDiagnostics, summarize } from "./editorHelpers";

// Studio (E12 stage 1): one workspace in one place: its files, an editor
// with the language server's diagnostics, and its git state, commit and
// push. Nothing here is a second path: files go through PC files (the
// owner's switch, the protected boundary, audit before every write), git
// through the workspace git API (a push asks for an approval).

const why = (e: unknown) => {
  const r = (e as { reason?: string; status?: number }).reason;
  if (r === "files-off") return "PC files are off.";
  if (r === "files-read-only") return "PC files are read-only.";
  if (r === "protected") return "This is Gubern's own protected state; it can't be changed here.";
  return (e as Error).message || "Something went wrong.";
};

export function Studio() {
  const { name = "" } = useParams();
  const list = useWorkspaceList();
  const access = useQuery({ queryKey: ["gubern", "files-access"], queryFn: () => client.filesAccess() });
  const [open, setOpen] = useState<FileEntry | undefined>();
  // Where to put the cursor in the file that was opened from a search result.
  const [jump, setJump] = useState<{ path: string; line: number; col: number } | undefined>();
  const ws = list.data?.workspaces.find((w) => w.name === name);

  if (list.isLoading || access.isLoading) return <Skeleton className="m-6 h-64" />;
  if (list.error) return <InlineError message="Couldn't load workspaces." onRetry={() => void list.refetch()} />;
  if (!ws) {
    return (
      <div className="p-8">
        <EmptyState icon={<Folder className="h-9 w-9" />} title={`No workspace named ${name}`} body="Pick one on the Workspaces page." action={<Link to="/workspaces" className="text-primary underline">Workspaces</Link>} />
      </div>
    );
  }
  const mode = access.data?.mode ?? "off";
  const writable = mode === "write";
  // Opens a workspace-relative place found by navigation.
  const openAt = (rel: string, line: number, col: number) => {
    const sep = ws.path.includes("\\") ? "\\" : "/";
    const path = ws.path.replace(/[\\/]+$/, "") + sep + rel.split("/").join(sep);
    setJump({ path, line, col });
    if (open?.path !== path) setOpen({ path, name: rel.split("/").pop() ?? rel, dir: false, size: 0 } as FileEntry);
  };

  return (
    <div className="flex h-full flex-col overflow-hidden">
      <header className="flex flex-wrap items-center gap-3 border-b border-border px-4 py-2.5">
        <Link to="/workspaces" aria-label="Back to workspaces" className="rounded p-1 text-muted hover:bg-surface-2">
          <ArrowLeft className="h-4 w-4" />
        </Link>
        <h1 className="text-[15px] font-semibold">{ws.name}</h1>
        <span className="min-w-0 flex-1 truncate font-mono text-[12px] text-muted" title={ws.path}>
          {ws.path}
        </span>
        <span className={cx("rounded px-2 py-0.5 text-[11px]", writable ? "bg-success/15 text-success" : "bg-warning/15 text-warning")}>
          {mode === "write" ? "Files: read and write" : mode === "read" ? "Files: read-only" : "Files: off"}
        </span>
      </header>
      {mode === "off" && (
        <p role="status" className="border-b border-border bg-warning/10 px-4 py-2 text-[13px]">
          PC files are off, so Studio can't show this folder's files. A person at this computer can turn them on in <Link to="/files" className="underline">Files</Link>. Git below still works.
        </p>
      )}
      <div className="grid min-h-0 flex-1 grid-cols-1 gap-0 overflow-auto lg:grid-cols-[240px_minmax(0,1fr)] xl:grid-cols-[240px_minmax(0,1fr)_380px] xl:overflow-hidden">
        <nav aria-label="Files" className="min-h-0 overflow-auto border-b border-border p-2 lg:border-b-0 lg:border-r">
          {mode === "off" ? <p className="p-2 text-[12px] text-muted">Files are off.</p> : <Dir path={ws.path} depth={0} selected={open?.path} onOpen={setOpen} />}
        </nav>
        <section aria-label="Editor" className="flex min-h-[50vh] min-w-0 flex-col">
          {open ? (
            <Editor key={open.path} workspace={ws.name} root={ws.path} entry={open} writable={writable} jump={jump?.path === open.path ? jump : undefined} onOpenAt={openAt} />
          ) : (
            <p className="m-auto p-6 text-center text-[13px] text-muted">Pick a file on the left to open it.</p>
          )}
          <Terminal workspace={ws.name} windows={/^[A-Za-z]:/.test(ws.path)} available={!!list.data?.terminal} />
        </section>
        <aside aria-label="Git" className="min-h-0 overflow-auto border-t border-border p-3 xl:border-l xl:border-t-0">
          <GitPanel workspace={ws.name} />
        </aside>
      </div>
    </div>
  );
}

function sortEntries(entries: FileEntry[]) {
  return [...entries].filter((e) => e.name !== ".git").sort((a, b) => Number(b.dir) - Number(a.dir) || a.name.localeCompare(b.name));
}

function Dir({ path, depth, selected, onOpen }: { path: string; depth: number; selected?: string; onOpen: (e: FileEntry) => void }) {
  const q = useQuery({ queryKey: ["gubern", "studio-dir", path], queryFn: () => client.listFiles(path) });
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  if (q.isLoading) return <Skeleton className="m-1 h-5" />;
  if (q.error) return <p className="px-2 text-[12px] text-danger">{why(q.error)}</p>;
  const entries = sortEntries(q.data?.entries ?? []);
  if (!entries.length) return depth === 0 ? <p className="p-2 text-[12px] text-muted">This folder is empty.</p> : null;
  return (
    <ul role={depth === 0 ? "tree" : "group"} className="text-[13px]">
      {entries.map((e) => {
        const isOpen = expanded.has(e.path);
        const pad = { paddingLeft: 6 + depth * 12 };
        if (e.dir) {
          return (
            <li key={e.path} role="treeitem" aria-expanded={isOpen}>
              <button
                type="button"
                style={pad}
                onClick={() =>
                  setExpanded((s) => {
                    const n = new Set(s);
                    if (n.has(e.path)) n.delete(e.path);
                    else n.add(e.path);
                    return n;
                  })
                }
                className={cx("flex w-full cursor-pointer items-center gap-1 rounded py-0.5 pr-2 text-left hover:bg-surface-2", e.hidden && "text-muted")}
              >
                {isOpen ? <ChevronDown className="h-3.5 w-3.5 shrink-0" aria-hidden /> : <ChevronRight className="h-3.5 w-3.5 shrink-0" aria-hidden />}
                <Folder className="h-3.5 w-3.5 shrink-0 text-muted" aria-hidden />
                <span className="truncate">{e.name}</span>
              </button>
              {isOpen && <Dir path={e.path} depth={depth + 1} selected={selected} onOpen={onOpen} />}
            </li>
          );
        }
        return (
          <li key={e.path} role="treeitem" aria-selected={selected === e.path}>
            <button
              type="button"
              style={{ paddingLeft: 6 + depth * 12 + 18 }}
              disabled={e.protected}
              title={e.protected ? "Gubern's own protected state: listed, never opened" : e.name}
              onClick={() => onOpen(e)}
              className={cx(
                "flex w-full cursor-pointer items-center gap-1.5 rounded py-0.5 pr-2 text-left hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-60",
                selected === e.path && "bg-primary/15 text-primary",
                e.hidden && "text-muted",
              )}
            >
              {e.protected ? <Lock className="h-3.5 w-3.5 shrink-0" aria-hidden /> : <FileText className="h-3.5 w-3.5 shrink-0 text-muted" aria-hidden />}
              <span className="truncate">{e.name}</span>
            </button>
          </li>
        );
      })}
    </ul>
  );
}

function Editor({
  workspace,
  root,
  entry,
  writable,
  jump,
  onOpenAt,
}: {
  workspace: string;
  root: string;
  entry: FileEntry;
  writable: boolean;
  jump?: { line: number; col: number };
  onOpenAt: (rel: string, line: number, col: number) => void;
}) {
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const rel = relativeTo(root, entry.path);
  const editable = isTextFile(entry.name) && entry.size <= MAX_EDIT;
  const [text, setText] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [draft, setDraft] = useState<string | undefined>();
  const [saving, setSaving] = useState(false);
  const [checked, setChecked] = useState(0); // bumps the diagnostics after a save
  const area = useRef<HTMLTextAreaElement>(null);
  const gutter = useRef<HTMLPreElement>(null);

  useEffect(() => {
    if (!editable) return;
    let live = true;
    client
      .readFile(entry.path)
      .then(async (b) => live && setText(await b.text()))
      .catch((e) => live && setError(why(e)));
    return () => {
      live = false;
    };
  }, [entry.path, editable]);

  const diags = useQuery({
    queryKey: ["gubern", "studio-diagnostics", workspace, rel, checked],
    queryFn: () => client.diagnostics(workspace, rel!),
    enabled: editable && rel !== undefined && rel !== "" && text !== undefined,
    retry: false,
  });

  const value = draft ?? text ?? "";
  const dirty = draft !== undefined && draft !== text;
  const save = async () => {
    if (!dirty || !writable) return;
    setSaving(true);
    try {
      await client.writeFile(entry.path, draft!, true);
      setText(draft);
      setDraft(undefined);
      setChecked((n) => n + 1);
      void qc.invalidateQueries({ queryKey: ["gubern", "git", workspace] });
      toast({ text: `Saved ${entry.name}`, tone: "success" });
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setSaving(false);
    }
  };
  const [symbol, setSymbol] = useState<{ what: SymbolQuery; busy?: boolean; result?: SymbolResult; error?: string } | undefined>();
  // The query reads the saved file, so it waits until there are no unsaved edits.
  const ask = async (what: SymbolQuery) => {
    const el = area.current;
    if (!el || !rel) return;
    const at = positionAt(value, el.selectionStart);
    setSymbol({ what, busy: true });
    try {
      setSymbol({ what, result: await client.symbol(workspace, rel, at.line, at.col, what) });
    } catch (e) {
      const status = (e as { status?: number }).status;
      setSymbol({ what, error: status === 503 ? "No language server on this computer." : "The language server couldn't answer." });
    }
  };
  const askTitle = (what: string) => (dirty ? "Save first: the language server reads the saved file" : `The ${what} of the symbol at the cursor`);
  const goTo = (d: { line: number; col: number }) => {
    const el = area.current;
    if (!el) return;
    const at = offsetOfLine(value, d.line) + Math.max(0, d.col - 1);
    el.focus();
    el.setSelectionRange(at, at);
    const lineHeight = 20;
    el.scrollTop = Math.max(0, (d.line - 4) * lineHeight);
  };
  useEffect(() => {
    if (jump && text !== undefined) goTo(jump);
    // Only when the target or the file's text arrives.
  }, [jump, text === undefined]); // eslint-disable-line react-hooks/exhaustive-deps
  const lines = value.split("\n").length;

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex items-center gap-2 border-b border-border px-3 py-1.5">
        <p className="min-w-0 flex-1 truncate font-mono text-[12.5px]" title={entry.path}>
          {rel ?? entry.name}
          {dirty && <span className="ml-1 text-warning" aria-label="unsaved changes">●</span>}
        </p>
        {editable && (
          <>
            <Button size="sm" disabled={dirty || text === undefined} title={askTitle("definition")} onClick={() => void ask("definition")}>
              Definition
            </Button>
            <Button size="sm" disabled={dirty || text === undefined} title={askTitle("references")} onClick={() => void ask("references")}>
              References
            </Button>
            <Button size="sm" disabled={dirty || text === undefined} title={askTitle("info")} onClick={() => void ask("hover")}>
              Info
            </Button>
          </>
        )}
        {editable && (
          <Button size="sm" variant="primary" busy={saving} disabled={!dirty || !writable} icon={<Save className="h-3.5 w-3.5" />} onClick={() => void save()}>
            Save
          </Button>
        )}
      </div>
      {!editable ? (
        <p className="p-4 text-[13px] text-muted">{entry.size > MAX_EDIT ? "Too large to edit here." : "Studio edits text files only."}</p>
      ) : error ? (
        <p className="p-4 text-[13px] text-danger">{error}</p>
      ) : text === undefined ? (
        <Skeleton className="m-3 h-40" />
      ) : (
        <div className="flex min-h-0 flex-1 overflow-hidden font-mono text-[12.5px] leading-5">
          <pre ref={gutter} aria-hidden className="m-0 shrink-0 select-none overflow-hidden border-r border-border px-2 py-2 text-right text-muted">
            {Array.from({ length: lines }, (_, i) => i + 1).join("\n")}
          </pre>
          <textarea
            ref={area}
            value={value}
            readOnly={!writable}
            onChange={(e) => setDraft(e.target.value)}
            onScroll={(e) => {
              if (gutter.current) gutter.current.scrollTop = e.currentTarget.scrollTop;
            }}
            onKeyDown={(e) => {
              if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "s") {
                e.preventDefault();
                void save();
              }
            }}
            aria-label={`Contents of ${entry.name}`}
            spellCheck={false}
            wrap="off"
            className="min-h-[40vh] flex-1 resize-none bg-transparent px-3 py-2 outline-none"
          />
        </div>
      )}
      {symbol && (
        <Symbols
          state={symbol}
          onClose={() => setSymbol(undefined)}
          onPick={(l) => (l.file === rel ? goTo(l) : onOpenAt(l.file, l.line, l.col))}
        />
      )}
      {editable && text !== undefined && <Problems q={diags} onPick={goTo} onRecheck={() => setChecked((n) => n + 1)} />}
    </div>
  );
}

function Problems({ q, onPick, onRecheck }: { q: UseQueryResult<Diagnostics>; onPick: (d: Diagnostic) => void; onRecheck: () => void }) {
  const items = sortDiagnostics(q.data?.items ?? []);
  const status = (q.error as { status?: number } | null)?.status;
  return (
    <section aria-label="Problems" className="max-h-48 shrink-0 overflow-auto border-t border-border text-[12.5px]">
      <div className="sticky top-0 flex items-center gap-2 bg-background px-3 py-1">
        <span className="font-medium">Problems</span>
        <span className="flex-1 text-muted">
          {q.isFetching ? "Checking…" : q.error ? (status === 503 ? "No language server on this computer." : "The language server couldn't check this file.") : q.data?.note ? q.data.note : summarize(items)}
        </span>
        <IconButton label="Check again" onClick={onRecheck}>
          <RefreshCw className="h-3.5 w-3.5" />
        </IconButton>
      </div>
      <ul>
        {items.map((d, i) => (
          <li key={i}>
            <button type="button" onClick={() => onPick(d)} className="flex w-full cursor-pointer items-start gap-2 px-3 py-1 text-left hover:bg-surface-2">
              {d.severity === "error" ? (
                <CircleAlert className="mt-0.5 h-3.5 w-3.5 shrink-0 text-danger" aria-label="error" />
              ) : d.severity === "warning" ? (
                <TriangleAlert className="mt-0.5 h-3.5 w-3.5 shrink-0 text-warning" aria-label="warning" />
              ) : (
                <Info className="mt-0.5 h-3.5 w-3.5 shrink-0 text-muted" aria-label={d.severity} />
              )}
              <span className="font-mono text-muted">
                {d.line}:{d.col}
              </span>
              <span className="min-w-0 flex-1">{d.message}</span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

// Symbols shows a navigation answer: places to jump to, or the symbol's
// documentation. The text is the language server's, shown as plain text.
function Symbols({
  state,
  onPick,
  onClose,
}: {
  state: { what: SymbolQuery; busy?: boolean; result?: SymbolResult; error?: string };
  onPick: (l: SymbolResult["locations"][number]) => void;
  onClose: () => void;
}) {
  const r = state.result;
  const title = state.what === "definition" ? "Definition" : state.what === "references" ? "References" : "Info";
  const empty = r && !r.hover && r.locations.length === 0 && !r.note;
  return (
    <section aria-label={title} className="max-h-48 shrink-0 overflow-auto border-t border-border text-[12.5px]">
      <div className="sticky top-0 flex items-center gap-2 bg-background px-3 py-1">
        <span className="font-medium">{title}</span>
        <span role="status" className="flex-1 text-muted">
          {state.busy ? "Looking…" : state.error ?? r?.note ?? (empty ? "Nothing at the cursor." : "")}
        </span>
        <button type="button" onClick={onClose} className="cursor-pointer rounded px-2 text-muted hover:bg-surface-2">
          Close
        </button>
      </div>
      {r?.hover && <pre className="m-0 whitespace-pre-wrap px-3 py-1 font-mono">{r.hover}</pre>}
      <ul>
        {r?.locations.map((l, i) => (
          <li key={i}>
            <button type="button" onClick={() => onPick(l)} className="flex w-full cursor-pointer gap-2 px-3 py-1 text-left font-mono hover:bg-surface-2">
              <span className="min-w-0 flex-1 truncate">{l.file}</span>
              <span className="text-muted">
                {l.line}:{l.col}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

// Terminal: the server's opt-in Studio terminal (the person's own shell,
// audited before it starts, system:manage, same-origin only), opened in this
// workspace. Off unless the server enables it; the page says so.
function Terminal({ workspace, windows, available }: { workspace: string; windows: boolean; available: boolean }) {
  const [open, setOpen] = useState(false);
  const [out, setOut] = useState("");
  const [line, setLine] = useState("");
  const [state, setState] = useState<"idle" | "connecting" | "open" | "closed">("idle");
  const sock = useRef<WebSocket | null>(null);
  const pane = useRef<HTMLPreElement>(null);

  useEffect(() => {
    if (pane.current) pane.current.scrollTop = pane.current.scrollHeight;
  }, [out]);
  useEffect(() => () => sock.current?.close(), []);

  const connect = () => {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}/studio/terminal?workspace=${encodeURIComponent(workspace)}`);
    sock.current = ws;
    setState("connecting");
    ws.onopen = () => setState("open");
    ws.onmessage = (e) => setOut((o) => (o + String(e.data)).slice(-200_000));
    ws.onclose = () => setState("closed");
    ws.onerror = () => setOut((o) => o + "\n[the terminal couldn't connect: it needs an owner or admin key, from this page's own address]\n");
  };
  const send = () => {
    if (sock.current?.readyState !== WebSocket.OPEN) return;
    sock.current.send(line + (windows ? "\r\n" : "\n"));
    setLine("");
  };

  return (
    <section aria-label="Terminal" className="shrink-0 border-t border-border">
      <button type="button" aria-expanded={open} onClick={() => setOpen(!open)} className="flex w-full cursor-pointer items-center gap-1.5 px-3 py-1.5 text-left text-[12.5px] font-medium hover:bg-surface-2">
        {open ? <ChevronDown className="h-3.5 w-3.5" aria-hidden /> : <ChevronRight className="h-3.5 w-3.5" aria-hidden />}
        Terminal
        <span className="font-normal text-muted">{state === "open" ? "· connected" : state === "connecting" ? "· connecting" : state === "closed" ? "· closed" : ""}</span>
      </button>
      {open &&
        (!available ? (
          <p className="px-3 pb-3 text-[12.5px] text-muted">
            The terminal is off on this server. It is opt-in: the person who runs Gubern turns it on (GUBERN_STUDIO_WORKSPACE). Agents run commands through their own governed tool, which asks first.
          </p>
        ) : (
          <div className="px-3 pb-3">
            <pre ref={pane} aria-live="polite" className="h-48 overflow-auto rounded-md border border-border bg-background p-2 font-mono text-[12px] leading-5 whitespace-pre-wrap">
              {out || (state === "idle" ? "Your own shell in this workspace. It isn't sandboxed; what you run here is yours, and it is recorded that a terminal was opened." : "")}
            </pre>
            <div className="mt-2 flex gap-2">
              {state !== "open" ? (
                <Button size="sm" variant="primary" busy={state === "connecting"} onClick={connect}>
                  {state === "closed" ? "Reconnect" : "Open terminal"}
                </Button>
              ) : (
                <>
                  <input
                    value={line}
                    onChange={(e) => setLine(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        send();
                      }
                    }}
                    aria-label="Command"
                    placeholder="Type a command and press Enter"
                    className="h-8 min-w-0 flex-1 rounded-md border border-border bg-surface px-2 font-mono text-[12.5px] outline-none focus:border-primary"
                  />
                  <Button size="sm" onClick={() => sock.current?.close()}>
                    Close
                  </Button>
                </>
              )}
            </div>
          </div>
        ))}
    </section>
  );
}
