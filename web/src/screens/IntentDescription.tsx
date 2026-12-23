// A cluster's description on its Configuration page (1A): the card that
// says the files lead, with the versions they name against what the
// machines run, the machines and the layers in the file's order, and the
// commands that pull and push them. Loaded only for a cluster that has a
// description.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import { deleteClusterDescription, getGetClusterLeadQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterDescription, ClusterIntent, DescriptionLayer, DescriptionUnmatched, Machine } from "../api/gen/minosd.schemas";
import { running, upgradeWaiting } from "../lib/described";
import { count, plural, utc } from "../lib/format";
import { ledElsewhere } from "../lib/lead";
import { Cmds, TERMINAL } from "../ui/cluster";
import { Confirm } from "../ui/Dialog";
import { Rows } from "../ui/bits";
import { Card } from "../ui/parts";
import { Who } from "../ui/who";

function reachWords(l: DescriptionLayer): string {
  return l.to === "all" ? "all" : `${l.to} ${l.name ?? ""}`;
}

function Versions({ c, kind, declared, runs, label, operator }: { c: Cluster; kind: "talos" | "kubernetes"; declared: string; runs: (string | undefined)[]; label: string; operator: boolean }) {
  const waits = upgradeWaiting(declared, runs);
  const q = new URLSearchParams({ ...(kind === "kubernetes" ? { kind } : {}), step: "version", to: declared });
  return (
    <>
      {declared} · {label} {running(runs)}
      {waits && (
        <>
          {" · "}
          <b>waits for a person</b>
          {operator && (
            <>
              {": "}
              <Link to={`/clusters/${encodeURIComponent(c.id)}/upgrades/new?${q.toString()}`}>Upgrade to {declared}…</Link>
            </>
          )}
        </>
      )}
    </>
  );
}

/** Why machines of the files are reached by none of them, said of one or of many. */
function unmatchedWords(state: DescriptionUnmatched["state"], many: boolean): string {
  switch (state) {
    case "none":
      return many ? "match no machine" : "matches no machine";
    case "several":
      return many ? "match more than one machine each, so none" : "matches more than one machine, so none";
    case "unread":
      return `${many ? "are" : "is"} not told apart: a machine's keys could not be read`;
    case "otherRole":
      return `${many ? "are" : "is"} of the other role than the files give`;
    case "agentOutdated":
      return `${many ? "wait" : "waits"} for an agent that holds a machine to its role`;
    default:
      return `${many ? "are" : "is"} not matched by the agent yet`;
  }
}

/** At most six names, then how many more. */
function names(all: readonly string[]): ReactNode {
  return (
    <>
      <span className="mono">{all.slice(0, 6).join(", ")}</span>
      {all.length > 6 && ` and ${count(all.length - 6)} more`}
    </>
  );
}

/**
 * What a removed line does and which machines the files reach. A description
 * of base generated is of the settings form: Talos's defaults plus the files,
 * for the machines matched to the ones it names and no others. One of base
 * imported adds patches to what each machine runs, by role as well as by name.
 */
function baseRows(d: ClusterDescription, intent: ClusterIntent, machines: readonly Machine[], more: boolean): [string, ReactNode][] {
  if (intent.form !== "settings") {
    return [
      ["Built on", "What each machine runs. A line removed from the files changes nothing on the machine."],
      ["Reaches", "All machines of a role a file is for, named or not."],
    ];
  }
  const covered = new Set(intent.machineIds ?? []);
  const outside = machines.filter((m) => !covered.has(m.id)).map((m) => m.hostname);
  const by = new Map<DescriptionUnmatched["state"], string[]>();
  for (const u of d.unmatched ?? []) {
    by.set(u.state, [...(by.get(u.state) ?? []), u.name]);
  }
  return [
    ["Built on", `Talos ${d.versions.contract.replace(/^v/, "")} defaults. A line removed from the files returns to Talos's default at the next apply.`],
    [
      "Reaches",
      <span key="r" data-row>
        {!more && machines.length > 0 && !outside.length ? `All ${plural(covered.size, "machine")} of the cluster.` : `${count(covered.size)}${more ? "" : ` of ${count(machines.length)}`} machines.`}
        {[...by].map(([state, who]) => (
          <span key={state}>
            {" "}
            <b>
              {names(who)} of the files {unmatchedWords(state, who.length > 1)}.
            </b>
          </span>
        ))}
        {outside.length > 0 && (
          <>
            {" "}
            Not in the files, left as they are: {names(outside)}
            {more && " (of the first 200)"}.
          </>
        )}
      </span>,
    ],
  ];
}

export default function DescriptionCard({ c, d, intent, machines, more = false, operator = false }: { c: Cluster; d: ClusterDescription; intent: ClusterIntent; machines: readonly Machine[]; more?: boolean; operator?: boolean }) {
  const dir = d.name || c.name;
  const lead = useQuery(getGetClusterLeadQueryOptions(c.id)).data;
  const outside = ledElsewhere(lead);
  const [deleting, setDeleting] = useState(false);
  const client = useQueryClient();
  const remove = async () => {
    try {
      // The version shown and no later one: a version saved since gets 412 and stays.
      await deleteClusterDescription(c.id, { headers: { "If-Match": `"${d.etag}"` } });
    } catch (e) {
      if (e instanceof ApiError && e.status === 412) {
        throw new Error(`a version after ${d.version} was saved since this page read it; nothing deleted`, { cause: e });
      }
      throw new Error(e instanceof ApiError ? (e.problem?.detail ?? `the hub answered ${e.status}`) : "the hub did not answer", { cause: e });
    }
    setDeleting(false);
    const base = `/api/v1alpha1/clusters/${c.id}`;
    await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(base) });
  };
  return (
    <Card
      title="Cluster description"
      icon="file-text"
      actions={
        <>
          <span className="tag">{outside ? `version ${d.version} · led by ${lead?.source}` : `version ${d.version}`}</span>
          {operator && !outside && (
            <button type="button" className="btn sm" onClick={() => setDeleting(true)}>
              Delete the description…
            </button>
          )}
        </>
      }
    >
      {deleting && (
        <Confirm title={`Delete description version ${d.version}?`} action={`Delete version ${d.version}`} onCancel={() => setDeleting(false)} onConfirm={remove}>
          <p>Nothing in the cluster changes. The configuration stays as last rendered and can be edited here again. Your files stay where they are; a later push saves them as a new description.</p>
        </Confirm>
      )}
      {outside ? (
        <p className="note">
          Sent {utc(d.savedAt)} by <Who a={d.savedBy} /> from <span className="mono">{lead?.source}</span>. Change it there: the next version comes from that writer only, and every other write here is refused. To take the lead back: <Link to={`/clusters/${c.id}/settings`}>Settings</Link>.
        </p>
      ) : (
        <p className="note">
          Saved {utc(d.savedAt)} by <Who a={d.savedBy} />. The files lead: a push changes the configuration, and its other writes are refused until the description is deleted.
        </p>
      )}
      <Rows
        label="Versions"
        rows={[
          ["Talos", <Versions key="t" c={c} kind="talos" declared={d.versions.talos} runs={machines.map((m) => m.versions.talos)} label="running" operator={operator} />],
          ["Kubernetes", <Versions key="k" c={c} kind="kubernetes" declared={d.versions.kubernetes} runs={machines.map((m) => m.versions.kubelet)} label="kubelet" operator={operator} />],
          ["Config contract", d.versions.contract],
          ...baseRows(d, intent, machines, more),
        ]}
      />
      <table className="t" aria-label="Machines of the description">
        <caption>
          {plural(d.machines.length, "machine")} in the description · {count(machines.length)} in the cluster
        </caption>
        <thead>
          <tr>
            <th>Name</th>
            <th>Matched by</th>
            <th>Role · groups</th>
          </tr>
        </thead>
        <tbody>
          {d.machines.map((m) => (
            <tr key={m.name}>
              <td data-row>{m.name}</td>
              <td>
                {m.matchedBy} <span className="mono">{m.value}</span>
              </td>
              <td>{[m.role === "controlplane" ? "control plane" : "worker", ...m.groups].join(" · ")}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <table className="t" aria-label="Layers of the description">
        <caption>Layers in the file's order; each machine takes them by rank (all, role, group, machine), narrower wins</caption>
        <thead>
          <tr>
            <th className="r">#</th>
            <th>Reaches</th>
            <th>File</th>
          </tr>
        </thead>
        <tbody>
          {d.layers.map((l, i) => (
            <tr key={`${i}-${l.file}`}>
              <td className="r">{i + 1}</td>
              <td>{reachWords(l)}</td>
              <td>
                <span className="mono">{l.file}</span>
                {l.replace.length > 0 && <span className="dim"> · replace: {l.replace.join(", ")}</span>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <Cmds
        commands={[`minosctl describe pull --cluster-id ${c.id} --out ${dir}/`, `minosctl describe push -f ${dir}/${d.file} --cluster-id ${c.id}`]}
        label={TERMINAL}
      />
    </Card>
  );
}
