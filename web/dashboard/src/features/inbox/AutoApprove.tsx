import { useState } from "react";
import { ShieldAlert, ShieldCheck, Zap } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { client, useAutoApprove, useCan } from "../../data/client";
import { Button, Dialog, RelTime } from "../../ui/primitives";
import { useUIStore } from "../../store";

const VIA: Record<string, string> = { dashboard: "the dashboard", mobile: "a phone", cli: "the command line", api: "the API", tui: "the terminal" };

function useSetAuto() {
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const [busy, setBusy] = useState(false);
  const set = async (enabled: boolean) => {
    setBusy(true);
    try {
      await client.setAutoApprove(enabled);
      await qc.invalidateQueries({ queryKey: ["gubern"] });
      toast({ text: enabled ? "Auto-approve is on" : "Auto-approve is off", tone: "success" });
      return true;
    } catch (e) {
      const status = (e as { status?: number }).status;
      toast({ text: status === 403 ? "Only the owner can turn this on, from this computer." : "Couldn't change auto-approve.", tone: "error" });
      return false;
    } finally {
      setBusy(false);
    }
  };
  return { set, busy };
}

/** The banner every page shows while auto-approve is on (D-AUTO1). */
export function AutoApproveBanner() {
  const { data } = useAutoApprove();
  const { set, busy } = useSetAuto();
  if (!data?.enabled) return null;
  return (
    <div role="alert" className="flex shrink-0 items-center gap-3 border-b border-danger/40 bg-danger/[0.12] px-4 py-2 text-[13px]">
      <Zap className="h-4 w-4 shrink-0 text-danger" aria-hidden />
      <p className="min-w-0 flex-1 text-foreground">
        <span className="font-semibold text-danger">Auto-approve is on.</span> File changes and other routine actions run without asking you; shell commands and person-only actions still ask
        {data.decided > 0 && <> · {data.decided} approved automatically</>}.
      </p>
      <Button size="sm" variant="danger" busy={busy} onClick={() => void set(false)}>
        Turn off
      </Button>
    </div>
  );
}

/** The switch, at the top of the Inbox. */
export function AutoApproveCard() {
  const { data } = useAutoApprove();
  const canManage = useCan("system:manage");
  const { set, busy } = useSetAuto();
  const [confirm, setConfirm] = useState(false);
  const [understood, setUnderstood] = useState(false);
  if (!data?.available) return null;

  if (data.enabled) {
    return (
      <section className="mb-6 rounded-xl border border-danger/40 bg-danger/[0.08] p-4" aria-label="Auto-approve">
        <div className="flex items-start gap-3">
          <ShieldAlert className="mt-0.5 h-5 w-5 shrink-0 text-danger" aria-hidden />
          <div className="min-w-0 flex-1">
            <p className="text-sm font-semibold text-danger">Auto-approve is on</p>
            <p className="mt-1 text-[13px] text-secondary-foreground">
              Approvals are decided as you, the moment an agent asks, within what you may approve. Sandbox and policy limits still apply.
              Turned on {data.since ? <RelTime at={data.since} /> : null}
              {data.changedVia ? <> from {VIA[data.changedVia] ?? data.changedVia}</> : null} · {data.decided} approved automatically.
            </p>
          </div>
          <Button variant="danger" busy={busy} onClick={() => void set(false)}>
            Turn off
          </Button>
        </div>
      </section>
    );
  }

  return (
    <section className="mb-6 flex items-center gap-3 rounded-xl border border-border bg-surface p-4" aria-label="Auto-approve">
      <ShieldCheck className="h-5 w-5 shrink-0 text-success" aria-hidden />
      <div className="min-w-0 flex-1">
        <p className="text-sm font-semibold">Approvals ask you first</p>
        <p className="mt-0.5 text-[13px] text-muted">
          {canManage ? "You can let routine actions run without asking. Shell commands always ask. Off by default; turn it off again from here or your phone." : "Only the owner can turn on auto-approve."}
        </p>
      </div>
      {canManage && (
        <Button onClick={() => (setUnderstood(false), setConfirm(true))} icon={<Zap className="h-4 w-4" aria-hidden />}>
          Auto-approve…
        </Button>
      )}
      <Dialog open={confirm} onClose={() => setConfirm(false)} title="Approve everything automatically?" className="max-w-md">
        <div className="space-y-3 px-5 py-4 text-sm">
          <p>Routine actions an agent asks for, such as file changes, will run at once, decided as you, on every chat and run.</p>
          <ul className="list-disc space-y-1 pl-5 text-[13px] text-secondary-foreground">
            <li>Shell commands, app builds, deletions, pushes, installs, browser and connector actions, and escalations still ask you.</li>
            <li>Sandbox and policy limits still apply; it never approves more than you could.</li>
            <li>Every automatic decision is in the audit log as "auto".</li>
            <li>Your phone shows a warning while it's on and can turn it off.</li>
          </ul>
          <label className="flex cursor-pointer items-start gap-2 pt-1 text-[13px]">
            <input type="checkbox" className="mt-0.5" checked={understood} onChange={(e) => setUnderstood(e.target.checked)} data-autofocus />
            I understand agents will act without asking me.
          </label>
        </div>
        <div className="flex justify-end gap-2 border-t border-border px-5 py-3">
          <Button variant="ghost" onClick={() => setConfirm(false)}>
            Cancel
          </Button>
          <Button
            variant="danger"
            busy={busy}
            disabled={!understood}
            onClick={() => void set(true).then((ok) => ok && setConfirm(false))}
          >
            Turn on auto-approve
          </Button>
        </div>
      </Dialog>
    </section>
  );
}
