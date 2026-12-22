import { useEffect, useState } from "react";
import { ArrowUp, File as FileIcon, FileText, Folder, Lock, Search } from "lucide-react";
import { client, useFileList, useFileRoots, useFilesAccess } from "../../data/client";
import type { FileEntry } from "../../data/model";
import { MAX_ATTACHMENT_BYTES, type AttachedFile } from "../../lib/commands";
import { Dialog, EmptyState, InlineError, Skeleton } from "../../ui/primitives";

// The "@" picker: a text file on this computer to attach to a message (its
// text, up to 64 KB, goes inline). Needs PC files on (Files page).

const parentOf = (p: string) => {
  const t = p.replace(/[\\/]+$/, "");
  const i = Math.max(t.lastIndexOf("\\"), t.lastIndexOf("/"));
  if (i < 0) return p;
  const up = t.slice(0, i);
  return /^[A-Za-z]:$/.test(up) ? up + "\\" : up || "/";
};

export function FilePicker({ open, onClose, onPick }: { open: boolean; onClose: () => void; onPick: (f: AttachedFile) => void }) {
  return (
    <Dialog open={open} onClose={onClose} title="Attach a file from this computer" className="max-w-xl">
      {open && <PickerBody onPick={onPick} />}
    </Dialog>
  );
}

function PickerBody({ onPick }: { onPick: (f: AttachedFile) => void }) {
  const access = useFilesAccess();
  const on = (access.data?.mode ?? "off") !== "off";
  const roots = useFileRoots(on);
  const [chosen, setChosen] = useState<string | undefined>();
  const path = chosen ?? roots.data?.[0]?.path;
  const list = useFileList(path);
  const [q, setQ] = useState("");
  const [hits, setHits] = useState<FileEntry[] | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [reading, setReading] = useState(false);

  useEffect(() => {
    const home = roots.data?.[0]?.path;
    if (q.trim().length < 2 || !home) return;
    let live = true;
    const t = setTimeout(() => {
      client
        .searchFiles(home, q.trim(), false)
        .then((r) => live && setHits(r.hits))
        .catch((e: Error) => live && setError(e.message));
    }, 300);
    return () => {
      live = false;
      clearTimeout(t);
    };
  }, [q, roots.data]);

  const pick = async (e: FileEntry) => {
    if (e.protected) return setError("Gubern protects this folder.");
    if (e.dir) {
      setQ("");
      setHits(undefined);
      setChosen(e.path);
      return;
    }
    if (e.size > MAX_ATTACHMENT_BYTES) return setError(`${e.name} is too large; attachments are up to 64 KB of text.`);
    setReading(true);
    try {
      const bytes = new Uint8Array(await (await client.readFile(e.path)).arrayBuffer());
      if (bytes.includes(0)) return setError(`${e.name} isn't a text file.`);
      onPick({ path: e.path, name: e.name, content: new TextDecoder().decode(bytes) });
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setReading(false);
    }
  };

  if (access.isLoading) return <Skeleton className="m-5 h-24" />;
  if (!on) {
    return (
      <div className="p-5">
        <EmptyState icon={<Lock className="h-8 w-8" />} title="PC files are off" body="Turn them on in Files (read only is enough) to attach files from this computer." />
      </div>
    );
  }
  const shown = q.trim().length >= 2 ? hits : list.data?.entries;
  return (
    <div className="flex max-h-[70vh] flex-col">
      <div className="flex items-center gap-2 border-b border-border px-4 py-2.5">
        <Search className="h-4 w-4 text-muted" aria-hidden />
        <input
          value={q}
          onChange={(e) => setQ(e.target.value)}
          placeholder="Search your home folder"
          aria-label="Search files"
          data-autofocus
          className="h-8 flex-1 bg-transparent text-sm outline-none"
        />
      </div>
      {q.trim().length < 2 && path && (
        <div className="flex items-center gap-2 px-4 py-2 font-mono text-[12px] text-muted">
          <button type="button" aria-label="Up one folder" onClick={() => setChosen(parentOf(path))} className="cursor-pointer rounded p-1 hover:bg-surface-2">
            <ArrowUp className="h-3.5 w-3.5" />
          </button>
          <span className="truncate">{path}</span>
        </div>
      )}
      {error && (
        <div className="px-4 pb-2">
          <InlineError message={error} />
        </div>
      )}
      <ul className="min-h-[200px] flex-1 overflow-y-auto px-2 pb-3" aria-busy={reading}>
        {!shown ? (
          <Skeleton className="m-2 h-24" />
        ) : !shown.length ? (
          <li className="p-4 text-[13px] text-muted">{q.trim().length >= 2 ? "No files match." : "Empty folder"}</li>
        ) : (
          shown.map((e) => (
            <li key={e.path}>
              <button
                type="button"
                disabled={e.protected || reading}
                onClick={() => void pick(e)}
                className="flex w-full cursor-pointer items-center gap-3 rounded-lg px-2 py-2 text-left text-[13px] hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-50"
              >
                {e.protected ? <Lock className="h-4 w-4 text-muted" /> : e.dir ? <Folder className="h-4 w-4 text-primary" /> : e.size <= MAX_ATTACHMENT_BYTES ? <FileText className="h-4 w-4 text-success" /> : <FileIcon className="h-4 w-4 text-muted" />}
                <span className="min-w-0 flex-1 truncate">{e.name}</span>
                {!e.dir && <span className="font-mono text-[11px] text-muted">{e.size < 1024 ? `${e.size} B` : `${(e.size / 1024).toFixed(0)} KB`}</span>}
              </button>
            </li>
          ))
        )}
      </ul>
    </div>
  );
}
