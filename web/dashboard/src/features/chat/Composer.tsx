import { useEffect, useRef, useState } from "react";
import { ArrowUp, ChevronDown, Eye, Folder, FolderPlus, Globe, GlobeLock, ListChecks, Paperclip, ShieldCheck, Square, X } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { client, useCan, useModels, useWorkspaceList, useWorkspaces } from "../../data/client";
import type { Mode } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, Dialog, MenuItem, Popover } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { FEATURES } from "../../features";
import { commandSuggestions, expandCommand, withAttachments, type AttachedFile } from "../../lib/commands";
import { FilePicker } from "./FilePicker";

const DRAFT_PREFIX = "gubern.draft.";

function loadDraft(key: string): string {
  try {
    return localStorage.getItem(DRAFT_PREFIX + key) ?? "";
  } catch {
    return "";
  }
}
function saveDraft(key: string, v: string) {
  try {
    if (v) localStorage.setItem(DRAFT_PREFIX + key, v);
    else localStorage.removeItem(DRAFT_PREFIX + key);
  } catch {
    /* drafts are a convenience */
  }
}

// What a chat may do, in plain words (redesign 2026-12-14). The server
// enforces it; "" leaves it to the server's default, read only (L1).
const ACCESS_CHOICES: { value: "" | "ask" | "assist" | "operate"; label: string; hint: string }[] = [
  { value: "operate", label: "Ask before changes", hint: "May change files and run commands; asks you before each change" },
  { value: "assist", label: "Read only", hint: "Reads and searches; changes nothing" },
  { value: "ask", label: "Answer only", hint: "Just answers; uses no tools" },
  { value: "", label: "Server default", hint: "Whatever this server sets for new chats (read only unless the owner changed it)" },
];
const ACCESS_LABEL: Record<"" | "ask" | "assist" | "operate", string> = {
  operate: "Ask before changes",
  assist: "Read only",
  ask: "Answer only",
  // The server decides; this browser doesn't know its setting (FG-7).
  "": "Server default",
};

const MODES: { value: Mode; label: string; hint: string }[] = [
  { value: "agent", label: "Agent", hint: "Works in the workspace with local tools; asks before changes" },
  { value: "chat", label: "Chat", hint: "Talk it through; it uses tools only as far as the chat's Ask, Assist or Operate setting allows" },
  { value: "team", label: "Team", hint: "Specialist agents with review checkpoints" },
  { value: "research", label: "Research", hint: "Searches sources and writes a report" },
];

const EFFORTS = [
  { value: "low", label: "Low", hint: "Fastest; fine for quick questions" },
  { value: "medium", label: "Medium", hint: "Recommended for most work" },
  { value: "high", label: "High", hint: "More thorough; takes longer" },
  { value: "max", label: "Max", hint: "Uses about 3× more; for the hardest problems" },
] as const;

export interface ComposerProps {
  draftKey: string;
  running?: boolean;
  onSend: (text: string, opts: { queue: boolean; check?: string; network?: "on" | "off" }) => void;
  onStop?: () => void;
  autoFocus?: boolean;
  placeholder?: string;
  /** Compact composer above an open question tray. */
  compact?: boolean;
}

export function Composer({ draftKey, running, onSend, onStop, autoFocus, placeholder, compact }: ComposerProps) {
  const [text, setText] = useState(() => loadDraft(draftKey));
  // Agent mode: an optional completion check ("done when this passes").
  const [check, setCheck] = useState("");
  const [showCheck, setShowCheck] = useState(false);
  const [addingFolder, setAddingFolder] = useState(false);
  // "@" attaches PC files; "/" offers commands.
  const [attached, setAttached] = useState<AttachedFile[]>([]);
  const [picking, setPicking] = useState(false);
  const suggestions = commandSuggestions(text);
  // Agent mode: the run's network (Phase 4). Shown only where the server's
  // sandbox enforces it; turning it on beyond the default asks for approval.
  const { data: wsList } = useWorkspaceList();
  const netDefault = wsList?.sandbox?.network === "on" || wsList?.sandbox?.network === "off" ? wsList.sandbox.network : undefined;
  const [netChoice, setNetChoice] = useState<"on" | "off" | undefined>();
  const network = netChoice ?? netDefault;
  const canAddWorkspace = useCan("workspaces:manage");
  const area = useRef<HTMLTextAreaElement | null>(null);
  const { data: models } = useModels();
  const { data: workspaces } = useWorkspaces();
  const model = useUIStore((s) => s.model);
  const effort = useUIStore((s) => s.effort);
  const mode = useUIStore((s) => s.mode);
  const access = useUIStore((s) => s.access);
  const workspace = useUIStore((s) => s.workspace);
  const setPref = useUIStore((s) => s.setPref);
  const openSettings = useUIStore((s) => s.openSettings);

  useEffect(() => saveDraft(draftKey, text), [draftKey, text]);
  useEffect(() => {
    if (autoFocus) area.current?.focus();
  }, [autoFocus, draftKey]);
  // Grow with content up to ~10 lines.
  useEffect(() => {
    const el = area.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 240)}px`;
  }, [text]);

  const submit = (queue: boolean) => {
    let t = text.trim();
    if (!t) return;
    let m = mode;
    const cmd = expandCommand(t);
    if (cmd) {
      t = cmd.text;
      m = cmd.mode;
      if (mode !== m) setPref("mode", m);
    }
    t = withAttachments(t, attached);
    setAttached([]);
    const agentish = m === "agent" || m === "team";
    onSend(t, {
      queue,
      check: agentish && showCheck ? check.trim() || undefined : undefined,
      network: agentish && network && network !== netDefault ? network : undefined,
    });
    setText("");
  };

  const current = models?.find((m) => m.id === model);
  const hint = running ? "Enter to send now · Ctrl+Enter to queue after this step" : (placeholder ?? "Ask Gubern, or describe a task");

  return (
    <div className="w-full">
      <FilePicker
        open={picking}
        onClose={() => setPicking(false)}
        onPick={(f) => {
          setAttached((a) => (a.length >= 3 ? a : [...a, f]));
          setPicking(false);
          area.current?.focus();
        }}
      />
      {suggestions.length > 0 && (
        <ul className="mb-2 overflow-hidden rounded-xl border border-border bg-surface shadow-lg" role="listbox" aria-label="Commands">
          {suggestions.map((c) => (
            <li key={c.name}>
              <button
                type="button"
                onClick={() => {
                  setText(`/${c.name} `);
                  area.current?.focus();
                }}
                className="flex w-full cursor-pointer items-center gap-3 px-3 py-2 text-left hover:bg-surface-2"
              >
                <span className="rounded bg-primary/15 px-1.5 py-0.5 font-mono text-[12px] text-primary">/{c.name}</span>
                <span className="text-[13px] text-secondary-foreground">{c.summary}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
      <AddFolderDialog
        open={addingFolder}
        onClose={() => setAddingFolder(false)}
        onAdded={(name) => {
          setPref("workspace", name);
          setAddingFolder(false);
        }}
      />
      <div
        className={cx(
          "rounded-xl border border-border bg-surface shadow-sm transition-colors duration-150 focus-within:border-primary/60",
          compact ? "px-3 py-2" : "px-4 pb-2 pt-3",
        )}
      >
        <label className="sr-only" htmlFor={`composer-${draftKey}`}>
          Message
        </label>
        <textarea
          id={`composer-${draftKey}`}
          ref={area}
          rows={compact ? 1 : 2}
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder={hint}
          onKeyDown={(e) => {
            if (e.key === "@") {
              e.preventDefault();
              setPicking(true);
              return;
            }
            if (e.key === "Tab" && suggestions.length > 0) {
              e.preventDefault();
              setText(`/${suggestions[0].name} `);
              return;
            }
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              submit(running ? e.ctrlKey || e.metaKey : false);
            } else if (e.key === "Escape" && running && onStop) {
              e.preventDefault();
              onStop();
            }
          }}
          className="block w-full resize-none bg-transparent text-[15px] leading-relaxed outline-none placeholder:text-muted focus-visible:outline-none"
        />
        {attached.length > 0 && (
          <div className="mt-2 flex flex-wrap gap-1.5">
            {attached.map((f) => (
              <span key={f.path} className="inline-flex items-center gap-1.5 rounded-full border border-border bg-surface-2 py-0.5 pl-2.5 pr-1 text-[12px]">
                <Paperclip className="h-3 w-3 text-success" aria-hidden />
                <span className="max-w-[180px] truncate" title={f.path}>
                  {f.name}
                </span>
                <button type="button" aria-label={`Remove ${f.name}`} onClick={() => setAttached((a) => a.filter((x) => x !== f))} className="cursor-pointer rounded-full p-0.5 hover:bg-accent">
                  <X className="h-3 w-3" />
                </button>
              </span>
            ))}
          </div>
        )}
        {(mode === "agent" || mode === "team") && showCheck && (
          <div className="mt-2 flex items-center gap-2 rounded-lg border border-border bg-background px-2.5 py-1.5">
            <ListChecks className="h-4 w-4 shrink-0 text-success" aria-hidden />
            <label className="sr-only" htmlFor={`check-${draftKey}`}>
              Done when this command passes
            </label>
            <input
              id={`check-${draftKey}`}
              value={check}
              onChange={(e) => setCheck(e.target.value)}
              placeholder="Done when this passes, e.g. go test ./..."
              spellCheck={false}
              className="min-w-0 flex-1 bg-transparent font-mono text-[13px] outline-none placeholder:font-sans placeholder:text-muted"
            />
            <button
              type="button"
              aria-label="Remove the check"
              onClick={() => {
                setShowCheck(false);
                setCheck("");
              }}
              className="flex h-6 w-6 cursor-pointer items-center justify-center rounded text-muted hover:bg-accent hover:text-foreground"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}
        <div className="mt-1 flex items-center gap-1">
          {(mode === "agent" || mode === "team") && !showCheck && (
            <button
              type="button"
              onClick={() => setShowCheck(true)}
              title="Add a completion check: the run counts as done only when this command passes"
              className="flex h-8 cursor-pointer items-center gap-1.5 rounded px-2 text-[12px] text-muted hover:bg-accent hover:text-foreground"
            >
              <ListChecks className="h-4 w-4" aria-hidden />
              Add check
            </button>
          )}
          {(mode === "agent" || mode === "team") && network && (
            <button
              type="button"
              onClick={() => setNetChoice(network === "on" ? "off" : "on")}
              aria-pressed={network === "on"}
              title={
                network === "on"
                  ? netDefault === "off"
                    ? "Network on for this run: it asks for your approval when the run starts. Click to keep it off."
                    : "Commands in this run can reach the network. Click to turn it off for this run."
                  : "Commands in this run get no network (loopback only). Click to turn it on."
              }
              className={cx(
                "flex h-8 cursor-pointer items-center gap-1.5 rounded px-2 text-[12px] hover:bg-accent",
                network !== netDefault ? "text-warning" : "text-muted hover:text-foreground",
              )}
            >
              {network === "on" ? <Globe className="h-4 w-4" aria-hidden /> : <GlobeLock className="h-4 w-4" aria-hidden />}
              {network === "on" ? "Network on" : "Network off"}
              {network === "on" && netDefault === "off" && <span className="text-muted">· needs approval</span>}
            </button>
          )}
          <button
            type="button"
            aria-label="Attach a file from this computer (@)"
            title="Attach a file from this computer (@)"
            onClick={() => setPicking(true)}
            className="flex h-8 w-8 cursor-pointer items-center justify-center rounded text-muted hover:bg-accent hover:text-foreground"
          >
            <Paperclip className="h-4 w-4" />
          </button>
          <div className="flex-1" />
          {running && onStop && (
            <button
              type="button"
              onClick={onStop}
              aria-label="Stop the agent (Esc)"
              title="Stop (Esc)"
              className="flex h-8 w-8 cursor-pointer items-center justify-center rounded-full bg-foreground text-background hover:opacity-90"
            >
              <Square className="h-3.5 w-3.5 fill-current" />
            </button>
          )}
          <button
            type="button"
            onClick={() => submit(false)}
            disabled={!text.trim()}
            aria-label="Send (Enter)"
            title="Send (Enter)"
            className="flex h-8 w-8 cursor-pointer items-center justify-center rounded-full bg-primary text-primary-foreground transition-opacity duration-150 disabled:cursor-not-allowed disabled:opacity-30"
          >
            <ArrowUp className="h-4 w-4" />
          </button>
        </div>
      </div>

      {!compact && (
        <div className="mt-2 flex flex-wrap items-center gap-1 px-1 text-[13px]">
          <Popover
            label="Workspace"
            width="w-64"
            trigger={({ toggle, ref, open }) => (
              <button
                ref={ref}
                type="button"
                onClick={toggle}
                aria-expanded={open}
                className="flex h-7 cursor-pointer items-center gap-1.5 rounded px-2 text-muted hover:bg-accent hover:text-foreground"
              >
                <Folder className="h-3.5 w-3.5" aria-hidden />
                {workspace}
                <ChevronDown className="h-3.5 w-3.5" aria-hidden />
              </button>
            )}
          >
            {(close) => (
              <>
                <p className="px-2.5 pb-1 pt-1.5 text-[12px] text-muted">The folder agent runs work in: relative paths, skills and checks use it.</p>
                {(workspaces ?? []).map((w) => (
                  <MenuItem key={w} checked={w === workspace} onSelect={() => (setPref("workspace", w), close())}>
                    <span className="font-mono text-[13px]">{w}</span>
                  </MenuItem>
                ))}
                {canAddWorkspace && (
                  <MenuItem
                    onSelect={() => {
                      close();
                      setAddingFolder(true);
                    }}
                  >
                    <span className="flex items-center gap-1.5 text-[13px]">
                      <FolderPlus className="h-3.5 w-3.5" aria-hidden />
                      Add folder…
                    </span>
                  </MenuItem>
                )}
              </>
            )}
          </Popover>
          <Popover
            label="What this chat may do"
            width="w-80"
            trigger={({ toggle, ref, open }) => (
              <button
                ref={ref}
                type="button"
                onClick={toggle}
                aria-expanded={open}
                aria-label={`What this chat may do: ${ACCESS_LABEL[access]}`}
                className={cx(
                  "flex h-7 cursor-pointer items-center gap-1.5 rounded-full border px-2.5",
                  access === "operate" ? "border-primary/50 bg-primary/10 text-primary" : "border-border text-muted hover:text-foreground",
                )}
              >
                {access === "operate" ? <ShieldCheck className="h-3.5 w-3.5" aria-hidden /> : <Eye className="h-3.5 w-3.5" aria-hidden />}
                {ACCESS_LABEL[access]}
                <ChevronDown className="h-3.5 w-3.5" aria-hidden />
              </button>
            )}
          >
            {(close) =>
              ACCESS_CHOICES.map((c) => (
                <MenuItem key={c.value || "default"} hint={c.hint} checked={c.value === access} onSelect={() => (setPref("access", c.value), close())}>
                  {c.label}
                </MenuItem>
              ))
            }
          </Popover>
          <Popover
            label="Mode"
            width="w-80"
            trigger={({ toggle, ref, open }) => (
              <button
                ref={ref}
                type="button"
                onClick={toggle}
                aria-expanded={open}
                className="flex h-7 cursor-pointer items-center gap-1 rounded px-2 text-muted hover:bg-accent hover:text-foreground"
              >
                {MODES.find((m) => m.value === mode)?.label}
                <ChevronDown className="h-3.5 w-3.5" aria-hidden />
              </button>
            )}
          >
            {(close) =>
              MODES.map((m) => (
                <MenuItem key={m.value} hint={m.hint} checked={m.value === mode} onSelect={() => (setPref("mode", m.value), close())}>
                  {m.label}
                </MenuItem>
              ))
            }
          </Popover>
          <div className="flex-1" />
          {FEATURES.modelPicker && (
          <Popover
            label="Model and effort"
            align="end"
            width="w-80"
            trigger={({ toggle, ref, open }) => (
              <button
                ref={ref}
                type="button"
                onClick={toggle}
                aria-expanded={open}
                className="flex h-7 cursor-pointer items-center gap-1.5 rounded px-2 hover:bg-accent"
              >
                <span className="text-foreground">{current?.label ?? model}</span>
                <span className="capitalize text-muted">{effort}</span>
                <ChevronDown className="h-3.5 w-3.5 text-muted" aria-hidden />
              </button>
            )}
          >
            {(close) => (
              <div
                onKeyDown={(e) => {
                  const n = Number(e.key);
                  if (n >= 1 && models && n <= models.length) {
                    setPref("model", models[n - 1].id);
                    close();
                  }
                }}
              >
                {(models ?? []).map((m, i) => (
                  <MenuItem
                    key={m.id}
                    hint={`${m.purpose} · ${m.provider}`}
                    checked={m.id === model}
                    shortcut={String(i + 1)}
                    onSelect={() => (setPref("model", m.id), close())}
                  >
                    {m.label}
                  </MenuItem>
                ))}
                <div className="my-1 border-t border-border" />
                <p className="px-2.5 pb-1 pt-1 text-[12px] text-muted">Effort: higher means more thorough answers, but slower and costlier.</p>
                <div className="grid grid-cols-4 gap-1 px-1.5 pb-1.5" role="radiogroup" aria-label="Effort">
                  {EFFORTS.map((ef) => (
                    <button
                      key={ef.value}
                      type="button"
                      role="radio"
                      aria-checked={effort === ef.value}
                      title={ef.hint}
                      onClick={() => setPref("effort", ef.value)}
                      className={cx(
                        "cursor-pointer rounded border px-1 py-1 text-[12px]",
                        effort === ef.value ? "border-primary bg-primary/10 text-foreground" : "border-border text-muted hover:text-foreground",
                      )}
                    >
                      {ef.label}
                    </button>
                  ))}
                </div>
                <div className="my-1 border-t border-border" />
                <MenuItem onSelect={() => (close(), openSettings("models"))}>More models and providers…</MenuItem>
              </div>
            )}
          </Popover>
          )}
          {FEATURES.settingsPreviewSections && (
          <button
            type="button"
            onClick={() => openSettings("agent")}
            title="Approval policy: change in Settings → Agent"
            className="flex h-7 cursor-pointer items-center gap-1 rounded px-2 text-muted hover:bg-accent hover:text-foreground"
          >
            <ShieldCheck className="h-3.5 w-3.5" aria-hidden />
            Manual
          </button>
          )}
        </div>
      )}
    </div>
  );
}

export function AddFolderDialog({ open, onClose, onAdded }: { open: boolean; onClose: () => void; onAdded: (name: string) => void }) {
  const [path, setPath] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const qc = useQueryClient();
  const submit = async () => {
    setBusy(true);
    setError(undefined);
    try {
      const name = await client.addWorkspace(path.trim());
      await qc.invalidateQueries({ queryKey: ["gubern", "workspaces"] });
      setPath("");
      onAdded(name);
    } catch (e) {
      setError(e instanceof Error ? e.message : "The folder couldn't be added.");
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog open={open} onClose={onClose} title="Add a folder" className="max-w-lg">
      <form
        className="space-y-3 p-5"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <p className="text-[13px] text-muted">
          Any folder on the server. Agent runs in it still ask before changing anything or running commands.
        </p>
        <label className="block text-[13px] font-medium" htmlFor="add-folder-path">
          Folder path
        </label>
        <input
          id="add-folder-path"
          value={path}
          onChange={(e) => setPath(e.target.value)}
          placeholder="D:\projects\site  or  /home/me/site"
          spellCheck={false}
          autoFocus
          className="w-full rounded-lg border border-border bg-background px-3 py-2 font-mono text-[13px] outline-none focus:border-primary"
        />
        {error && <p className="text-[13px] text-danger">{error}</p>}
        <div className="flex justify-end gap-2">
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" type="submit" disabled={busy || !path.trim()}>
            {busy ? "Adding…" : "Add folder"}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
