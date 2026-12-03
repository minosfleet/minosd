// Import from the cluster (variant A of the import mock-up): the hub's
// proposal for the intent's first version, made from the agent's last report
// of the cluster's settings (the fields the manage mode may change), as ready
// text by part. The base and the role layers start ticked, each machine's own
// patch unticked; Save creates the intent with the ticked base
// (createClusterIntent), then each ticked layer (createIntentLayer), each
// save one version more. A save that fails part way keeps the page as it
// was: the proposal read first stays on screen (the hub now answers 409 for
// a cluster that has an intent), with how many parts were saved, and Save
// again sends the same requests with the same Idempotency-Keys, so the parts
// saved before are answered as they were. Fields the hub holds only as
// digests, the kubelet's image and parts it could not make are listed below.

import "../styles/config.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Link, useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { createClusterIntent, createIntentLayer, getGetIntentImportProposalQueryOptions, getListClusterIntentVersionsQueryOptions, listMachines } from "../api/gen/minosd";
import type { Cluster, IntentImportLeftOut, IntentImportPart, IntentImportProposal, IntentImportRefusedPart, IntentLayerTarget, Machine } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { ago, count, plural } from "../lib/format";
import { useNow } from "../lib/useNow";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { CodeLines } from "../ui/code";
import { PageHead } from "../ui/head";
import { Alert, Card } from "../ui/parts";

/** The most layers an intent holds. */
export const MAX_LAYERS = 100;

/** The most machines a cluster's view holds: their names are read up to it. */
const MAX_MACHINES = 256;

export default function ClusterIntentImport() {
  return <ClusterFrame>{(c) => <Import c={c} />}</ClusterFrame>;
}

/** The cluster's machines, page by page up to the most a view holds, for their names. */
async function machinesOf(clusterId: string): Promise<Machine[]> {
  const out: Machine[] = [];
  let cursor: string | undefined;
  do {
    const page = await listMachines({ clusterId: [clusterId], pageSize: 200, ...(cursor ? { cursor } : {}) });
    out.push(...page.items);
    cursor = page.nextCursor;
  } while (cursor && out.length < MAX_MACHINES);
  return out;
}

function Import({ c }: { c: Cluster }) {
  const me = useQuery(meQuery());
  const operator = canOperate(me.data, c.id);
  const proposal = useQuery({ ...getGetIntentImportProposalQueryOptions(c.id), enabled: operator, retry: false, staleTime: Infinity });
  const machines = useQuery({ queryKey: ["import-machines", c.id], queryFn: () => machinesOf(c.id), enabled: operator });
  const versions = useQuery({ ...getListClusterIntentVersionsQueryOptions(c.id, { pageSize: 1 }), enabled: operator });
  // The proposal read first is kept: a later read of it (after a save that
  // made the intent) answers 409, and the page goes on showing what it saves.
  const [kept, setKept] = useState<IntentImportProposal | undefined>(undefined);
  if (proposal.data && !kept) {
    setKept(proposal.data);
  }
  const back = `/clusters/${c.id}/intent`;
  let body;
  if (me.data && !operator) {
    body = <Alert tone="info" title="Only operators import">The proposal holds the cluster's values in clear.</Alert>;
  } else if (kept && (machines.data || machines.isError) && (versions.data || versions.isError)) {
    const names = new Map((machines.data ?? []).map((m) => [m.id, m.hostname]));
    const next = (versions.data?.items[0]?.version ?? 0) + 1;
    body = <Proposal c={c} p={kept} next={next} name={(id) => names.get(id) ?? id} back={back} />;
  } else if (proposal.isError && !kept) {
    const e = proposal.error;
    body = (
      <Alert tone={e instanceof ApiError && e.status === 409 ? "info" : "err"} title="No proposal" action={<Link className="btn" to={back}>Back</Link>}>
        <p>{e instanceof ApiError && e.status === 409 ? e.message : failure(e)}</p>
      </Alert>
    );
  } else {
    body = <p className="note dim">Loading…</p>;
  }
  return (
    <>
      <PageHead title="Import from the cluster" trail={[{ label: "Base and layers", to: back }, { label: "Import from the cluster" }]} />
      {body}
    </>
  );
}

/** A part's name and what it reaches, in words. */
function partName(p: { target?: IntentLayerTarget }, name: (id: string) => string): string {
  if (!p.target) {
    return "Base";
  }
  if (p.target.kind === "role") {
    return p.target.role === "controlplane" ? "Role: control planes" : "Role: workers";
  }
  return p.target.kind === "machine" ? `One machine: ${name(p.target.machineId)}` : "Labels";
}

function reach(p: IntentImportPart): string {
  return `${p.target ? plural(p.machines, "machine") : "every machine"} · ${plural(p.paths, "path")}`;
}

const reasonWords: Record<IntentImportLeftOut["reason"], string> = {
  digest: "held only as a digest",
  image: "the kubelet's image, owned by upgrades",
};

function refusedWords(r: IntentImportRefusedPart): string {
  return r.reason === "notWritten"
    ? "not made: a value at a path and another under it"
    : `refused as a save would refuse it (${r.refused.map((x) => x.path ?? `line ${x.line}`).join(", ")})`;
}

/** The query keys of the cluster's intent, the proposal left out: it is kept as read. */
function intentReads(clusterId: string) {
  const prefix = `/api/v1alpha1/clusters/${clusterId}/intent`;
  return (q: { queryKey: readonly unknown[] }) => {
    const key = String(q.queryKey[0]);
    return key.startsWith(prefix) && !key.startsWith(`${prefix}/import-proposal`);
  };
}

function Proposal({ c, p, next, name, back }: { c: Cluster; p: IntentImportProposal; next: number; name(id: string): string; back: string }) {
  const now = useNow();
  const navigate = useNavigate();
  const client = useQueryClient();
  // The base and the role layers start ticked; one machine's own patch does not.
  const [ticked, setTicked] = useState<boolean[]>(() => p.parts.map((x) => !x.target || x.target.kind !== "machine"));
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState("");
  // The version the first save takes, held from the first try: a retry
  // replays the parts saved before, which keep their versions.
  const [first] = useState(next);
  const keys = useRef(new Map<string, string>());
  const keyOf = (what: string) => {
    let k = keys.current.get(what);
    if (!k) {
      k = crypto.randomUUID();
      keys.current.set(what, k);
    }
    return k;
  };
  const chosen = p.parts.filter((_, i) => ticked[i]);
  const versions = chosen.length;
  const layers = chosen.filter((x) => x.target).length;
  const tooMany = layers > MAX_LAYERS;
  const label = versions > 1 ? `Save as versions ${first}–${first + versions - 1}` : `Save as version ${first}`;

  const save = async () => {
    if (busy || versions === 0 || tooMany) {
      return;
    }
    setBusy(true);
    setOutcome("");
    let saved = 0;
    try {
      for (const part of chosen) {
        if (!part.target) {
          await createClusterIntent(c.id, { patches: part.patches }, { headers: { "Idempotency-Key": keyOf(`base:${part.patches}`) } });
        } else {
          const body = { target: part.target, patches: part.patches };
          await createIntentLayer(c.id, body, { headers: { "Idempotency-Key": keyOf(JSON.stringify(body)) } });
        }
        saved++;
      }
      await client.invalidateQueries({ predicate: intentReads(c.id) });
      navigate(back);
    } catch (e) {
      setOutcome(saved > 0 ? `${count(saved)} of ${count(versions)} saved, then ${failure(e)}: the rest is not saved. Save again to go on.` : `Not saved: ${failure(e)}.`);
      await client.invalidateQueries({ predicate: intentReads(c.id) });
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="cfg imp">
      <div className="imp-bar">
        <span className="dim">
          From {plural(p.machines, "machine")} read {ago(p.observedAt, now)} ago · {plural(p.controlPlanes, "control plane")}, {plural(p.workers, "worker")} · images left out
        </span>
        <span className="sp" />
        <Link className="btn" to={back}>
          Cancel
        </Link>
        <button type="button" className="btn primary" disabled={busy || versions === 0 || tooMany} onClick={() => void save()}>
          {label}
        </button>
      </div>
      {outcome && (
        <p className="note stale" role="alert">
          {outcome}
        </p>
      )}
      {tooMany && (
        <p className="note stale" role="alert">
          An intent holds at most {MAX_LAYERS} layers: untick {count(layers - MAX_LAYERS)}.
        </p>
      )}
      {p.layersNotProposed > 0 && (
        <p className="note">
          Not proposed: the own patches of {plural(p.layersNotProposed, "machine")}; an intent holds at most {MAX_LAYERS} layers.
        </p>
      )}
      {p.parts.length === 0 && <p className="note">The report holds no value in clear to import.</p>}
      {p.parts.map((part, i) => {
        const title = partName(part, name);
        return (
          <Card
            key={i}
            className="imp-part"
            title={
              <label>
                <input type="checkbox" checked={ticked[i] ?? false} disabled={busy} onChange={() => setTicked((t) => t.map((v, j) => (j === i ? !v : v)))} /> {title}
              </label>
            }
            actions={<span className="dim small">{reach(part)}</span>}
          >
            <CodeLines text={part.patches} label={title} />
          </Card>
        );
      })}
      <LeftOut p={p} name={name} />
    </div>
  );
}

function LeftOut({ p, name }: { p: IntentImportProposal; name(id: string): string }) {
  if (p.leftOut.length === 0 && p.refusedParts.length === 0) {
    return null;
  }
  return (
    <Card title="Set on the cluster, not imported">
      <p className="note">Only fields the manage mode may change are listed. Keep them with talosctl; minosd shows them as not managed.</p>
      <ul className="imp-left" data-row>
        {p.leftOut.map((l) => (
          <li key={`${l.document} ${l.path}`}>
            <code>{l.document === "v1alpha1" ? l.path : `${l.document} ${l.path}`}</code> on {plural(l.machines, "machine")}: {reasonWords[l.reason] ?? l.reason}
          </li>
        ))}
        {p.refusedParts.map((r, i) => (
          <li key={`refused-${i}`}>
            {partName(r, name)}: {refusedWords(r)}
          </li>
        ))}
      </ul>
    </Card>
  );
}
