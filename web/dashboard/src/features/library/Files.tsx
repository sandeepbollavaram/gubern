import { useEffect, useMemo, useRef, useState } from "react";
import {
  ArrowUp,
  Download,
  File as FileIcon,
  FileText,
  Folder,
  FolderPlus,
  HardDrive,
  Home as HomeIcon,
  Image as ImageIcon,
  Lock,
  Pencil,
  RefreshCw,
  Save,
  ShieldAlert,
  Trash2,
  Upload,
  Workflow,
} from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { useNavigate, useSearchParams } from "react-router";
import { client, useCan, useFileList, useFileRoots, useFilesAccess } from "../../data/client";
import type { FileEntry, FilesMode } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, Dialog, EmptyState, IconButton, InlineError, RelTime, Segmented, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { PageHeader } from "./PageHeader";

// Files (D-FILES1): this computer's drives and folders, for the owner's
// devices. Off by default; the owner turns it on here (read only, or read
// and write). Gubern's own state is never served; folders it protects show
// a lock. Every operation is in the audit log.

const SEP = /[\\/]/;
const isWin = (p: string) => /^[A-Za-z]:/.test(p);
const join = (dir: string, name: string) => (dir.endsWith("\\") || dir.endsWith("/") ? dir + name : dir + (isWin(dir) ? "\\" : "/") + name);
const parentOf = (p: string) => {
  const trimmed = p.replace(/[\\/]+$/, "");
  const i = Math.max(trimmed.lastIndexOf("\\"), trimmed.lastIndexOf("/"));
  if (i < 0) return p;
  const up = trimmed.slice(0, i);
  if (/^[A-Za-z]:$/.test(up)) return up + "\\";
  return up || "/";
};
const crumbs = (p: string) => {
  const parts = p.split(SEP).filter(Boolean);
  const out: { label: string; path: string }[] = [];
  let acc = isWin(p) ? "" : "/";
  for (const [i, part] of parts.entries()) {
    acc = i === 0 && isWin(p) ? part + "\\" : join(acc, part);
    out.push({ label: part, path: acc });
  }
  return out.length ? out : [{ label: p, path: p }];
};
const size = (n: number) => (n < 1024 ? `${n} B` : n < 1 << 20 ? `${(n / 1024).toFixed(1)} KB` : n < 1 << 30 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${(n / (1 << 30)).toFixed(1)} GB`);
const ext = (n: string) => n.slice(n.lastIndexOf(".") + 1).toLowerCase();
const IMAGE = new Set(["png", "jpg", "jpeg", "gif", "webp", "bmp"]);
const TEXT = new Set(["txt", "md", "json", "yaml", "yml", "toml", "cue", "go", "ts", "tsx", "js", "jsx", "py", "dart", "rs", "java", "c", "h", "cpp", "cs", "sh", "ps1", "bat", "ini", "cfg", "conf", "log", "csv", "xml", "html", "css", "sql", "env", "gitignore"]);
const MAX_PREVIEW = 1 << 20;

const REASON: Record<string, string> = {
  "files-off": "PC file access is off.",
  "files-read-only": "PC file access is read only.",
  protected: "Gubern protects this location (its keys, audit log and settings).",
  exists: "Something with that name is already there.",
  "not-empty": "The folder isn't empty. Only empty folders can be deleted.",
  "too-large": "Too large (uploads up to 50 MB, downloads up to 200 MB).",
  "not-found": "It isn't there any more.",
};
const why = (e: unknown) => REASON[(e as { reason?: string }).reason ?? ""] ?? (e as Error).message ?? "Something went wrong.";

export function Files() {
  const access = useFilesAccess();
  const canManage = useCan("system:manage");
  const mode = access.data?.mode ?? "off";
  const on = mode !== "off";
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-6xl px-5 py-8">
        <PageHeader title="Files" body="This computer's drives and folders, for you and your paired phone. Off until you turn it on." />
        <AccessCard mode={mode} since={access.data?.since} via={access.data?.changedVia} canManage={canManage} loading={access.isLoading} />
        {access.data && !access.data.available && <InlineError message="This server doesn't offer PC files." />}
        {on && <Browser writable={mode === "write"} />}
      </div>
    </div>
  );
}

function AccessCard({ mode, since, via, canManage, loading }: { mode: FilesMode; since?: number; via?: string; canManage: boolean; loading: boolean }) {
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const [confirm, setConfirm] = useState<FilesMode | null>(null);
  const [busy, setBusy] = useState(false);
  const set = async (m: FilesMode) => {
    setBusy(true);
    try {
      await client.setFilesAccess(m);
      await qc.invalidateQueries({ queryKey: ["gubern"] });
      toast({ text: m === "off" ? "PC files are off" : m === "read" ? "PC files: read only" : "PC files: read and write", tone: "success" });
      setConfirm(null);
    } catch (e) {
      toast({ text: (e as { status?: number }).status === 403 ? "Only the owner can turn this on, from this computer." : "Couldn't change PC file access.", tone: "error" });
    } finally {
      setBusy(false);
    }
  };
  if (loading) return <Skeleton className="mb-6 h-24" />;
  const on = mode !== "off";
  return (
    <section
      aria-label="PC file access"
      className={cx("mb-6 rounded-xl border p-4", on ? "border-warning/40 bg-warning/[0.07]" : "border-border bg-surface")}
    >
      <div className="flex flex-wrap items-center gap-4">
        {on ? <ShieldAlert className="h-5 w-5 shrink-0 text-warning" aria-hidden /> : <Lock className="h-5 w-5 shrink-0 text-success" aria-hidden />}
        <div className="min-w-0 flex-1">
          <p className="text-sm font-semibold">{on ? (mode === "write" ? "Your phone can read and change files on this computer" : "Your phone can read files on this computer") : "PC files are off"}</p>
          <p className="mt-0.5 text-[13px] text-muted">
            {on ? (
              <>
                Every drive and folder except Gubern's own keys, audit log and settings, and folders named .secrets. Every read and change is in the audit
                log.{since ? <> Turned on <RelTime at={since} /></> : null}
                {via ? <> from {via === "mobile" ? "a phone" : `the ${via}`}</> : null}.
              </>
            ) : canManage ? (
              "Let your paired phone browse this computer. You choose read only, or read and write; turn it off here or from the phone."
            ) : (
              "Only the owner can turn this on."
            )}
          </p>
        </div>
        {canManage ? (
          <Segmented<FilesMode>
            value={mode}
            onChange={(m) => (m === "off" ? void set("off") : setConfirm(m))}
            options={[
              { value: "off", label: "Off" },
              { value: "read", label: "Read only" },
              { value: "write", label: "Read & write" },
            ]}
            label="PC file access"
          />
        ) : on ? (
          <Button variant="danger" busy={busy} onClick={() => void set("off")}>
            Turn off
          </Button>
        ) : null}
      </div>
      <Dialog open={!!confirm} onClose={() => setConfirm(null)} title={confirm === "write" ? "Let your phone read and change files?" : "Let your phone read files?"} className="max-w-md">
        <div className="space-y-3 px-5 py-4 text-sm">
          <p>
            {confirm === "write"
              ? "Your paired phone will be able to open, create, edit, rename and delete files and folders on every drive of this computer."
              : "Your paired phone will be able to browse and open files on every drive of this computer."}
          </p>
          <ul className="list-disc space-y-1 pl-5 text-[13px] text-secondary-foreground">
            <li>Gubern's keys, audit log and settings, and any .secrets folder, stay out of reach.</li>
            <li>Every read and change is recorded in the audit log.</li>
            <li>The phone shows that it's on and can turn it off.</li>
          </ul>
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setConfirm(null)}>
            Cancel
          </Button>
          <Button variant={confirm === "write" ? "danger" : "primary"} busy={busy} onClick={() => confirm && void set(confirm)} data-autofocus>
            {confirm === "write" ? "Allow read and write" : "Allow read only"}
          </Button>
        </div>
      </Dialog>
    </section>
  );
}

function Browser({ writable }: { writable: boolean }) {
  const roots = useFileRoots(true);
  // A search result opens here with ?path= (its folder) and ?file= (itself).
  const [params] = useSearchParams();
  const [chosen, setChosen] = useState<string | undefined>(() => params.get("path") ?? undefined);
  const [selected, setSelected] = useState<FileEntry | undefined>(() => {
    const f = params.get("file");
    return f ? { name: f.slice(Math.max(f.lastIndexOf("\\"), f.lastIndexOf("/")) + 1), path: f, dir: false, size: 0, modified: 0 } : undefined;
  });
  // The first place (Home) until the person picks a folder.
  const path = chosen ?? roots.data?.[0]?.path;
  const setPath = (p: string) => {
    setChosen(p);
    setSelected(undefined);
  };
  const list = useFileList(path);
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const upload = useRef<HTMLInputElement | null>(null);
  const navigate = useNavigate();
  const setPref = useUIStore((s) => s.setPref);
  const workHere = async () => {
    if (!path) return;
    try {
      const name = await client.workHere(path);
      setPref("workspace", name);
      setPref("mode", "agent");
      void qc.invalidateQueries({ queryKey: ["gubern", "workspaces"] });
      navigate("/", { state: { focusComposer: true } });
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    }
  };
  const [dialog, setDialog] = useState<{ kind: "mkdir" | "rename" | "delete" | "newfile"; entry?: FileEntry } | null>(null);

  const refresh = () => void qc.invalidateQueries({ queryKey: ["gubern", "files"] });
  const run = async (what: () => Promise<unknown>, ok: string) => {
    try {
      await what();
      toast({ text: ok, tone: "success" });
      refresh();
      return true;
    } catch (e) {
      toast({ text: why(e), tone: "error" });
      return false;
    }
  };
  const download = async (e: FileEntry) => {
    try {
      const blob = await client.readFile(e.path);
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = e.name;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 5_000);
    } catch (err) {
      toast({ text: why(err), tone: "error" });
    }
  };
  const onUpload = async (files: FileList | null) => {
    if (!files || !path) return;
    for (const f of Array.from(files)) {
      await run(() => client.writeFile(join(path, f.name), f, false), `Uploaded ${f.name}`);
    }
    if (upload.current) upload.current.value = "";
  };

  if (roots.error) return <InlineError message={why(roots.error)} onRetry={() => void roots.refetch()} />;
  return (
    <div className="grid gap-4 lg:grid-cols-[200px_1fr]">
      <nav aria-label="Drives" className="space-y-1">
        <p className="px-2 pb-1 text-[11px] font-semibold uppercase tracking-wider text-muted">Places</p>
        {roots.isLoading && <Skeleton className="h-20" />}
        {roots.data?.map((r) => (
          <button
            key={r.path}
            type="button"
            onClick={() => setPath(r.path)}
            className={cx(
              "flex w-full cursor-pointer items-center gap-2 rounded-lg px-2 py-2 text-left text-[13px] hover:bg-surface-2",
              path?.toLowerCase().startsWith(r.path.toLowerCase()) && "bg-surface-2 font-medium",
            )}
          >
            {r.kind === "home" ? <HomeIcon className="h-4 w-4 text-muted" /> : <HardDrive className="h-4 w-4 text-muted" />}
            {r.name}
          </button>
        ))}
      </nav>

      <div className="min-w-0">
        <div className="mb-3 flex flex-wrap items-center gap-2">
          <IconButton label="Up one folder" onClick={() => path && setPath(parentOf(path))} disabled={!path || parentOf(path) === path}>
            <ArrowUp className="h-4 w-4" />
          </IconButton>
          <ol className="flex min-w-0 flex-1 flex-wrap items-center gap-1 font-mono text-[12px]" aria-label="Folder path">
            {path &&
              crumbs(path).map((c, i, all) => (
                <li key={c.path} className="flex items-center gap-1">
                  <button type="button" onClick={() => setPath(c.path)} className={cx("cursor-pointer rounded px-1 hover:bg-surface-2", i === all.length - 1 && "font-semibold text-foreground")}>
                    {c.label}
                  </button>
                  {i < all.length - 1 && <span className="text-muted">›</span>}
                </li>
              ))}
          </ol>
          <IconButton label="Refresh" onClick={refresh}>
            <RefreshCw className="h-4 w-4" />
          </IconButton>
          {writable && (
            <>
              <Button size="sm" icon={<Workflow className="h-4 w-4" />} onClick={() => void workHere()} title="Start an Agent chat in this folder, sandboxed to it">
                Work here with an agent
              </Button>
              <Button size="sm" icon={<FileText className="h-4 w-4" />} onClick={() => setDialog({ kind: "newfile" })}>
                New file
              </Button>
              <Button size="sm" icon={<FolderPlus className="h-4 w-4" />} onClick={() => setDialog({ kind: "mkdir" })}>
                New folder
              </Button>
              <Button size="sm" variant="primary" icon={<Upload className="h-4 w-4" />} onClick={() => upload.current?.click()}>
                Upload
              </Button>
              <input ref={upload} type="file" multiple hidden onChange={(e) => void onUpload(e.target.files)} />
            </>
          )}
        </div>

        <div className="grid gap-4 xl:grid-cols-[1fr_360px]">
          <div className="overflow-hidden rounded-xl border border-border bg-surface">
            {list.isLoading ? (
              <div className="space-y-2 p-4">
                <Skeleton className="h-6" />
                <Skeleton className="h-6" />
                <Skeleton className="h-6 w-2/3" />
              </div>
            ) : list.error ? (
              <div className="p-4">
                <InlineError message={why(list.error)} onRetry={() => void list.refetch()} />
              </div>
            ) : !list.data?.entries.length ? (
              <EmptyState icon={<Folder className="h-9 w-9" />} title="Empty folder" />
            ) : (
              <ul className="max-h-[60vh] divide-y divide-border overflow-y-auto" aria-label="Folder contents">
                {list.data.entries.map((e) => (
                  <li key={e.path} className={cx("group flex items-center gap-3 px-3 py-2", selected?.path === e.path && "bg-surface-2")}>
                    <button
                      type="button"
                      disabled={e.protected}
                      onClick={() => (e.dir ? setPath(e.path) : setSelected(e))}
                      className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 text-left disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      {e.protected ? (
                        <Lock className="h-4 w-4 shrink-0 text-muted" aria-label="Protected" />
                      ) : e.dir ? (
                        <Folder className="h-4 w-4 shrink-0 text-primary" aria-hidden />
                      ) : IMAGE.has(ext(e.name)) ? (
                        <ImageIcon className="h-4 w-4 shrink-0 text-muted" aria-hidden />
                      ) : (
                        <FileIcon className="h-4 w-4 shrink-0 text-muted" aria-hidden />
                      )}
                      <span className={cx("truncate text-[13px]", e.hidden && "text-muted")}>{e.name}</span>
                    </button>
                    <span className="hidden w-20 text-right font-mono text-[11px] text-muted sm:block">{e.dir ? "" : size(e.size)}</span>
                    <span className="hidden w-24 text-right text-[11px] text-muted md:block">{e.modified ? <RelTime at={e.modified} /> : null}</span>
                    {!e.protected && (
                      <span className="flex items-center gap-0.5 opacity-60 group-hover:opacity-100">
                        {!e.dir && (
                          <IconButton label={`Download ${e.name}`} onClick={() => void download(e)}>
                            <Download className="h-3.5 w-3.5" />
                          </IconButton>
                        )}
                        {writable && (
                          <>
                            <IconButton label={`Rename ${e.name}`} onClick={() => setDialog({ kind: "rename", entry: e })}>
                              <Pencil className="h-3.5 w-3.5" />
                            </IconButton>
                            <IconButton label={`Delete ${e.name}`} onClick={() => setDialog({ kind: "delete", entry: e })}>
                              <Trash2 className="h-3.5 w-3.5" />
                            </IconButton>
                          </>
                        )}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
          <Preview key={selected?.path ?? "none"} entry={selected} writable={writable} onSaved={refresh} onDownload={download} />
        </div>
      </div>

      <NameDialog
        key={`${dialog?.kind ?? "none"}:${dialog?.entry?.path ?? ""}`}
        open={dialog?.kind === "mkdir" || dialog?.kind === "newfile" || dialog?.kind === "rename"}
        title={dialog?.kind === "mkdir" ? "New folder" : dialog?.kind === "newfile" ? "New file" : `Rename ${dialog?.entry?.name ?? ""}`}
        initial={dialog?.kind === "rename" ? dialog.entry?.name ?? "" : dialog?.kind === "newfile" ? "notes.txt" : ""}
        onClose={() => setDialog(null)}
        onSubmit={async (name) => {
          if (!path || !dialog) return;
          const ok =
            dialog.kind === "mkdir"
              ? await run(() => client.makeFolder(join(path, name)), `Created ${name}`)
              : dialog.kind === "newfile"
                ? await run(() => client.writeFile(join(path, name), "", false), `Created ${name}`)
                : await run(() => client.renameFile(dialog.entry!.path, join(parentOf(dialog.entry!.path), name)), `Renamed to ${name}`);
          if (ok) setDialog(null);
        }}
      />
      <Dialog open={dialog?.kind === "delete"} onClose={() => setDialog(null)} title={`Delete ${dialog?.entry?.name ?? ""}?`} className="max-w-md">
        <p className="px-5 py-4 text-sm">
          {dialog?.entry?.dir ? "The folder is deleted if it's empty." : "The file is deleted from this computer. It doesn't go to the Recycle Bin."} This can't be undone from
          Gubern.
        </p>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setDialog(null)}>
            Cancel
          </Button>
          <Button
            variant="danger"
            onClick={() =>
              dialog?.entry &&
              void run(() => client.deleteFile(dialog.entry!.path), `Deleted ${dialog.entry.name}`).then((ok) => {
                if (ok) {
                  if (selected?.path === dialog.entry!.path) setSelected(undefined);
                  setDialog(null);
                }
              })
            }
          >
            Delete
          </Button>
        </div>
      </Dialog>
    </div>
  );
}

function NameDialog({ open, title, initial, onClose, onSubmit }: { open: boolean; title: string; initial: string; onClose: () => void; onSubmit: (name: string) => Promise<void> }) {
  const [name, setName] = useState(initial);
  const [busy, setBusy] = useState(false);
  const bad = !name.trim() || SEP.test(name) || name === "." || name === "..";
  return (
    <Dialog open={open} onClose={onClose} title={title} className="max-w-sm">
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (bad) return;
          setBusy(true);
          void onSubmit(name.trim()).finally(() => setBusy(false));
        }}
      >
        <div className="px-5 py-4">
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            aria-label="Name"
            data-autofocus
            className="h-10 w-full rounded-lg border border-border bg-background px-3 text-sm outline-none focus:border-primary"
          />
          {SEP.test(name) && <p className="mt-2 text-[12px] text-danger">A name can't contain / or \.</p>}
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" type="submit" busy={busy} disabled={bad}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

// Preview renders text and images itself from the bytes (the server always
// sends files as downloads); text files can be edited and saved.
function Preview({ entry, writable, onSaved, onDownload }: { entry?: FileEntry; writable: boolean; onSaved: () => void; onDownload: (e: FileEntry) => Promise<void> }) {
  const toast = useUIStore((s) => s.toast);
  const kind = useMemo(() => {
    if (!entry) return "none";
    const x = ext(entry.name);
    if (IMAGE.has(x)) return "image";
    if (TEXT.has(x) || !entry.name.includes(".")) return "text";
    return "other";
  }, [entry]);
  const loads = !!entry && kind !== "other" && entry.size <= MAX_PREVIEW;
  // Remounted per file (key), so this starts fresh for each one.
  const [state, setState] = useState<{ text?: string; image?: string; error?: string; loading?: boolean }>(() => (loads ? { loading: true } : {}));
  const [draft, setDraft] = useState<string | undefined>();
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    if (!entry || !loads) return;
    let url: string | undefined;
    let live = true;
    client
      .readFile(entry.path)
      .then(async (blob) => {
        if (!live) return;
        if (kind === "image") {
          url = URL.createObjectURL(new Blob([blob], { type: `image/${ext(entry.name) === "jpg" ? "jpeg" : ext(entry.name)}` }));
          setState({ image: url });
        } else {
          setState({ text: await blob.text() });
        }
      })
      .catch((e) => live && setState({ error: why(e) }));
    return () => {
      live = false;
      if (url) URL.revokeObjectURL(url);
    };
  }, [entry, kind, loads]);

  if (!entry) {
    return (
      <aside className="hidden items-center justify-center rounded-xl border border-dashed border-border p-6 text-center text-[13px] text-muted xl:flex">
        Select a file to preview it.
      </aside>
    );
  }
  const save = async () => {
    if (draft === undefined) return;
    setSaving(true);
    try {
      await client.writeFile(entry.path, draft, true);
      setState({ text: draft });
      setDraft(undefined);
      toast({ text: `Saved ${entry.name}`, tone: "success" });
      onSaved();
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setSaving(false);
    }
  };
  return (
    <aside className="flex min-h-[240px] flex-col overflow-hidden rounded-xl border border-border bg-surface" aria-label={`Preview of ${entry.name}`}>
      <div className="flex items-center gap-2 border-b border-border px-3 py-2">
        <p className="min-w-0 flex-1 truncate text-[13px] font-medium">{entry.name}</p>
        <span className="font-mono text-[11px] text-muted">{size(entry.size)}</span>
        {draft !== undefined && (
          <Button size="sm" variant="primary" busy={saving} icon={<Save className="h-3.5 w-3.5" />} onClick={() => void save()}>
            Save
          </Button>
        )}
        <IconButton label="Download" onClick={() => void onDownload(entry)}>
          <Download className="h-3.5 w-3.5" />
        </IconButton>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {state.loading ? (
          <Skeleton className="m-3 h-32" />
        ) : state.error ? (
          <p className="p-3 text-[13px] text-danger">{state.error}</p>
        ) : state.image ? (
          <img src={state.image} alt={entry.name} className="mx-auto max-h-[60vh] object-contain p-3" />
        ) : state.text !== undefined ? (
          <textarea
            value={draft ?? state.text}
            readOnly={!writable}
            onChange={(e) => setDraft(e.target.value)}
            aria-label={`Contents of ${entry.name}`}
            spellCheck={false}
            className="h-full min-h-[50vh] w-full resize-none bg-transparent p-3 font-mono text-[12px] leading-5 outline-none"
          />
        ) : (
          <p className="p-3 text-[13px] text-muted">{entry.size > MAX_PREVIEW ? "Too large to preview here; download it." : "No preview for this kind of file; download it."}</p>
        )}
      </div>
    </aside>
  );
}
