import { useEffect, useState } from "react";
import { Fingerprint } from "lucide-react";
import { waitForPresence, type PresenceRequest } from "../../data/presence";
import { Button, Dialog } from "../../ui/primitives";

// Waits for a confirmation on this computer. The WebAuthn ceremony runs on
// the dedicated loopback page, which the person opens with a click (never
// automatically); this dialog only shows what is being confirmed and polls
// until the server reports it confirmed. Callers key it by the request ID,
// so each request starts with fresh state.
export function PresenceConfirm({
  request,
  title,
  what,
  enrollment = false,
  onConfirmed,
  onClose,
}: {
  request: PresenceRequest | null;
  title: string;
  what: string;
  enrollment?: boolean;
  onConfirmed: (r: PresenceRequest) => void;
  onClose: () => void;
}) {
  const [opened, setOpened] = useState(false);
  const [note, setNote] = useState("");

  useEffect(() => {
    if (!request) return;
    const ctl = new AbortController();
    waitForPresence(request.id, ctl.signal)
      .then((st) => {
        if (ctl.signal.aborted) return;
        if (st === "verified" || st === "enrolled") onConfirmed(request);
        else setNote("The confirmation expired or was refused. Start again.");
      })
      .catch(() => !ctl.signal.aborted && setNote("The server couldn't be reached."));
    return () => ctl.abort();
  }, [request, onConfirmed]);

  const open = () => {
    if (!request) return;
    window.open(request.confirmUrl, "_blank", "noopener,noreferrer");
    setOpened(true);
  };

  return (
    <Dialog open={!!request} onClose={onClose} title={title} className="max-w-md">
      <div className="space-y-3 px-5 py-4 text-sm">
        <p>{what}</p>
        <p className="text-muted">
          {enrollment
            ? "On the page that opens, type the code from `gubern presence enroll-code` (run it in a terminal on this computer), then use Windows Hello."
            : "On the page that opens, check the action and its hash, then confirm with Windows Hello. This dialog continues by itself."}
        </p>
        {request && (
          <dl className="grid grid-cols-[max-content_1fr] gap-x-3 gap-y-1 text-[12px]">
            <dt className="text-muted">Action hash</dt>
            <dd className="break-all font-mono">{request.hash.slice(0, 16)}…</dd>
            <dt className="text-muted">Expires</dt>
            <dd>{request.expires ? new Date(request.expires).toLocaleTimeString() : ""}</dd>
          </dl>
        )}
        {opened && !note && <p role="status">Waiting for the confirmation…</p>}
        {note && (
          <p role="alert" className="text-danger">
            {note}
          </p>
        )}
      </div>
      <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
        <Button variant="ghost" onClick={onClose}>
          Cancel
        </Button>
        <Button variant="primary" onClick={open} disabled={!!note}>
          <Fingerprint className="h-4 w-4" aria-hidden />
          Open the confirmation page
        </Button>
      </div>
    </Dialog>
  );
}
