// Machines not in the configuration, taken in from an import's read
// (addMachines), each with a layer of its own for what the shared parts and
// Talos's defaults do not give it. The change is shown before it is saved
// (planConfigImportResolution, then resolveConfigImport).

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { planConfigImportResolution, resolveConfigImport } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, ConfigImport, ConfigImportResolution, ConfigImportResolutionPlan, IntentLayer } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { plural } from "../lib/format";
import { targetWords } from "../lib/layers";
import { CodeLines } from "../ui/code";
import { useIntentLayers } from "../ui/intent";
import { Alert, Card } from "../ui/parts";

function wordsOf(e: unknown): string {
  return e instanceof ApiError ? e.message : failure(e);
}

/** One request's body and its key: the key is kept while the body stays, so a retry is the same request. */
function useKeyed() {
  const ref = useRef<{ body: string; key: string }>({ body: "", key: "" });
  return (body: ConfigImportResolution) => {
    const s = JSON.stringify(body);
    if (ref.current.body !== s) {
      ref.current = { body: s, key: crypto.randomUUID() };
    }
    return ref.current.key;
  };
}

function partWords(p: ConfigImportResolutionPlan["parts"][number], layers: IntentLayer[], name: (id: string) => string): string {
  if (p.machineId) {
    return `A new layer · ${name(p.machineId)}`;
  }
  if (!p.layerId) {
    return "Common";
  }
  const l = layers.find((x) => x.id === p.layerId);
  return l ? targetWords(l.target, name) : `Part ${p.layerId}`;
}

/** What a resolution changes, part by part, before it is saved. */
function Plan({ plan, layers, name }: { plan: ConfigImportResolutionPlan; layers: IntentLayer[]; name(id: string): string }) {
  return (
    <Card title={`What version ${plan.intentVersion + 1} changes`} actions={<span className="dim small">{plural(plan.parts.length, "part")}</span>}>
      {plan.parts.map((p, n) => (
        <div key={n} className="body">
          <h3 className="small">{partWords(p, layers, name)}</h3>
          {p.text ? <CodeLines text={p.text} label={partWords(p, layers, name)} kept /> : <p className="dim">Left with nothing: this patch is deleted.</p>}
        </div>
      ))}
    </Card>
  );
}

/**
 * Saves a resolution and goes back to the configuration. The plan of the
 * same body is shown first: "Show the change", then "Save as version N".
 */
function useResolve(c: Cluster, i: ConfigImport, back: string) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const keyOf = useKeyed();
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState("");
  const [plan, setPlan] = useState<{ body: string; plan: ConfigImportResolutionPlan } | undefined>(undefined);
  const show = async (body: ConfigImportResolution) => {
    setBusy(true);
    setOutcome("");
    try {
      setPlan({ body: JSON.stringify(body), plan: await planConfigImportResolution(c.id, i.id, body) });
    } catch (e) {
      setPlan(undefined);
      setOutcome(wordsOf(e));
    } finally {
      setBusy(false);
    }
  };
  const save = async (body: ConfigImportResolution) => {
    setBusy(true);
    setOutcome("");
    try {
      await resolveConfigImport(c.id, i.id, body, { headers: { "Idempotency-Key": keyOf(body) } });
      const prefix = `/api/v1alpha1/clusters/${c.id}/intent`;
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(prefix) });
      navigate(back);
    } catch (e) {
      setOutcome(wordsOf(e));
    } finally {
      setBusy(false);
    }
  };
  // A plan is shown only for the body it was made for.
  const planFor = (body: ConfigImportResolution) => (plan && plan.body === JSON.stringify(body) ? plan.plan : undefined);
  return { busy, outcome, show, save, planFor };
}

/** 6A: machines not in the configuration, taken in, each with its own layer. */
export function AddMachine({ c, i, into, machineIds, name, back }: { c: Cluster; i: ConfigImport; into: ClusterIntent; machineIds: string[]; name(id: string): string; back: string }) {
  const layers = useIntentLayers(c.id);
  const r = useResolve(c, i, back);
  const ids = machineIds.join(" ");
  const at = into.version;
  const body = useMemo<ConfigImportResolution | undefined>(() => (ids ? { intentVersion: at, addMachines: ids.split(" ") } : undefined), [at, ids]);
  const plan = useQuery({
    queryKey: ["resolution-plan", c.id, i.id, ids, at],
    queryFn: () => planConfigImportResolution(c.id, i.id, body as ConfigImportResolution),
    enabled: Boolean(body),
    retry: false,
    staleTime: Infinity,
  });
  const many = machineIds.length !== 1;
  const who = many ? plural(machineIds.length, "machine") : name(machineIds[0] ?? "");
  if (!machineIds.length) {
    return <Alert tone="info" title="No machine to import">The import could read none that is not in the configuration already.</Alert>;
  }

  // The plan itself says why a machine cannot be taken in.
  if (plan.isError) {
    return <Alert tone="err" title={`${who} cannot be imported`}>{wordsOf(plan.error)}</Alert>;
  }
  if (!plan.data || !body) {
    return <p className="note dim">Loading…</p>;
  }
  const own = plan.data.parts.find((p) => (p.machineId !== undefined && machineIds.includes(p.machineId)) || p.text !== "");
  return (
    <div className="cfg imp">
      <Card title={`Import ${who}`}>
        <div className="cbody">
          {own?.text ? (
            <p>{many ? "What the machines hold stays as it is: the values" : `What ${who} holds stays as it is: its values`}, where they differ from what the shared parts and Talos's defaults give {many ? "a machine, go to its" : "it, go to its"} own layer below.</p>
          ) : (
            <p>{many ? "The machines hold what the shared parts give them: nothing of their own is added." : `${who} holds what the shared parts give it: nothing of its own is added.`}</p>
          )}
          <p className="dim">{many ? "Nothing changes on a machine until an apply." : "The other machines do not change."} Version {plan.data.intentVersion + 1} then covers {who}, and Apply reaches {many ? "them" : "it"}.</p>
        </div>
      </Card>
      {own?.text && <Plan plan={plan.data} layers={layers.data?.items ?? []} name={name} />}
      {r.outcome && (
        <p className="note stale" role="alert">
          {r.outcome}
        </p>
      )}
      <div className="acts">
        <span className="sp" />
        <button type="button" className="btn primary" disabled={r.busy} onClick={() => void r.save(body)}>
          Save as version {plan.data.intentVersion + 1}
        </button>
      </div>
    </div>
  );
}
