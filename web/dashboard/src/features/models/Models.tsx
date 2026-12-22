import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Cpu, RefreshCw, ShieldCheck, X } from "lucide-react";
import { client, useCan } from "../../data/client";
import type { ModelEntry, ModelFact, ModelRegistry } from "../../data/model";
import { useUIStore } from "../../store";
import { Button, EmptyState, IconButton, InlineError, Skeleton, Toggle } from "../../ui/primitives";
import { cx } from "../../ui/util";
import { PageHeader } from "../library/PageHeader";
import { cleanRoles, factText, factWhy, move } from "./modelHelpers";
import { HardwareSection, LocalModelsSection } from "./LocalModels";

// Models (E5a stage 1): every configured model with what is known about it
// and how it is known (declared, probed, measured, or unknown, with a date),
// which models each kind of work uses, and strict offline.

const ROLE_HELP: Record<string, string> = {
  default: "Every run that names no other role.",
  code: "Runs working in a workspace folder.",
  research: "The research agent.",
  summarize: "Remembering facts from conversations.",
};

const why = (e: unknown) => (e as Error).message || "Something went wrong.";

export function Models() {
  const qc = useQueryClient();
  const toast = useUIStore((s) => s.toast);
  const canManage = useCan("system:manage");
  const q = useQuery({ queryKey: ["gubern", "models"], queryFn: () => client.modelRegistry() });
  const [busy, setBusy] = useState<"probe" | "offline" | "roles" | undefined>();
  const [evaluating, setEvaluating] = useState<string | undefined>();
  const put = (r: ModelRegistry) => qc.setQueryData(["gubern", "models"], r);

  if (q.isLoading) return <Skeleton className="m-6 h-64" />;
  if (q.error) return <InlineError message={why(q.error)} onRetry={() => void q.refetch()} />;
  const reg = q.data!;
  if (reg.configured === false) {
    // A server with no AI provider yet: say how to add one (M-8), rather
    // than an error to retry.
    return (
      <div className="h-full overflow-y-auto">
        <div className="mx-auto max-w-6xl space-y-8 px-5 py-8">
          <PageHeader title="Models" body="The models this server can use, what is known about each and how, and which ones each kind of work uses." />
          <EmptyState
            icon={<Cpu className="h-6 w-6" />}
            title="No AI provider is configured"
            body="Add one on the server with “gubern setup” (a cloud provider's key, or a local Ollama server). Its models then appear here."
          />
          <HardwareSection />
        </div>
      </div>
    );
  }
  const run = async (what: "probe" | "offline" | "roles", fn: () => Promise<ModelRegistry>, ok: string) => {
    setBusy(what);
    try {
      const r = await fn();
      put(r);
      toast({ text: r.probe_error ? `Probed ${r.probed ?? 0}; ${r.probe_error}` : ok, tone: r.probe_error ? "info" : "success" });
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setBusy(undefined);
    }
  };

  const evaluate = async (id: string) => {
    setEvaluating(id);
    try {
      const r = await client.evaluateModel(id);
      put(r);
      const ev = r.models.find((m) => m.id === id)?.evaluation;
      toast({ text: ev ? `${id}: ${ev.passed} of ${ev.total} tool-calling cases passed.` : `Evaluated ${id}.`, tone: ev && ev.passed === ev.total ? "success" : "info" });
    } catch (e) {
      toast({ text: why(e), tone: "error" });
    } finally {
      setEvaluating(undefined);
    }
  };

  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-6xl space-y-8 px-5 py-8">
        <PageHeader title="Models" body="The models this server can use, what is known about each and how, and which ones each kind of work uses." />

        <section aria-labelledby="m-offline" className="rounded-xl border border-border bg-surface p-4">
          <div className="flex items-start gap-3">
            <ShieldCheck className={cx("mt-0.5 h-5 w-5", reg.settings.offline ? "text-success" : "text-muted")} aria-hidden />
            <div className="min-w-0 flex-1">
              <h2 id="m-offline" className="text-[15px] font-semibold">
                Strict offline {reg.settings.offline ? "is on" : "is off"}
              </h2>
              <p className="mt-1 text-[13px] text-muted">
                When on, every model call goes to a model on this computer or its private network, or it is refused, both here and at the network level. Turning it off is
                allowed only for a person with admin rights, not from a phone.
              </p>
            </div>
            {canManage && (
              <Toggle
                label="Strict offline"
                checked={!!reg.settings.offline}
                disabled={busy === "offline"}
                onChange={(on) => void run("offline", () => client.setModelsOffline(on), on ? "Strict offline is on." : "Strict offline is off.")}
              />
            )}
          </div>
        </section>

        <section aria-labelledby="m-registry">
          <div className="mb-2 flex items-center gap-2">
            <h2 id="m-registry" className="flex-1 text-[15px] font-semibold">
              Registry
            </h2>
            {canManage && (
              <Button size="sm" busy={busy === "probe"} icon={<RefreshCw className="h-3.5 w-3.5" />} onClick={() => void run("probe", () => client.probeModels(), "Asked the local model servers.")}>
                Probe local models
              </Button>
            )}
          </div>
          {reg.models.length === 0 ? (
            <EmptyState icon={<Cpu className="h-9 w-9" />} title="No models configured" body="Add a provider with gubern setup." />
          ) : (
            <div className="overflow-x-auto rounded-xl border border-border">
              <table className="w-full text-left text-[13px]">
                <thead className="bg-surface-2 text-[12px] text-muted">
                  <tr>
                    {["Model", "Local", "Tools", "Agent-capable", "Vision", "Context", "Latency", "Calls", "Failures"].map((h) => (
                      <th key={h} className="px-3 py-2 font-medium">
                        {h}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {reg.models.map((m) => (
                    <Row key={m.id} m={m} evaluate={canManage ? evaluate : undefined} evaluating={evaluating} />
                  ))}
                </tbody>
              </table>
            </div>
          )}
          <p className="mt-2 text-[12px] text-muted">
            <Badge evidence="declared" /> from configuration or the provider adapter · <Badge evidence="probed" /> the model's own server said so ·{" "}
            <Badge evidence="measured" /> observed here · <Badge evidence="unknown" /> nobody has said; never assumed. Hover a value for its source and date.
          </p>
        </section>

        <LocalModelsSection />
        <HardwareSection />

        {/* Remounted when the saved roles change, so the draft starts from them. */}
        <Roles key={JSON.stringify(reg.settings.roles ?? {})} reg={reg} canManage={canManage} busy={busy === "roles"} onSave={(roles) => void run("roles", () => client.setModelRoles(roles), "Roles saved.")} />
      </div>
    </div>
  );
}

function Badge({ evidence }: { evidence: ModelFact["evidence"] }) {
  const tone = { declared: "bg-surface-2 text-muted", probed: "bg-primary/15 text-primary", measured: "bg-success/15 text-success", unknown: "bg-warning/10 text-warning" }[evidence];
  return <span className={cx("rounded px-1.5 py-px font-mono text-[10.5px]", tone)}>{evidence}</span>;
}

function Cell({ f, kind }: { f: ModelFact; kind: "bool" | "tokens" | "ms" | "count" }) {
  return (
    <td className="px-3 py-2" title={factWhy(f)}>
      <span className={cx(f.evidence === "unknown" && "text-muted")}>{factText(f, kind)}</span> <Badge evidence={f.evidence} />
    </td>
  );
}

function Row({ m, evaluate, evaluating }: { m: ModelEntry; evaluate?: (id: string) => void; evaluating?: string }) {
  const failed = m.evaluation?.cases.filter((c) => !c.passed) ?? [];
  return (
    <tr>
      <td className="px-3 py-2 font-mono text-[12.5px]">{m.id}</td>
      <Cell f={m.local} kind="bool" />
      <Cell f={m.tools} kind="bool" />
      <td className="px-3 py-2" title={[m.agent_capable ? factWhy(m.agent_capable) : "", ...failed.map((c) => `Failed: ${c.name} (${c.reason ?? "no reason"})`)].filter(Boolean).join("\n")}>
        <span className="flex items-center gap-2">
          <span>
            <span className={cx((m.agent_capable?.evidence ?? "unknown") === "unknown" && "text-muted")}>{m.agent_capable ? factText(m.agent_capable, "bool") : "unknown"}</span>{" "}
            <Badge evidence={m.agent_capable?.evidence ?? "unknown"} />
            {m.evaluation && (
              <span className="ml-1 text-[11.5px] text-muted">
                {m.evaluation.passed}/{m.evaluation.total}
              </span>
            )}
          </span>
          {evaluate && m.local.value === true && (
            <Button size="sm" busy={evaluating === m.id} disabled={evaluating !== undefined} title="Runs five tool-calling cases against this local model; no tool is executed" onClick={() => evaluate(m.id)}>
              Evaluate
            </Button>
          )}
        </span>
      </td>
      <Cell f={m.vision} kind="bool" />
      <Cell f={m.context_window} kind="tokens" />
      <Cell f={m.latency_ms} kind="ms" />
      <Cell f={m.calls} kind="count" />
      <Cell f={m.failures} kind="count" />
    </tr>
  );
}

function Roles({ reg, canManage, busy, onSave }: { reg: ModelRegistry; canManage: boolean; busy: boolean; onSave: (r: Record<string, string[]>) => void }) {
  const [draft, setDraft] = useState<Record<string, string[]>>(() => ({ ...(reg.settings.roles ?? {}) }));
  const ids = reg.models.map((m) => m.id);
  const set = (role: string, list: string[]) => setDraft((d) => ({ ...d, [role]: list }));
  const dirty = JSON.stringify(cleanRoles(draft)) !== JSON.stringify(cleanRoles(reg.settings.roles ?? {}));

  return (
    <section aria-labelledby="m-roles">
      <h2 id="m-roles" className="mb-1 text-[15px] font-semibold">
        Roles
      </h2>
      <p className="mb-3 text-[13px] text-muted">
        Which models each kind of work uses, in order. When one fails, the next one that can do the work is used; if none can, the run stops and says why. A role with no models uses
        the default role's, and with no roles at all the providers' configured order.
      </p>
      <ul className="divide-y divide-border rounded-xl border border-border bg-surface">
        {reg.roles.map((role) => {
          const list = draft[role] ?? [];
          const free = ids.filter((id) => !list.includes(id));
          return (
            <li key={role} className="space-y-2 px-4 py-3">
              <div className="flex items-baseline gap-2">
                <span className="font-medium">{role}</span>
                <span className="text-[12px] text-muted">{ROLE_HELP[role] ?? ""}</span>
              </div>
              {list.length === 0 ? (
                <p className="text-[12.5px] text-muted">{role === "default" ? "The providers' configured order." : "Same as default."}</p>
              ) : (
                <ol className="space-y-1">
                  {list.map((id, i) => (
                    <li key={id} className="flex items-center gap-2 font-mono text-[12.5px]">
                      <span className="w-5 text-right text-muted">{i + 1}.</span>
                      <span className={cx("min-w-0 flex-1 truncate", !ids.includes(id) && "text-warning")} title={ids.includes(id) ? id : "This model's provider isn't configured"}>
                        {id}
                      </span>
                      {canManage && (
                        <>
                          <IconButton label={`Move ${id} up`} onClick={() => set(role, move(list, i, -1))}>
                            <ArrowUp className="h-3.5 w-3.5" />
                          </IconButton>
                          <IconButton label={`Move ${id} down`} onClick={() => set(role, move(list, i, 1))}>
                            <ArrowDown className="h-3.5 w-3.5" />
                          </IconButton>
                          <IconButton label={`Remove ${id}`} onClick={() => set(role, list.filter((x) => x !== id))}>
                            <X className="h-3.5 w-3.5" />
                          </IconButton>
                        </>
                      )}
                    </li>
                  ))}
                </ol>
              )}
              {canManage && free.length > 0 && list.length < 8 && (
                <select
                  aria-label={`Add a model to ${role}`}
                  value=""
                  onChange={(e) => e.target.value && set(role, [...list, e.target.value])}
                  className="h-8 rounded-md border border-border bg-surface px-2 text-[12.5px]"
                >
                  <option value="">Add a model…</option>
                  {free.map((id) => (
                    <option key={id} value={id}>
                      {id}
                    </option>
                  ))}
                </select>
              )}
            </li>
          );
        })}
      </ul>
      {canManage && (
        <div className="mt-3 flex justify-end">
          <Button variant="primary" busy={busy} disabled={!dirty} onClick={() => onSave(cleanRoles(draft))}>
            Save roles
          </Button>
        </div>
      )}
    </section>
  );
}
