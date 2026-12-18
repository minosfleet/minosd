// Import from the cluster: the hub's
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
// digests, the kubelet's image, the kinds of documents import does not read
// (a registry mirror, for one) and parts it could not make are listed below.

import "../styles/config.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Link, useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { createClusterIntent, createIntentLayer, getGetIntentImportProposalQueryKey, getGetIntentImportProposalQueryOptions, getListClusterIntentVersionsQueryOptions, listMachines } from "../api/gen/minosd";
import type { Cluster, IntentImportLeftOut, IntentImportPart, IntentImportProposal, IntentImportRefusedPart, IntentLayerTarget, Machine } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { ago, count, plural } from "../lib/format";
import { useNow } from "../lib/useNow";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { CodeLines } from "../ui/code";
import { PageHead } from "../ui/head";
import { Alert, Card } from "../ui/parts";
import { targetWords } from "../lib/layers";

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
  // Read afresh by each opening of the page (never served from the cache of
  // an earlier one), and only on that: a later read answers 409 once this
  // page has saved, and the page goes on showing what it saves.
  const proposal = useQuery({ ...getGetIntentImportProposalQueryOptions(c.id), enabled: operator, retry: false, staleTime: Infinity, gcTime: 0, refetchOnMount: "always" });
  const machines = useQuery({ queryKey: ["import-machines", c.id], queryFn: () => machinesOf(c.id), enabled: operator });
  const versions = useQuery({ ...getListClusterIntentVersionsQueryOptions(c.id, { pageSize: 1 }), enabled: operator });
  // The proposal of this opening's own read, and once shown the page stays
  // shown: a read of the machines or the versions going back to pending (a
  // refresh after a save, a live event) never takes it down, with its ticks,
  // its message and the keys of its saves.
  const [kept, setKept] = useState<IntentImportProposal | undefined>(undefined);
  if (proposal.data && proposal.isFetchedAfterMount && !kept) {
    setKept(proposal.data);
  }
  const [shown, setShown] = useState<{ next?: number } | undefined>(undefined);
  const settled = (machines.data || machines.isError) && (versions.data || versions.isError);
  if (kept && settled && !shown) {
    setShown({ next: versions.data ? (versions.data.items[0]?.version ?? 0) + 1 : undefined });
  }
  // Whether this page has sent a save: a 409 before that is no proposal.
  const [started, setStarted] = useState(false);
  const back = `/clusters/${c.id}/intent`;
  let body;
  if (me.data && !operator) {
    body = <Alert tone="info" title="Only operators import">The proposal holds the cluster's values in clear.</Alert>;
  } else if (proposal.isError && (!kept || !started)) {
    const e = proposal.error;
    body = (
      <Alert tone={e instanceof ApiError && e.status === 409 ? "info" : "err"} title="No proposal" action={<Link className="btn" to={back}>Back</Link>}>
        <p>{e instanceof ApiError && e.status === 409 ? e.message : failure(e)}</p>
      </Alert>
    );
  } else if (kept && shown) {
    const names = new Map((machines.data ?? []).map((m) => [m.id, m.hostname]));
    body = <Proposal c={c} p={kept} next={shown.next} name={(id) => names.get(id) ?? id} back={back} onStart={() => setStarted(true)} />;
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
    return "Common";
  }
  if (p.target.kind === "role") {
    return p.target.role === "controlplane" ? "Role: control planes" : "Role: workers";
  }
  return p.target.kind === "machine" ? `One machine: ${name(p.target.machineId)}` : p.target.kind === "labels" ? "Labels" : targetWords(p.target, name);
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

/** What the hub said of a failed save: its detail and the refused paths, or that it did not answer. */
function why(e: unknown): string {
  if (!(e instanceof ApiError)) {
    return failure(e);
  }
  const refused = (e.problem as { refused?: { path?: string; line: number }[] } | undefined)?.refused ?? [];
  const where = refused.map((r) => r.path ?? `line ${r.line}`).join(", ");
  return `${e.message}${where ? ` (${where})` : ""}`;
}

/** Whether the same save may go through when sent again: no answer, or the hub's own failure. */
function retryable(e: unknown): boolean {
  return !(e instanceof ApiError) || e.status >= 500;
}

/** The query keys of the cluster's intent, the proposal left out: it is kept as read. */
function intentReads(clusterId: string) {
  const prefix = `/api/v1alpha1/clusters/${clusterId}/intent`;
  return (q: { queryKey: readonly unknown[] }) => {
    const key = String(q.queryKey[0]);
    return key.startsWith(prefix) && !key.startsWith(`${prefix}/import-proposal`);
  };
}

function Proposal({ c, p, next, name, back, onStart }: { c: Cluster; p: IntentImportProposal; next?: number; name(id: string): string; back: string; onStart(): void }) {
  const now = useNow();
  const navigate = useNavigate();
  const client = useQueryClient();
  // The base and the role layers start ticked; one machine's own patch does not.
  const [ticked, setTicked] = useState<boolean[]>(() => p.parts.map((x) => !x.target || x.target.kind !== "machine"));
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState("");
  // The version the first save takes, held from the first try: a retry
  // replays the parts saved before, which keep their versions. Unknown when
  // the versions could not be read: the button then names none.
  const first = next;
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
  const label =
    first === undefined ? (versions > 1 ? `Save ${versions} parts` : "Save") : versions > 1 ? `Save as versions ${first}–${first + versions - 1}` : `Save as version ${first}`;

  const save = async () => {
    if (busy || versions === 0 || tooMany) {
      return;
    }
    setBusy(true);
    setOutcome("");
    onStart();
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
      // The proposal is gone with the save: a later opening reads it again.
      client.removeQueries({ queryKey: getGetIntentImportProposalQueryKey(c.id) });
      await client.invalidateQueries({ predicate: intentReads(c.id) });
      navigate(back);
    } catch (e) {
      const failed = chosen[saved];
      setOutcome(`${count(saved)} of ${count(versions)} saved; ${failed ? partName(failed, name) : "a part"}: ${why(e)}.${retryable(e) ? " Save again to go on." : ""}`);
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
  const docs = p.unreadDocuments ?? [];
  // Machines whose document kinds the report did not read whole: a kind they hold may be missing here.
  const unknown = p.documentsRead === undefined ? 0 : p.machines - p.documentsRead;
  if (p.leftOut.length === 0 && p.refusedParts.length === 0 && docs.length === 0 && unknown <= 0) {
    return null;
  }
  return (
    <Card title="Set on the cluster, not imported">
      <p className="note">Import reads only the Settings tab's fields. Keep these with talosctl, or add them to a text by hand.</p>
      <ul className="imp-left" data-row>
        {docs.map((d) => (
          <li key={`doc ${d.kind}`}>
            <code>{d.kind}</code> on {plural(d.machines, "machine")}: a document import does not read
          </li>
        ))}
        {unknown > 0 && <li key="doc-unknown">Documents of {plural(unknown, "machine")}: not read</li>}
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
