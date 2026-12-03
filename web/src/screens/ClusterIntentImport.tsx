// Import from the cluster (variant A of the import mock-up): the hub's
// proposal for the intent's first version, made from the agent's last report
// of the cluster's settings, as ready text by part. The base and the role
// layers start ticked, each machine's own patch unticked; Save creates the
// intent with the ticked base (createClusterIntent), then each ticked layer
// (createIntentLayer), each save one version more. What the hub left out is
// listed below: values it holds only as digests, images, the machine's type,
// and parts a save would refuse.

import "../styles/config.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import { Link, useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { createClusterIntent, createIntentLayer, getGetIntentImportProposalQueryOptions, getListMachinesQueryOptions } from "../api/gen/minosd";
import type { Cluster, IntentImportLeftOut, IntentImportPart, IntentImportProposal, IntentLayerTarget } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { ago, count, plural } from "../lib/format";
import { useNow } from "../lib/useNow";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { CodeLines } from "../ui/code";
import { PageHead } from "../ui/head";
import { Alert, Card } from "../ui/parts";

export default function ClusterIntentImport() {
  return <ClusterFrame>{(c) => <Import c={c} />}</ClusterFrame>;
}

function Import({ c }: { c: Cluster }) {
  const me = useQuery(meQuery());
  const operator = canOperate(me.data, c.id);
  const proposal = useQuery({ ...getGetIntentImportProposalQueryOptions(c.id), enabled: operator, retry: false, staleTime: Infinity });
  const machines = useQuery({ ...getListMachinesQueryOptions({ clusterId: [c.id], pageSize: 200 }), enabled: operator });
  const back = `/clusters/${c.id}/intent`;
  let body;
  if (me.data && !operator) {
    body = <Alert tone="info" title="Only operators import">The proposal holds the cluster's values in clear.</Alert>;
  } else if (proposal.isError) {
    const e = proposal.error;
    body = (
      <Alert tone={e instanceof ApiError && e.status === 409 ? "info" : "err"} title="No proposal" action={<Link className="btn" to={back}>Back</Link>}>
        <p>{e instanceof ApiError && e.status === 409 ? e.message : failure(e)}</p>
      </Alert>
    );
  } else if (proposal.data && (machines.data || machines.isError)) {
    const names = new Map((machines.data?.items ?? []).map((m) => [m.id, m.hostname]));
    body = <Proposal c={c} p={proposal.data} name={(id) => names.get(id) ?? id} back={back} />;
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
  image: "an image, owned by upgrades",
  machineType: "the machine's type",
};

function Proposal({ c, p, name, back }: { c: Cluster; p: IntentImportProposal; name(id: string): string; back: string }) {
  const now = useNow();
  const navigate = useNavigate();
  const client = useQueryClient();
  // The base and the role layers start ticked; one machine's own patch does not.
  const [ticked, setTicked] = useState<boolean[]>(() => p.parts.map((x) => !x.target || x.target.kind !== "machine"));
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState("");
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
  const label = versions > 1 ? `Save as versions 1–${versions}` : "Save as version 1";

  const save = async () => {
    if (busy || versions === 0) {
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
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
      navigate(back);
    } catch (e) {
      setOutcome(saved > 0 ? `${count(saved)} of ${count(versions)} saved, then ${failure(e)}: the rest is not saved.` : `Not saved: ${failure(e)}.`);
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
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
        <button type="button" className="btn primary" disabled={busy || versions === 0} onClick={() => void save()}>
          {label}
        </button>
      </div>
      {outcome && (
        <p className="note stale" role="alert">
          {outcome}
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
                <input type="checkbox" checked={ticked[i] ?? false} onChange={() => setTicked((t) => t.map((v, j) => (j === i ? !v : v)))} /> {title}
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
      <p className="note">Keep them with talosctl; minosd shows them as not managed.</p>
      <ul className="imp-left" data-row>
        {p.leftOut.map((l) => (
          <li key={`${l.document} ${l.path}`}>
            <code>{l.document === "v1alpha1" ? l.path : `${l.document} ${l.path}`}</code> on {plural(l.machines, "machine")}: {reasonWords[l.reason] ?? l.reason}
          </li>
        ))}
        {p.refusedParts.map((r, i) => (
          <li key={`refused-${i}`}>
            {partName(r, name)}: refused as a save would refuse it ({r.refused.map((x) => x.path ?? `line ${x.line}`).join(", ")})
          </li>
        ))}
      </ul>
    </Card>
  );
}
