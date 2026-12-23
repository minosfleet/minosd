// A cluster's description on its Configuration page (1A): the card that
// says the files lead, with the versions they name against what the
// machines run, the machines and the layers in the file's order, and the
// commands that pull and push them; and "Download as files", which gives
// the description's files, or the hub's export of the intent when the
// cluster has none, as one tar archive.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import { deleteClusterDescription, getClusterDescription, getClusterDescriptionExport, getGetClusterDescriptionQueryOptions, getGetClusterLeadQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterDescription, ClusterIntent, DescriptionFile, DescriptionLayer, DescriptionUnmatched, Machine } from "../api/gen/minosd.schemas";
import { versionOrder } from "../lib/components";
import { count, plural, utc } from "../lib/format";
import { ledElsewhere } from "../lib/lead";
import { tar } from "../lib/tar";
import { Cmds, TERMINAL } from "./cluster";
import { Confirm } from "./Dialog";
import { Rows } from "./bits";
import { Card } from "./parts";
import { Who } from "./who";

export type DescriptionRead = { state: "loading" } | { state: "none" } | { state: "error"; message: string } | { state: "kept"; d: ClusterDescription };

/**
 * The cluster's description, read only when the intent names one
 * (descriptionVersion): none when it names none, or the hub keeps none (404).
 */
export function useDescription(clusterId: string, kept: boolean): DescriptionRead {
  const q = useQuery({ ...getGetClusterDescriptionQueryOptions(clusterId), retry: false, enabled: kept });
  if (!kept) {
    return { state: "none" };
  }
  if (q.data) {
    return { state: "kept", d: q.data };
  }
  if (q.error instanceof ApiError && q.error.status === 404) {
    return { state: "none" };
  }
  if (q.isError) {
    return { state: "error", message: String(q.error.message) };
  }
  return { state: "loading" };
}

/** Why a described cluster's configuration is not changed here. */
export const DESCRIBED_WHY = "The description's files lead: change them and push. Delete the description to edit here.";

/** "v1.14.7 on 3, v1.14.5 on 1": the versions the machines run, most first. */
export function running(versions: readonly (string | undefined)[]): string {
  const by = new Map<string, number>();
  for (const v of versions) {
    if (v) {
      by.set(v, (by.get(v) ?? 0) + 1);
    }
  }
  if (!by.size) {
    return "not reported";
  }
  return [...by]
    .sort((a, b) => b[1] - a[1] || b[0].localeCompare(a[0]))
    .map(([v, n]) => `${v} on ${count(n)}`)
    .join(", ");
}

function reachWords(l: DescriptionLayer): string {
  return l.to === "all" ? "all" : `${l.to} ${l.name ?? ""}`;
}

/**
 * The upgrade a description asks for, when a machine runs older than its
 * version: a push starts none, so it waits for a person (the wizard at
 * its version step, that version picked).
 */
export function upgradeWaiting(declared: string, runs: readonly (string | undefined)[]): boolean {
  return runs.some((v) => v !== undefined && versionOrder(v, declared) < 0);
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

export function DescriptionCard({ c, d, intent, machines, more = false, operator = false }: { c: Cluster; d: ClusterDescription; intent: ClusterIntent; machines: readonly Machine[]; more?: boolean; operator?: boolean }) {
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

/** Saves bytes as a file through the browser. */
function save(name: string, bytes: Uint8Array) {
  const url = URL.createObjectURL(new Blob([bytes as BlobPart], { type: "application/x-tar" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}

/**
 * The description's files as a tar archive, or the export of the intent
 * when the cluster has none. Only operators read the files' text, so only
 * they are offered it.
 */
export function DownloadFiles({ c, described }: { c: Cluster; described: boolean }) {
  const [said, setSaid] = useState("");
  const [busy, setBusy] = useState(false);
  const go = async () => {
    setBusy(true);
    setSaid("");
    try {
      let files: DescriptionFile[];
      let partial = 0;
      if (described) {
        files = (await getClusterDescription(c.id)).files;
      } else {
        const ex = await getClusterDescriptionExport(c.id);
        // The text of these forms is left out whole: what is left names the machines and no setting, and is no copy of the configuration.
        if (ex.files.length === 1 && ex.omitted.some((o) => o.omission === "wholeForm")) {
          setSaid("Nothing to save: a description holds patches, and this configuration is in another form. Its text is under Configuration, Edit.");
          return;
        }
        files = ex.files;
        partial = ex.omitted.length;
      }
      if (files.some((f) => f.text === undefined)) {
        throw new Error("the hub gave the paths only");
      }
      save(`${c.name}-description.tar`, tar(files.map((f) => ({ path: f.path, text: f.text ?? "" })), Date.now() / 1000));
      setSaid(
        described
          ? "Saved the description's files."
          : partial
            ? `Saved the export of the configuration; ${plural(partial, "part")} could not be exported: minosctl describe pull lists them.`
            : "Saved the export of the configuration: review it, then push it with --replace-intent.",
      );
    } catch (e) {
      setSaid(
        e instanceof ApiError && e.status === 409 ? `Not saved: ${e.problem?.detail ?? "the hub cannot export it now"}.` : `Not saved: ${e instanceof Error ? e.message : "the hub did not answer"}.`,
      );
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" className="btn" onClick={() => void go()} disabled={busy}>
        Download as files
      </button>
      {said && (
        <span className="note" role="status">
          {said}
        </span>
      )}
    </>
  );
}
