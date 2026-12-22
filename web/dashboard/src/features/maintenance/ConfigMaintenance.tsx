import { useEffect, useState } from "react";
import { FileCog } from "lucide-react";
import { useNavigate } from "react-router";
import { activeConfig, proposeConfig, type ActiveConfig } from "../../data/maintenance";
import { useCan, usingMock } from "../../data/client";
import { Button } from "../../ui/primitives";
import { useUIStore } from "../../store";

// The configuration maintenance panel (decision D18, R3 G-15b). Agent and
// file tools can't change Gubern's own configuration; this is the one way
// to change it from here: the server validates the proposal and opens a
// high-risk approval with the diff, and applies it only after a person
// approves, if the file hasn't changed meanwhile, with a rollback copy and
// an audit record.
export function ConfigMaintenance() {
  const canManage = useCan("system:manage");
  const toast = useUIStore((s) => s.toast);
  const closeSettings = useUIStore((s) => s.closeSettings);
  const navigate = useNavigate();
  const [cfg, setCfg] = useState<ActiveConfig | null>(null);
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (!canManage || usingMock) return;
    let live = true;
    activeConfig()
      .then((c) => {
        if (!live) return;
        setCfg(c);
        setText(c.text);
      })
      .catch(() => live && setError("The configuration couldn't be read."));
    return () => {
      live = false;
    };
  }, [canManage]);

  if (!canManage || usingMock) return null;

  const changed = cfg !== null && text !== cfg.text;
  const propose = async () => {
    setBusy(true);
    setError("");
    try {
      const r = await proposeConfig(text);
      if (r.ok) {
        toast({ text: "Proposed. Approve it in the Inbox to apply it.", tone: "success" });
        closeSettings();
        navigate("/inbox");
      } else {
        setError(r.message);
      }
    } catch {
      setError("The proposal couldn't be sent.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="mb-8" aria-label="Configuration maintenance">
      <h3 className="mb-1 flex items-center gap-2 text-[15px] font-semibold">
        <FileCog className="h-4 w-4 text-muted" aria-hidden />
        Configuration
      </h3>
      <p className="mb-3 text-[13px] text-muted">
        Agents and file tools can't change this file. A change here is checked by the server, then waits for a high-risk approval that shows exactly
        what changes. It's applied only if the file hasn't changed since, with a rollback copy kept beside it, and recorded in the audit log.
      </p>
      {cfg && (
        <p className="mb-2 font-mono text-[12px] text-muted" title={cfg.sha256}>
          sha256 {cfg.sha256.slice(0, 16)}…
        </p>
      )}
      <textarea
        value={text}
        onChange={(e) => setText(e.target.value)}
        spellCheck={false}
        aria-label="Gubern configuration"
        disabled={!cfg}
        className="h-64 w-full resize-y rounded border border-border bg-background p-3 font-mono text-[13px] leading-relaxed outline-none focus:border-primary/60"
      />
      {error && (
        <p role="alert" className="mt-2 whitespace-pre-wrap rounded border border-danger/40 bg-danger/10 px-3 py-2 text-[13px] text-danger">
          {error}
        </p>
      )}
      <div className="mt-3 flex items-center gap-2">
        <Button variant="primary" busy={busy} disabled={!changed} onClick={() => void propose()}>
          Propose change…
        </Button>
        {changed && (
          <Button variant="ghost" onClick={() => cfg && setText(cfg.text)}>
            Discard edits
          </Button>
        )}
      </div>
    </section>
  );
}
