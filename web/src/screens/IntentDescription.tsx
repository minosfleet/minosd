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
import { CONFIG_SINCE, ledElsewhere } from "../lib/lead";
import { reviewUpgrade } from "../lib/sync";
import { Cmds, TERMINAL } from "../ui/cluster";
import { Confirm } from "../ui/Dialog";
import { Rows } from "../ui/bits";
import { Card } from "../ui/parts";
import { Who } from "../ui/who";

function reachWords(l: DescriptionLayer): string {
  return l.to === "all" ? "All machines" : `${l.to} ${l.name ?? ""}`;
}

function Versions({ c, kind, declared, runs, label, operator }: { c: Cluster; kind: "talos" | "kubernetes"; declared: string; runs: (string | undefined)[]; label: string; operator: boolean }) {
  const waits = upgradeWaiting(declared, runs);
  return (
    <>
      {declared} · {label} {running(runs)}
      {waits && (
        <>
          {" · "}
          <b>Upgrade needed</b>
          {operator && (
            <>
              {": "}
              <Link to={reviewUpgrade(c.id, kind, declared)}>Upgrade to {declared}…</Link>
            </>
          )}
        </>
      )}
    </>
  );
}

/** Why machines of the files have no machine of the cluster. */
function unmatchedWords(state: DescriptionUnmatched["state"]): string {
  switch (state) {
    case "none":
      return "no matching machine";
    case "several":
      return "several matching machines";
    case "unread":
      return "couldn't read machine identifiers";
    case "otherRole":
      return "role differs from the files";
    case "agentOutdated":
      return "agent update required";
    default:
      return "not matched yet";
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
 * What a removed line does and which machines the files reach: Talos's
 * defaults plus the files, for the machines matched to the ones they name and
 * no others.
 */
function baseRows(d: ClusterDescription, intent: ClusterIntent, machines: readonly Machine[], more: boolean): [string, ReactNode][] {
  const covered = new Set(intent.machineIds ?? []);
  const outside = machines.filter((m) => !covered.has(m.id)).map((m) => m.hostname);
  const by = new Map<DescriptionUnmatched["state"], string[]>();
  for (const u of d.unmatched ?? []) {
    by.set(u.state, [...(by.get(u.state) ?? []), u.name]);
  }
  return [
    ["Removed lines", "Return to the Talos default at the next apply"],
    [
      "Applies to",
      <span key="r" data-row>
        {!more && machines.length > 0 && !outside.length ? `All ${plural(covered.size, "machine")}.` : `${count(covered.size)}${more ? "" : ` of ${count(machines.length)}`} machines.`}
        {[...by].map(([state, who]) => (
          <span key={state}>
            {" "}
            <b>
              {names(who)}: {unmatchedWords(state)}.
            </b>
          </span>
        ))}
        {outside.length > 0 && (
          <>
            {" "}
            Not in files: {names(outside)}
            {more && " (first 200 machines)"}.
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
        throw new Error("a newer version exists. Reload the page and try again", { cause: e });
      }
      throw new Error(e instanceof ApiError ? (e.problem?.detail ?? "unexpected error. Try again") : "can't connect to minosd", { cause: e });
    }
    setDeleting(false);
    const base = `/api/v1alpha1/clusters/${c.id}`;
    await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(base) });
  };
  return (
    <Card
      title="Configuration files"
      icon="file-text"
      actions={
        <>
          <span className="tag">{outside ? `version ${d.version} · Managed by Git` : `version ${d.version}`}</span>
          {operator && !outside && (
            <button type="button" className="btn sm" onClick={() => setDeleting(true)}>
              Stop managing from files…
            </button>
          )}
        </>
      }
    >
      {deleting && (
        <Confirm title={`Stop managing ${c.name} from files?`} action="Stop managing" onCancel={() => setDeleting(false)} onConfirm={remove}>
          <p>The configuration stays and can be edited here. A later push switches back to files.</p>
        </Confirm>
      )}
      {outside ? (
        <p className="note">
          Pushed {utc(d.savedAt)} by <Who a={d.savedBy} /> from <span className="mono">{lead?.source}</span>. To edit here, stop managing from Git in <Link to={`/clusters/${c.id}/settings`}>Settings</Link>.
        </p>
      ) : (
        <p className="note">
          Pushed {utc(d.savedAt)} by <Who a={d.savedBy} />
        </p>
      )}
      <Rows
        label="Versions"
        rows={[
          ["Talos", <Versions key="t" c={c} kind="talos" declared={d.versions.talos} runs={machines.map((m) => m.versions.talos)} label="running" operator={operator} />],
          ["Kubernetes", <Versions key="k" c={c} kind="kubernetes" declared={d.versions.kubernetes} runs={machines.map((m) => m.versions.kubelet)} label="kubelet" operator={operator} />],
          ["Talos defaults version", d.versions.contract],
          ...baseRows(d, intent, machines, more),
        ]}
      />
      <table className="t" aria-label="Machines in the files">
        <caption>
          Machines: {count(d.machines.length)} in the files, {count(machines.length)} in the cluster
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
      <table className="t" aria-label="Patches in the files">
        <caption>Patches</caption>
        <thead>
          <tr>
            <th className="r" style={{ width: "48px" }}>#</th>
            <th>Applies to</th>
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
        commands={[`minosctl config pull --cluster-id ${c.id} --out ${dir}/`, `minosctl config push -f ${dir}/${d.file} --cluster-id ${c.id}`]}
        label={`${TERMINAL} (${CONFIG_SINCE})`}
      />
    </Card>
  );
}
