import { useState } from "react";
import { Check, Copy, Lock, LockOpen, Smartphone, Trash2 } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { client, useCan, useDevices, useRemoteAccess } from "../../data/client";
import type { DeviceInfo, DevicePairing, RemoteAccess } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, Dialog, EmptyState, IconButton, InlineError, RelTime, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { PageHeader } from "./PageHeader";

// Devices (R2): the phones paired with this server, how they reach it, and
// pairing a new one. Everything shown comes from the server: the TLS card
// repeats the listener and fingerprint GET /api/status reports, and says so
// plainly when there is no TLS listener (a phone off this machine can't pair).

export function Devices() {
  const { data, isLoading, error, refetch } = useDevices();
  const remote = useRemoteAccess();
  const canManage = useCan("devices:manage");
  const [pairing, setPairing] = useState(false);
  const [revoking, setRevoking] = useState<DeviceInfo | undefined>();
  const active = (data ?? []).filter((d) => !d.revokedAt);
  const revoked = (data ?? []).filter((d) => d.revokedAt);
  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-5xl px-5 py-8">
        <PageHeader
          title="Devices"
          body="Phones paired with this server. A paired phone can follow runs and decide approvals; it never manages Gubern."
          action={
            canManage ? (
              <Button variant="primary" icon={<Smartphone className="h-4 w-4" />} onClick={() => setPairing(true)}>
                Pair a phone
              </Button>
            ) : undefined
          }
        />
        <PairDialog open={pairing} onClose={() => setPairing(false)} remote={remote.data} />
        <RevokeDialog device={revoking} onClose={() => setRevoking(undefined)} />

        <div className="space-y-8">
          <RemoteCard remote={remote.data} loading={remote.isLoading} error={!!remote.error} />
          <section aria-labelledby="dev-list">
            <h2 id="dev-list" className="mb-2 text-[15px] font-semibold">
              Paired
            </h2>
            {error ? (
              <InlineError message="Couldn't load devices." onRetry={() => void refetch()} />
            ) : isLoading ? (
              <Skeleton className="h-32" />
            ) : !active.length ? (
              <EmptyState icon={<Smartphone className="h-9 w-9" />} title="No phones paired" body="Pair a phone to follow runs and approve actions from it." />
            ) : (
              <ul className="divide-y divide-border rounded-xl border border-border bg-surface">
                {active.map((d) => (
                  <li key={d.id} className="flex items-center gap-3 px-4 py-3">
                    <Smartphone className="h-4 w-4 shrink-0 text-muted" aria-hidden />
                    <div className="min-w-0 flex-1">
                      <p className="text-[14px] font-medium">{d.label || d.id}</p>
                      <p className="text-[12px] text-muted">
                        Paired <RelTime at={d.createdAt} />
                        {" · "}
                        {d.lastSeenAt ? (
                          <>
                            last seen <RelTime at={d.lastSeenAt} />
                          </>
                        ) : (
                          "not seen since pairing"
                        )}
                      </p>
                    </div>
                    {canManage && (
                      <IconButton label={`Revoke ${d.label || d.id}`} onClick={() => setRevoking(d)}>
                        <Trash2 className="h-4 w-4" />
                      </IconButton>
                    )}
                  </li>
                ))}
              </ul>
            )}
            {revoked.length > 0 && (
              <details className="mt-3 text-[13px] text-muted">
                <summary className="cursor-pointer">Revoked ({revoked.length})</summary>
                <ul className="mt-2 space-y-1">
                  {revoked.map((d) => (
                    <li key={d.id}>
                      {d.label || d.id} · revoked {d.revokedAt ? <RelTime at={d.revokedAt} /> : null}
                    </li>
                  ))}
                </ul>
              </details>
            )}
            <p className="mt-3 text-[12.5px] text-muted">
              To replace a phone's credential, revoke it and pair the phone again: only the phone itself can hold its new credential.
            </p>
          </section>
        </div>
      </div>
    </div>
  );
}

function RemoteCard({ remote, loading, error }: { remote?: RemoteAccess; loading: boolean; error: boolean }) {
  if (loading) return <Skeleton className="h-28" />;
  if (error || !remote) return <InlineError message="Couldn't read how devices reach this server." />;
  const on = !!remote.tls;
  return (
    <section aria-labelledby="dev-remote" className="rounded-xl border border-border bg-surface">
      <div className="flex items-start gap-3 px-5 py-4">
        {on ? <Lock className="mt-0.5 h-5 w-5 shrink-0 text-success" aria-hidden /> : <LockOpen className="mt-0.5 h-5 w-5 shrink-0 text-warning" aria-hidden />}
        <div className="min-w-0 space-y-1">
          <h2 id="dev-remote" className="text-[15px] font-semibold">
            {on ? "Phones connect over TLS" : "No TLS listener: phones on other devices can't connect"}
          </h2>
          <p className="text-[13px] text-muted">
            This machine: <span className="font-medium text-foreground">{remote.machineName || "unknown"}</span>
          </p>
          {on && remote.tls ? (
            <>
              <p className="text-[13px] text-muted">
                Listening on <code className="font-mono text-[12px]">{remote.tls.listens.join(", ")}</code>. Paired phones accept only this certificate:
              </p>
              <p className="break-all font-mono text-[12px] text-foreground" aria-label="Certificate fingerprint">
                {remote.tls.fingerprint}
              </p>
              {remote.tls.urls.length > 0 && (
                <div className="pt-1">
                  <p className="text-[13px] text-muted">Phones try these addresses in order, so they keep working away from this network:</p>
                  <ul className="mt-1 space-y-0.5">
                    {remote.tls.urls.map((u) => (
                      <li key={u} className="font-mono text-[12px] text-foreground">
                        {u}
                        {/^https:\/\/100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(u) || u.includes(".ts.net") ? <span className="ml-2 text-success">VPN (Tailscale)</span> : null}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {remote.tls.urls.length <= 1 && (
                <p className="text-[12px] text-muted">
                  Only one address: away from this network the phone can't connect. See docs/remote-access.md to add a VPN address (Tailscale or WireGuard).
                </p>
              )}
            </>
          ) : (
            <p className="text-[13px] text-muted">
              Plain HTTP is served on this machine only. Set <code className="font-mono text-[12px]">GUBERN_API_TLS_LISTEN</code> (for
              example <code className="font-mono text-[12px]">0.0.0.0:9443</code>) and restart Gubern to pair a phone.
            </p>
          )}
        </div>
      </div>
    </section>
  );
}

function PairDialog({ open, onClose, remote }: { open: boolean; onClose: () => void; remote?: RemoteAccess }) {
  const [label, setLabel] = useState("");
  const [result, setResult] = useState<DevicePairing | undefined>();
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const close = () => {
    setResult(undefined);
    setLabel("");
    setCopied(false);
    onClose();
    void qc.invalidateQueries({ queryKey: ["gubern", "devices"] });
  };
  const create = async () => {
    setBusy(true);
    try {
      setResult(await client.createDevicePairing(label.trim()));
    } catch (e) {
      toast({ text: e instanceof Error ? e.message : "Couldn't create a pairing link.", tone: "error" });
    } finally {
      setBusy(false);
    }
  };
  const copy = async () => {
    if (!result) return;
    try {
      await navigator.clipboard.writeText(result.link);
      setCopied(true);
    } catch {
      toast({ text: "Copy failed; select the link and copy it.", tone: "error" });
    }
  };
  return (
    <Dialog open={open} onClose={close} title="Pair a phone" className="max-w-lg">
      <div className="space-y-4 p-5">
        {!result ? (
          <>
            <p className="text-[13px] text-muted">
              You'll get a one-time link that's valid for 10 minutes. Open the Gubern app, choose <b>Pair</b>, and paste the link (or type its
              code).
            </p>
            {!remote?.tls && (
              <p role="alert" className="rounded-lg border border-warning/40 p-3 text-[13px] text-warning">
                This server has no TLS listener, so a phone on another device can't use the link.
              </p>
            )}
            <label className="block text-[13px]">
              <span className="mb-1 block text-muted">Name for this phone (optional)</span>
              <input
                value={label}
                onChange={(e) => setLabel(e.target.value)}
                placeholder="e.g. My phone"
                className="h-9 w-full rounded border border-border bg-surface-2 px-3 text-sm outline-none focus:border-primary/60"
              />
            </label>
            <div className="flex justify-end gap-2">
              <Button onClick={close}>Cancel</Button>
              <Button variant="primary" onClick={() => void create()} disabled={busy}>
                Create link
              </Button>
            </div>
          </>
        ) : (
          <>
            {result.warning && (
              <p role="alert" className="rounded-lg border border-warning/40 p-3 text-[13px] text-warning">
                {result.warning}
              </p>
            )}
            <div className="space-y-1">
              <p className="text-[13px] text-muted">Pairing link</p>
              <p className="break-all rounded-lg border border-border bg-surface-2 p-3 font-mono text-[12px]" aria-label="Pairing link">
                {result.link}
              </p>
            </div>
            <dl className="grid grid-cols-[auto,1fr] gap-x-4 gap-y-1 text-[13px]">
              <dt className="text-muted">Code</dt>
              <dd className="font-mono">{result.code}</dd>
              <dt className="text-muted">Server</dt>
              <dd className="break-all font-mono text-[12px]">{result.serverUrl}</dd>
              <dt className="text-muted">Certificate</dt>
              <dd className={cx("break-all font-mono text-[12px]", !result.fingerprint && "text-warning")}>
                {result.fingerprint ?? "none: the phone can't pin this server"}
              </dd>
              <dt className="text-muted">Expires</dt>
              <dd>
                <RelTime at={result.expiresAt} />
              </dd>
            </dl>
            <div className="flex justify-end gap-2">
              <Button icon={copied ? <Check className="h-4 w-4" /> : <Copy className="h-4 w-4" />} onClick={() => void copy()}>
                {copied ? "Copied" : "Copy link"}
              </Button>
              <Button variant="primary" onClick={close}>
                Done
              </Button>
            </div>
          </>
        )}
      </div>
    </Dialog>
  );
}

function RevokeDialog({ device, onClose }: { device?: DeviceInfo; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const revoke = async () => {
    if (!device) return;
    setBusy(true);
    try {
      await client.revokeDevice(device.id);
      await qc.invalidateQueries({ queryKey: ["gubern", "devices"] });
      toast({ text: `Revoked ${device.label || device.id}. Other devices keep working.`, tone: "success" });
      onClose();
    } catch (e) {
      toast({ text: e instanceof Error ? e.message : "Couldn't revoke the device.", tone: "error" });
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog open={!!device} onClose={onClose} title={`Revoke ${device?.label || device?.id || ""}?`} className="max-w-md">
      <div className="space-y-4 p-5">
        <p className="text-[13px] text-muted">
          The phone's credential stops working on its next request. Its pending decisions are not made for it. Pair it again to use it.
        </p>
        <div className="flex justify-end gap-2">
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="danger" onClick={() => void revoke()} disabled={busy}>
            Revoke
          </Button>
        </div>
      </div>
    </Dialog>
  );
}
