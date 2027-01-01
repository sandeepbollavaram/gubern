import { useCallback, useEffect, useState } from "react";
import { Fingerprint } from "lucide-react";
import { presenceInfo, revokeCredential, startEnrollment, type PresenceInfo, type PresenceRequest } from "../../data/presence";
import { useCan, usingMock } from "../../data/client";
import { Button } from "../../ui/primitives";
import { PresenceConfirm } from "./PresenceConfirm";

// At-PC confirmation: the authenticators (Windows Hello) that confirm
// privileged operations at this computer. Enrolling needs a one-time code
// from the local CLI; adding a second needs a confirmation by the first;
// revoking needs a confirmation too, and the last one can't be revoked here
// (the CLI's recovery code replaces it).
export function PresencePanel() {
  const canManage = useCan("system:manage");
  const [info, setInfo] = useState<PresenceInfo | null>(null);
  const [label, setLabel] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<{ req: PresenceRequest; kind: "enroll" | "revoke"; cred?: string } | null>(null);

  const refresh = useCallback(() => {
    presenceInfo()
      .then(setInfo)
      .catch(() => setError("At-PC confirmation settings couldn't be read here (they're shown only at this computer)."));
  }, []);

  useEffect(() => {
    if (!canManage || usingMock) return;
    refresh();
  }, [canManage, refresh]);

  const onConfirmed = useCallback(
    async (r: PresenceRequest) => {
      const p = pending;
      if (!p) return;
      if (p.kind === "enroll") {
        setPending(null);
        setLabel("");
        refresh();
        return;
      }
      const res = await revokeCredential(p.cred ?? "", "revoked from the dashboard", r.id);
      setPending(null);
      if (!res.ok && "message" in res) setError(res.message);
      refresh();
    },
    [pending, refresh],
  );
  const handleConfirmed = useCallback((r: PresenceRequest) => void onConfirmed(r), [onConfirmed]);

  if (!canManage || usingMock) return null;

  const enroll = async () => {
    setBusy(true);
    setError("");
    try {
      const req = await startEnrollment(label.trim() || "this computer", "enroll an authenticator from the dashboard");
      setPending({ req, kind: "enroll" });
    } catch (e) {
      setError(e instanceof Error ? e.message : "Enrollment couldn't start.");
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (credId: string) => {
    setError("");
    const res = await revokeCredential(credId, "revoked from the dashboard");
    if (res.ok) refresh();
    else if ("presence" in res) setPending({ req: res.presence, kind: "revoke", cred: credId });
    else setError(res.message);
  };

  const active = (info?.credentials ?? []).filter((c) => !c.revoked_at);

  return (
    <section className="mb-8" aria-label="At-PC confirmation">
      <h3 className="mb-1 flex items-center gap-2 text-[15px] font-semibold">
        <Fingerprint className="h-4 w-4 text-muted" aria-hidden />
        At-PC confirmation
      </h3>
      {info && !info.enabled && (
        <p className="text-[13px] text-muted">
          Off. Privileged actions at this computer ask for your API key again. To use Windows Hello instead, set{" "}
          <code className="font-mono">security: presence: enabled: true</code> in the config.
        </p>
      )}
      {info?.enabled && (
        <>
          <p className="mb-2 text-[13px] text-muted">
            Privileged actions at this computer (such as rotating the audit key) need a Windows Hello confirmation of that exact action.
          </p>
          <p className="mb-3 text-[12px] text-muted">{info.assurance}</p>
          {active.length === 0 ? (
            <p className="mb-3 text-[13px]">No authenticator is enrolled yet.</p>
          ) : (
            <ul className="mb-3 space-y-1 text-[13px]" aria-label="Enrolled authenticators">
              {active.map((c) => (
                <li key={c.id} className="flex items-center gap-2">
                  <span className="font-medium">{c.label || "unnamed"}</span>
                  <span className="text-muted">enrolled {new Date(c.enrolled_at).toLocaleDateString()}</span>
                  {active.length > 1 && (
                    <Button variant="ghost" className="ml-auto" onClick={() => void revoke(c.id)}>
                      Revoke…
                    </Button>
                  )}
                </li>
              ))}
            </ul>
          )}
          <label className="block text-[13px]">
            <span className="text-muted">Name for the new authenticator</span>
            <input
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              maxLength={64}
              placeholder="this laptop"
              className="mt-1 h-9 w-full rounded border border-border bg-background px-3"
              aria-label="Authenticator name"
            />
          </label>
          <Button className="mt-3" busy={busy} onClick={() => void enroll()}>
            Enroll an authenticator…
          </Button>
        </>
      )}
      {error && (
        <p role="alert" className="mt-2 text-[13px] text-danger">
          {error}
        </p>
      )}
      <PresenceConfirm
        key={pending?.req.id ?? "none"}
        request={pending?.req ?? null}
        enrollment={pending?.kind === "enroll"}
        title={pending?.kind === "enroll" ? "Enroll on this computer" : "Confirm on this computer"}
        what={
          pending?.kind === "enroll"
            ? active.length > 0
              ? "Enrolling another authenticator needs the one-time code and a confirmation with an authenticator that's already enrolled."
              : "Enrolling needs the one-time code from this computer and Windows Hello."
            : "Revoking an authenticator needs a Windows Hello confirmation."
        }
        onConfirmed={handleConfirmed}
        onClose={() => setPending(null)}
      />
    </section>
  );
}
