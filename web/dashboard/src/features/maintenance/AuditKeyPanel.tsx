import { useCallback, useEffect, useState } from "react";
import { KeyRound } from "lucide-react";
import { useNavigate } from "react-router";
import { auditKeys, proposeRotation, stepUp, type AuditKeyState } from "../../data/auditkey";
import type { PresenceRequest } from "../../data/presence";
import { PresenceConfirm } from "./PresenceConfirm";
import { useCan, usingMock } from "../../data/client";
import { Button, Dialog } from "../../ui/primitives";
import { useUIStore } from "../../store";

// Audit signing-key rotation. The server allows it only to the owner, in
// the dashboard at this computer, confirming this exact rotation with
// Windows Hello (or, while at-PC confirmation is off, re-entering their API
// key); it then waits for an approval only a person can give. History keeps
// its signatures.
export function AuditKeyPanel() {
  const canManage = useCan("system:manage");
  const toast = useUIStore((s) => s.toast);
  const closeSettings = useUIStore((s) => s.closeSettings);
  const navigate = useNavigate();
  const [state, setState] = useState<AuditKeyState | null>(null);
  const [reason, setReason] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [askKey, setAskKey] = useState(false);
  const [key, setKey] = useState("");
  const [presence, setPresence] = useState<PresenceRequest | null>(null);

  useEffect(() => {
    if (!canManage || usingMock) return;
    let live = true;
    auditKeys()
      .then((s) => live && setState(s))
      .catch(() => live && setError("The audit keys couldn't be read."));
    return () => {
      live = false;
    };
  }, [canManage]);

  const propose = useCallback(
    async (presenceId?: string) => {
      setBusy(true);
      setError("");
      try {
        const r = await proposeRotation(reason.trim(), presenceId);
        if (r.ok) {
          setPresence(null);
          toast({ text: "Rotation proposed. Approve it in the Inbox.", tone: "success" });
          closeSettings();
          navigate("/inbox");
        } else if (r.reason === "presence-required") {
          setPresence(r.presence);
        } else if (r.reason === "step-up-required") {
          setAskKey(true);
        } else {
          setPresence(null);
          setError(r.message);
        }
      } finally {
        setBusy(false);
      }
    },
    [reason, toast, closeSettings, navigate],
  );
  const onConfirmed = useCallback((r: PresenceRequest) => void propose(r.id), [propose]);

  if (!canManage || usingMock) return null;

  const confirmIdentity = async () => {
    setBusy(true);
    const r = await stepUp(key);
    setKey("");
    setBusy(false);
    if (!r.ok) {
      setError(r.message);
      setAskKey(false);
      return;
    }
    setAskKey(false);
    await propose();
  };

  return (
    <section className="mb-8" aria-label="Audit signing key">
      <h3 className="mb-1 flex items-center gap-2 text-[15px] font-semibold">
        <KeyRound className="h-4 w-4 text-muted" aria-hidden />
        Audit signing key
      </h3>
      <p className="mb-3 text-[13px] text-muted">
        Rotating starts a new signing key. Earlier records keep their signatures and still verify; the change itself is recorded in the
        log. You'll be asked to confirm it's you, and then to approve it in the Inbox.
      </p>
      {state && (
        <ul className="mb-3 space-y-1 text-[13px]" aria-label="Audit keys">
          {state.keys.map((k) => (
            <li key={k.kid} className="flex gap-2 font-mono text-[12px]">
              <span className="w-8">{k.kid}</span>
              <span className={k.kid === state.current ? "text-success" : "text-muted"}>{k.kid === state.current ? "current" : k.state}</span>
              <span className="text-muted">{k.derived ? "derived from the master key" : k.fingerprint?.slice(0, 16)}</span>
            </li>
          ))}
        </ul>
      )}
      <label className="block text-[13px]">
        <span className="text-muted">Reason (recorded)</span>
        <input value={reason} onChange={(e) => setReason(e.target.value)} className="mt-1 h-9 w-full rounded border border-border bg-background px-3" aria-label="Rotation reason" />
      </label>
      {error && (
        <p role="alert" className="mt-2 text-[13px] text-danger">
          {error}
        </p>
      )}
      <Button className="mt-3" variant="danger" busy={busy} disabled={reason.trim().length < 10} onClick={() => void propose()}>
        Rotate the audit key…
      </Button>
      <PresenceConfirm
        key={presence?.id ?? "none"}
        request={presence}
        title="Confirm on this computer"
        what="Rotating the audit signing key needs a Windows Hello confirmation of this exact rotation."
        onConfirmed={onConfirmed}
        onClose={() => setPresence(null)}
      />
      <Dialog open={askKey} onClose={() => setAskKey(false)} title="Confirm it's you" className="max-w-md">
        <div className="space-y-3 px-5 py-4 text-sm">
          <p>Enter the API key you signed in with. It's checked once and not stored.</p>
          <input
            type="password"
            autoComplete="off"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            aria-label="Your API key"
            className="h-9 w-full rounded border border-border bg-background px-3 font-mono"
            data-autofocus
          />
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setAskKey(false)}>
            Cancel
          </Button>
          <Button variant="primary" busy={busy} disabled={!key.trim()} onClick={() => void confirmIdentity()}>
            Confirm
          </Button>
        </div>
      </Dialog>
    </section>
  );
}
