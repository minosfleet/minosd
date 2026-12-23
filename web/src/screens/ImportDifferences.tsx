// What an import of a cluster in the whole form shows: how the machines
// differ from the intent's current version (getConfigImportDifferences),
// with a choice per difference, and the machines the version does not
// cover. "Cluster → text" takes the machines' value into the intent
// (resolveConfigImport); "Hub" changes nothing, and the next apply puts the
// hub's value back. A machine not in the configuration is taken in with
// its own layer (addMachines). Every change is shown before it is saved
// (planConfigImportResolution).

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { getGetConfigImportDifferencesQueryOptions, planConfigImportResolution, resolveConfigImport } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, ConfigImport, ConfigImportDifference, ConfigImportResolution, ConfigImportResolutionPlan, IntentLayer } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { ago, count, plural } from "../lib/format";
import { targetWords } from "../lib/layers";
import { useNow } from "../lib/useNow";
import { CodeLines } from "../ui/code";
import { useIntentLayers } from "../ui/intent";
import { Alert, Card } from "../ui/parts";

const stateWords: Record<string, string> = {
  differs: "differs",
  absent: "not on the cluster",
  extra: "only on the cluster",
};

function wordsOf(e: unknown): string {
  return e instanceof ApiError ? e.message : failure(e);
}

/**
 * The machines of a difference, said short: "all N" when they are every
 * machine the version covers, else their names.
 */
function machinesWords(d: ConfigImportDifference, covered: number, name: (id: string) => string): string {
  if (covered > 1 && d.machines.length === covered) {
    return `all ${count(covered)}`;
  }
  const names = d.machines.map((m) => name(m.machineId));
  return names.length > 3 ? `${names.slice(0, 3).join(", ")} and ${count(names.length - 3)} more` : names.join(", ");
}

/**
 * What a choice is kept under: the difference itself, not its row. The
 * agents compare while the page is open, and a new difference moves the
 * rows; one that is of other machines by now is chosen again.
 */
function keyOfDifference(d: ConfigImportDifference): string {
  return JSON.stringify([d.document, d.path, d.machines.map((m) => m.machineId)]);
}

/** The oldest time the comparisons have seen the difference since, if any machine says one. */
function sinceOf(d: ConfigImportDifference): string | undefined {
  let out: string | undefined;
  for (const m of d.machines) {
    if (m.since && (!out || Date.parse(m.since) < Date.parse(out))) {
      out = m.since;
    }
  }
  return out;
}

function Value({ v, at }: { v: string | undefined; at?: string | undefined }) {
  if (v === undefined) {
    return <span className="dim">—</span>;
  }
  return (
    <>
      {at && <span className="dim small">at {at}: </span>}
      <pre className="mono dv">{v.replace(/\n$/, "")}</pre>
    </>
  );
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

export function Differences({
  c,
  i,
  intent,
  name,
  back,
  onWhole,
  onAdd,
}: {
  c: Cluster;
  i: ConfigImport;
  intent: ClusterIntent;
  name(id: string): string;
  back: string;
  onWhole(): void;
  onAdd(id: string): void;
}) {
  const now = useNow();
  const q = useQuery({ ...getGetConfigImportDifferencesQueryOptions(c.id, i.id), retry: false, staleTime: Infinity });
  const layers = useIntentLayers(c.id);
  const [taken, setTaken] = useState<ReadonlySet<string>>(new Set());
  const r = useResolve(c, i, back);
  const d = q.data;
  const body = useMemo<ConfigImportResolution>(
    () => ({
      intentVersion: d?.intentVersion ?? intent.version,
      take: (d?.differences ?? [])
        .filter((x) => taken.has(keyOfDifference(x)))
        .map((x) => ({ document: x.document, path: x.path, machineIds: x.machines.map((m) => m.machineId) })),
    }),
    [d, taken, intent.version],
  );

  if (q.isError) {
    return <Alert tone="err" title="The differences cannot be read">{wordsOf(q.error)}</Alert>;
  }
  if (!d) {
    return <p className="note dim">Loading…</p>;
  }
  const covered = intent.machineIds?.length ?? 0;
  const next = d.intentVersion + 1;
  const plan = r.planFor(body);
  const takes = body.take?.length ?? 0;
  const set = (k: string, take: boolean) =>
    setTaken((cur) => {
      const out = new Set(cur);
      if (take) {
        out.add(k);
      } else {
        out.delete(k);
      }
      return out;
    });
  const total = d.differences.length + d.leftOut;
  // Machines of the configuration the comparison says nothing about yet:
  // with them waited for, "no difference" is not "they match".
  const waiting = d.notCompared.length + d.notRead.length;

  return (
    <div className="cfg imp">
      <div className="imp-bar">
        <span className="dim">
          Read {ago(d.readAt, now)} ago against version {d.intentVersion} · nothing is saved until you save
        </span>
        <span className="sp" />
        <button type="button" className="btn" disabled={r.busy} onClick={onWhole}>
          Import the whole cluster again…
        </button>
      </div>
      {total === 0 && waiting > 0 ? (
        <Alert tone="info" title={`Not compared with version ${d.intentVersion} yet: ${plural(waiting, "machine")}.`}>
          <p>No difference is known so far. The machines still waited for are listed below; read again once their agent has compared them.</p>
        </Alert>
      ) : total === 0 ? (
        <Alert tone="ok" title={`The machines compared match version ${d.intentVersion}.`} />
      ) : (
        <Alert tone="warn" title={`${plural(total, "difference")} from version ${d.intentVersion}. Choose for each, then save as version ${next}.`}>
          <p>"Cluster → text" takes the machines' value into the layer that set it, or into each machine's own layer. "Hub" keeps the text: the next Apply puts its value back.</p>
        </Alert>
      )}
      {d.differences.length > 0 && (
        <Card title="Differences" actions={<span className="dim small">{count(takes)} taken</span>}>
          <table className="t diffs" aria-label="Differences">
            <thead>
              <tr>
                <th>Machines</th>
                <th>Path</th>
                <th>In the hub (v{d.intentVersion})</th>
                <th>On the cluster</th>
                <th className="w-n">Since</th>
                <th>Keep</th>
              </tr>
            </thead>
            <tbody>
              {d.differences.map((x) => {
                const k = keyOfDifference(x);
                const since = sinceOf(x);
                const where = `${x.document} ${x.path || "(the whole document)"}`;
                return (
                  <tr key={k}>
                    <td data-row>{machinesWords(x, covered, name)}</td>
                    <td>
                      <span className="mono" data-row>
                        {x.document}
                        {x.path ? ` ${x.path}` : ""}
                      </span>
                      <span className="dim sub">{x.path ? stateWords[x.state] ?? x.state : `the whole document, ${stateWords[x.state] ?? x.state}`}</span>
                    </td>
                    {x.valuesLeftOut ? (
                      <td colSpan={2} className="dim">
                        Too long to show here: the preview of a machine shows it.
                      </td>
                    ) : (
                      <>
                        <td>
                          <Value v={x.hub} />
                        </td>
                        <td>
                          <Value v={x.cluster} at={x.clusterAt} />
                        </td>
                      </>
                    )}
                    <td className="dim" data-row>
                      {since ? `${ago(since, now)} ago` : "—"}
                    </td>
                    <td>
                      <div className="seg2" role="radiogroup" aria-label={`Keep for ${where}`}>
                        <label>
                          <input type="radio" name={`keep-${k}`} checked={taken.has(k)} onChange={() => set(k, true)} />
                          Cluster → text
                        </label>
                        <label>
                          <input type="radio" name={`keep-${k}`} checked={!taken.has(k)} onChange={() => set(k, false)} />
                          Hub
                        </label>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          {d.leftOut > 0 && <p className="body fhint">{plural(d.leftOut, "more difference")} not listed: save these, then compare again.</p>}
        </Card>
      )}
      {(d.notCovered.length > 0 || d.notRead.length > 0 || d.notCompared.length > 0) && (
        <Card title="Not in this table">
          <ul className="imp-left" data-row>
            {d.notCovered.map((m) => (
              <li key={`c${m}`}>
                {name(m)}: not in the configuration, Apply leaves it.{" "}
                <button type="button" className="lnk" onClick={() => onAdd(m)}>
                  Import {name(m)}…
                </button>
              </li>
            ))}
            {d.notRead.map((m) => (
              <li key={`r${m}`}>{name(m)}: not read</li>
            ))}
            {d.notCompared.map((m) => (
              <li key={`n${m}`}>{name(m)}: not compared with this version yet</li>
            ))}
          </ul>
        </Card>
      )}
      {r.outcome && (
        <p className="note stale" role="alert">
          {r.outcome}
        </p>
      )}
      {plan && <Plan plan={plan} layers={layers.data?.items ?? []} name={name} />}
      {d.differences.length > 0 && (
        <div className="acts">
          <span className="sp" />
          {plan ? (
            <button type="button" className="btn primary" disabled={r.busy} onClick={() => void r.save(body)}>
              Save as version {next}
            </button>
          ) : (
            <button type="button" className="btn primary" disabled={r.busy || takes === 0} onClick={() => void r.show(body)}>
              Show the change
            </button>
          )}
        </div>
      )}
      {takes === 0 && d.differences.length > 0 && <p className="fhint">Keeping the hub's value everywhere changes nothing: there is nothing to save.</p>}
    </div>
  );
}

/** 6A: machines not in the configuration, taken in, each with its own layer. */
export function AddMachine({ c, i, into, machineIds, name, back }: { c: Cluster; i: ConfigImport; into: ClusterIntent; machineIds: string[]; name(id: string): string; back: string }) {
  const layers = useIntentLayers(c.id);
  // Settings have no comparison with a read: the plan itself says why a machine cannot be taken in.
  const settings = into.form === "settings";
  const diffs = useQuery({ ...getGetConfigImportDifferencesQueryOptions(c.id, i.id), enabled: !settings, retry: false, staleTime: Infinity });
  const r = useResolve(c, i, back);
  const ids = machineIds.join(" ");
  const at = settings ? into.version : diffs.data?.intentVersion;
  const body = useMemo<ConfigImportResolution | undefined>(() => (at !== undefined && ids ? { intentVersion: at, addMachines: ids.split(" ") } : undefined), [at, ids]);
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

  if (diffs.isError || plan.isError) {
    return <Alert tone="err" title={`${who} cannot be imported`}>{wordsOf(diffs.error ?? plan.error)}</Alert>;
  }
  const [one = ""] = machineIds;
  if (diffs.data && !many && !diffs.data.notCovered.includes(one)) {
    return <Alert tone="info" title={`${who} is not one to import`}>{diffs.data.notRead.includes(one) ? "The import could not read it." : "It is in the configuration already, or not in this read."}</Alert>;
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
            <p>{many ? "What the machines hold stays as it is: the values" : `What ${who} holds stays as it is: its values`}, where they differ from what the shared parts{settings ? " and Talos's defaults" : ""} give {many ? "a machine, go to its" : "it, go to its"} own layer below.</p>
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
