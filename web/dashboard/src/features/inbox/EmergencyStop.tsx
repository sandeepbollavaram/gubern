import { useState } from "react";
import { OctagonX } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { client, useCan, useEmergencyStop } from "../../data/client";
import { Button, Dialog, RelTime } from "../../ui/primitives";
import { useUIStore } from "../../store";

// The emergency stop (decisions D12 and D42; /api/emergency-stop). Stopping
// cancels every live run, rejects every pending approval and refuses new
// agent work. Anyone who may decide approvals can stop. Only a person at this
// computer can release it; the server decides that, and this screen only
// explains a refusal.

/** The banner every page shows while the emergency stop is in force. */
export function EmergencyStopBanner() {
  const { data } = useEmergencyStop();
  const canRelease = useCan("system:manage");
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const [busy, setBusy] = useState(false);
  if (!data?.stopped) return null;

  const release = async () => {
    setBusy(true);
    try {
      await client.releaseEmergencyStop();
      await qc.invalidateQueries({ queryKey: ["gubern"] });
      toast({ text: "Emergency stop released. Agents can run again.", tone: "success" });
    } catch (e) {
      const { status, reason } = e as { status?: number; reason?: string };
      toast({
        text:
          status === 503 && reason === "audit-unavailable"
            ? "The audit log can't be written, so the stop stays on."
            : status === 403
              ? "Only a person at this computer can release the emergency stop."
              : "Couldn't release the emergency stop.",
        tone: "error",
      });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div role="alert" className="flex shrink-0 items-center gap-3 border-b border-danger/40 bg-danger/[0.12] px-4 py-2 text-[13px]">
      <OctagonX className="h-4 w-4 shrink-0 text-danger" aria-hidden />
      <p className="min-w-0 flex-1 text-foreground">
        <span className="font-semibold text-danger">Emergency stop is on.</span> No agent work runs until it is released
        {data.by && <> · stopped by {data.by}</>}
        {data.at && (
          <>
            {" "}
            <RelTime at={data.at} />
          </>
        )}
        {data.reason && <> · “{data.reason}”</>}.
      </p>
      {canRelease && (
        <Button size="sm" busy={busy} onClick={() => void release()}>
          Release
        </Button>
      )}
    </div>
  );
}

/** The stop control, at the top of the Inbox. */
export function EmergencyStopCard() {
  const { data } = useEmergencyStop();
  const canStop = useCan("approvals:decide");
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const [open, setOpen] = useState(false);
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  if (!data?.available || data.stopped || !canStop) return null;

  const stop = async () => {
    setBusy(true);
    try {
      const r = await client.stopAllAgents(reason.trim());
      await qc.invalidateQueries({ queryKey: ["gubern"] });
      setOpen(false);
      toast({
        text: `All agent work stopped: ${r.runsCancelled} run${r.runsCancelled === 1 ? "" : "s"} cancelled, ${r.approvalsRejected} approval${r.approvalsRejected === 1 ? "" : "s"} rejected.`,
        tone: "success",
      });
    } catch {
      toast({ text: "Couldn't stop the agents. Try again, or stop the Gubern process.", tone: "error" });
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="mb-6 flex items-center gap-3 rounded-xl border border-border bg-surface p-4" aria-label="Emergency stop">
      <OctagonX className="h-5 w-5 shrink-0 text-danger" aria-hidden />
      <div className="min-w-0 flex-1">
        <p className="text-sm font-semibold">Emergency stop</p>
        <p className="mt-0.5 text-[13px] text-muted">Stops every running agent at once and rejects everything waiting for approval.</p>
      </div>
      <Button variant="danger" onClick={() => (setReason(""), setOpen(true))}>
        Stop all agents…
      </Button>
      <Dialog open={open} onClose={() => setOpen(false)} title="Stop all agent work?" className="max-w-md">
        <div className="space-y-3 px-5 py-4 text-sm">
          <ul className="list-disc space-y-1 pl-5 text-[13px] text-secondary-foreground">
            <li>Every running agent and run is cancelled.</li>
            <li>Every approval waiting on a person is rejected.</li>
            <li>Nothing new runs until a person releases the stop at this computer.</li>
          </ul>
          <label className="block text-[13px]">
            <span className="text-secondary-foreground">Reason (optional, goes in the audit log)</span>
            <input
              type="text"
              value={reason}
              maxLength={200}
              onChange={(e) => setReason(e.target.value)}
              className="mt-1 h-10 w-full rounded border border-border bg-background px-3 text-sm"
              data-autofocus
            />
          </label>
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setOpen(false)}>
            Cancel
          </Button>
          <Button variant="danger" busy={busy} onClick={() => void stop()}>
            Stop everything
          </Button>
        </div>
      </Dialog>
    </section>
  );
}
