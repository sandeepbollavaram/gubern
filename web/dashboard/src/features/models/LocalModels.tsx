import { useState } from "react";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Download, HardDrive, Trash2 } from "lucide-react";
import { client, useCan } from "../../data/client";
import type { ModelFact } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, IconButton, InlineError, Skeleton } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { factWhy } from "./modelHelpers";

// Local models (E5a stage 2): the local model server's models; pulling and
// removing always ask for an approval. This computer: measured numbers and
// estimated sizes that fit (G-MOD-4).

const gb = (n: number) => `${(n / 1e9).toFixed(1)} GB`;
const why = (e: unknown) => (e as Error).message || "Something went wrong.";

export function LocalModelsSection() {
  const toast = useUIStore((s) => s.toast);
  const navigate = useNavigate();
  const canManage = useCan("system:manage");
  const q = useQuery({ queryKey: ["gubern", "models-local"], queryFn: () => client.localModels(), retry: false });
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const ask = async (model: string, remove: boolean) => {
    setBusy(true);
    try {
      const { approvalId } = await client.requestLocalModel(model, remove);
      toast({ text: remove ? `Removing ${model} asks for approval.` : `Downloading ${model} asks for approval.`, tone: "info" });
      navigate(`/inbox?approval=${encodeURIComponent(approvalId)}`);
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setBusy(false);
    }
  };
  return (
    <section aria-labelledby="m-local">
      <h2 id="m-local" className="mb-1 text-[15px] font-semibold">
        Local models
      </h2>
      <p className="mb-3 text-[13px] text-muted">
        Models on this computer's model server{q.data?.server ? ` (${q.data.server})` : ""}. Downloading or removing one always asks for an approval first.
      </p>
      {q.isLoading ? (
        <Skeleton className="h-20" />
      ) : q.error ? (
        <InlineError message={why(q.error)} onRetry={() => void q.refetch()} />
      ) : q.data?.note ? (
        <p className="text-[13px] text-muted">{q.data.note}</p>
      ) : (
        <ul className="divide-y divide-border rounded-xl border border-border bg-surface">
          {(q.data?.models ?? []).map((m) => (
            <li key={m.name} className="flex items-center gap-3 px-4 py-2 text-[13px]">
              <span className="min-w-0 flex-1 truncate font-mono">{m.name}</span>
              <span className="text-muted">{gb(m.size_bytes)}</span>
              {canManage && (
                <IconButton label={`Remove ${m.name}`} onClick={() => void ask(m.name, true)}>
                  <Trash2 className="h-4 w-4" />
                </IconButton>
              )}
            </li>
          ))}
          {(q.data?.models ?? []).length === 0 && <li className="px-4 py-3 text-[13px] text-muted">No local models yet.</li>}
        </ul>
      )}
      {canManage && !q.data?.note && (
        <form
          className="mt-3 flex gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            if (name.trim()) void ask(name.trim(), false);
          }}
        >
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="Model to download, e.g. qwen2.5-coder:7b"
            aria-label="Model to download"
            className="h-8 min-w-0 flex-1 rounded-md border border-border bg-surface px-2 font-mono text-[12.5px] outline-none focus:border-primary"
          />
          <Button size="sm" type="submit" busy={busy} disabled={!name.trim()} icon={<Download className="h-3.5 w-3.5" />}>
            Download (asks first)
          </Button>
        </form>
      )}
    </section>
  );
}

function Fact({ label, f, show }: { label: string; f: ModelFact; show: (v: unknown) => string }) {
  return (
    <div title={factWhy(f)}>
      <dt className="text-[12px] text-muted">{label}</dt>
      <dd className={cx("text-[13px]", f.evidence === "unknown" && "text-muted")}>
        {f.evidence === "unknown" ? "unknown" : show(f.value)} <span className="text-[11px] text-muted">({f.evidence})</span>
      </dd>
    </div>
  );
}

export function HardwareSection() {
  const q = useQuery({ queryKey: ["gubern", "hardware"], queryFn: () => client.hardware() });
  if (q.isLoading) return <Skeleton className="h-24" />;
  if (q.error || !q.data) return null;
  const h = q.data;
  return (
    <section aria-labelledby="m-hw" className="rounded-xl border border-border bg-surface p-4">
      <h2 id="m-hw" className="mb-3 flex items-center gap-2 text-[15px] font-semibold">
        <HardDrive className="h-4 w-4 text-muted" aria-hidden /> This computer
      </h2>
      <dl className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-6">
        <Fact label="System" f={h.os} show={(v) => `${v} / ${h.arch.value}`} />
        <Fact label="CPUs" f={h.cpus} show={String} />
        <Fact label="Memory" f={h.memory_total_bytes} show={(v) => gb(Number(v))} />
        <Fact label="Free memory" f={h.memory_free_bytes} show={(v) => gb(Number(v))} />
        <Fact label="GPU" f={h.gpu} show={String} />
      </dl>
      <p className="mt-4 text-[12.5px] text-muted">Model sizes that should fit (estimate: {h.fits_rule}).</p>
      <ul className="mt-2 flex flex-wrap gap-2">
        {h.fits.map((f) => (
          <li key={f.params} className={cx("rounded px-2 py-1 font-mono text-[12px]", f.fits ? "bg-success/15 text-success" : "bg-surface-2 text-muted")} title={`needs about ${f.needs_gb.toFixed(1)} GB (estimate)`}>
            {f.params} {f.fits ? "fits" : "too big"}
          </li>
        ))}
      </ul>
    </section>
  );
}
