// A cluster's overview (ADR 0088, reference 02): what needs attention as
// bands with the commands that check it from the owner's own terminal, the
// cluster's details, its machines with those not ready first, the health
// conditions with how long one has not held, the system components, the
// etcd members and the versions on the machines.

import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link } from "react-router";

import { getGetClusterComponentsQueryOptions, getGetClusterHealthQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterComponents, Machine } from "../api/gen/minosd.schemas";
import { agentTone, conditionWord, issuesOf, lastKnown, machineTone, type Issue } from "../lib/attention";
import { componentNotes, mixedControlPlane } from "../lib/components";
import { commandVersion } from "../lib/upgrade";
import { ago, count, plural, utc } from "../lib/format";
import { useNow } from "../lib/useNow";
import { Known, KnownStatus, Status } from "../ui/bits";
import { ClusterFrame } from "../ui/ClusterFrame";
import { kubernetesVersions } from "../ui/clusterCells";
import { useClusterMachines } from "../ui/clusterMachines";
import { useIntentPaths } from "../ui/intent";
import { NOT_OBSERVED } from "../ui/observed";
import { Alert, Card, Details } from "../ui/parts";
import { Cmds, Host, rowTone, TERMINAL, TERMINAL_SUB } from "../ui/cluster";
import { loadFiles, withFiles } from "../lib/minosctl";
import "../styles/cluster.css";

/** Machines shown on the overview; the Machines page has them all. */
const SHOWN = 12;

export default function ClusterSummary() {
  return <ClusterFrame>{(c) => <Summary c={c} />}</ClusterFrame>;
}

const ALERT_TONE: Record<string, "err" | "warn" | "info"> = {
  crit: "err",
  warn: "warn",
};

function Summary({ c }: { c: Cluster }) {
  const now = useNow();
  const health = useQuery(getGetClusterHealthQueryOptions(c.id));
  const all = useClusterMachines(c.id, Boolean(c.observed));
  // Paths of the intent where a node differs or cannot take it.
  const intent = useIntentPaths(c.id, ["differs", "invalid"]);
  const components = useQuery(getGetClusterComponentsQueryOptions(c.id));
  const issues = [...issuesOf(c), ...mixedIssue(c, components.data), ...intentIssue(c, intent.data?.items.length ?? 0)];
  const hostname = (id: string | undefined) => (id ? (all.hostnames.get(id) ?? id) : "the cluster");
  // What the agent reported is grey, as last known, unless the cluster is connected.
  const known = lastKnown(c.attachment.state, health.data?.observedAt ?? c.attachment.lastSeenAt, now);
  const o = c.observed;
  // The overview is drawn once every read has answered or failed: each card's
  // rows push the cards under it down, and the machines' hostnames widen the
  // conditions and the etcd members. The machines are not read for a cluster
  // never observed.
  if (intent.isPending || components.isPending || health.isPending || (o && !all.settled)) {
    return null;
  }
  const files = loadFiles(c.id);
  const commands = [...new Set(issues.flatMap((i) => i.commands))].map((x) => withFiles(x, files));
  const members = health.data?.etcdMembers ?? [];
  // etcd's row counts the control planes whose etcd service Talos reports
  // running and healthy (the etcd component), and unknown is not
  // unhealthy; each member's own health is in the members table below.
  const etcd = components.data?.components.find((x) => x.kind === "service" && x.name === "etcd");
  const notMet = (health.data?.conditions ?? []).filter((x) => x.status !== "true").length;
  return (
    <div className="stack">
      {issues.map((i, n) => (
        <Alert
          key={i.kind}
          tone={ALERT_TONE[i.tone] ?? "info"}
          title={i.title}
          action={
            i.to && (
              <Link className="btn" to={i.to.path}>
                {i.to.text}
              </Link>
            )
          }
        >
          <p>
            {i.sentence} {i.next}
          </p>
          {n === 0 && commands.length > 0 && (
            <>
              <h4 className="cap">{TERMINAL}</h4>
              <Cmds commands={commands} label={TERMINAL} />
            </>
          )}
        </Alert>
      ))}
      {/* Green only for a current report: a detached cluster's, or one the console no longer hears live, is the last known. */}
      {!issues.length &&
        (c.attachment.state === "detached" ? (
          <Alert tone="info" title="Detached: what is shown is the agent's last report." />
        ) : known ? (
          <Alert tone="info" title={`Nothing needed attention in the last report (${known}).`} />
        ) : (
          <Alert tone="ok" title="Nothing needs attention in the last report." />
        ))}
      <Card title="Details">
        <Details
          two
          items={[
            ["Name", <b>{c.name}</b>],
            [
              "Talos",
              o ? (
                <Known known={known} className="mono">
                  {o.talosVersions.join(", ") || "—"}
                </Known>
              ) : (
                "—"
              ),
            ],
            ["Hub id", <span className="mono">{c.id}</span>],
            [
              "Kubernetes",
              o && kubernetesVersions(o).length ? (
                <Known known={known} className="mono">
                  {kubernetesVersions(o).join(", ")}
                </Known>
              ) : (
                "—"
              ),
            ],
            ["Mode", c.attachment.mode === "manage" ? "Manage" : "Observe"],
            ["Machines", o ? `${count(o.machines.total)} · ${plural(o.machines.controlPlane, "control plane")}, ${plural(o.machines.worker, "worker")}` : "—"],
            [
              "Agent",
              <>
                <Status tone={agentTone(c.attachment.state)} word={c.attachment.state} />
                {c.attachment.agentVersion && <span className="mono dim"> · {c.attachment.agentVersion}</span>}
              </>,
            ],
            ["Ready", o ? <KnownStatus tone={o.machines.ready < o.machines.total ? "crit" : "ok"} word={`${count(o.machines.ready)} of ${count(o.machines.total)}`} known={known} /> : "—"],
            [
              "Last report",
              c.attachment.lastSeenAt ? (
                <span>
                  {ago(c.attachment.lastSeenAt, now)} ago · <span className="mono">{utc(c.attachment.lastSeenAt)}</span>
                </span>
              ) : (
                "—"
              ),
            ],
            [
              "etcd",
              etcd ? (
                etcd.state === "unknown" ? (
                  <Status tone="off" word="unknown" />
                ) : (
                  <KnownStatus tone={STATE_TONE[etcd.state] ?? "off"} word={`${count(etcd.ready)} of ${count(etcd.desired)} healthy`} known={known} />
                )
              ) : (
                "—"
              ),
            ],
            ["Attached", c.attachment.attachedAt ? <span className="mono">{utc(c.attachment.attachedAt)}</span> : "not yet"],
            ["Labels", Object.keys(c.labels ?? {}).length ? <Labels c={c} /> : "—"],
            ...(c.description ? [["Description", c.description] as [string, string]] : []),
          ]}
        />
      </Card>
      <MachinesCard c={c} machines={all.machines} loaded={all.loaded || !o} partial={all.partial} known={o ? lastKnown(c.attachment.state, c.attachment.lastSeenAt, now) : undefined} now={now} />
      <div className="two">
        <Card title="Conditions" actions={notMet > 0 && <span className="tag crit">{plural(notMet, "not met", "not met")}</span>}>
          <table className="t" aria-label="Health conditions">
            <thead>
              <tr>
                <th>Source</th>
                <th>Condition</th>
                <th>Machine</th>
                <th>State</th>
                <th>Since</th>
              </tr>
            </thead>
            <tbody>
              {!health.data ? (
                <tr key="load">
                  <td colSpan={5} className="load">
                    {health.isError ? "The hub did not answer." : "Loading…"}
                  </td>
                </tr>
              ) : !health.data.conditions.length ? (
                <tr key="empty">
                  <td colSpan={5} className="empty">
                    {o ? "The agent reported no condition." : NOT_OBSERVED}
                  </td>
                </tr>
              ) : (
                health.data.conditions.map((x, n) => {
                  const w = conditionWord(x.status, health.data.status);
                  return (
                    <tr key={`${x.source}:${x.type}:${x.machineId ?? ""}:${n}`} className={rowTone(known ? "off" : w.tone)} data-row>
                      <td>{x.source === "talos" ? "Talos" : "Kubernetes"}</td>
                      <td title={[x.reason, x.message].filter(Boolean).join(": ") || undefined}>
                        <span className="mono">{x.type}</span>
                        {x.message && <small className="sub2">{x.message}</small>}
                      </td>
                      <td className="mono">{x.machineId ? hostname(x.machineId) : <span className="dim">—</span>}</td>
                      <td>
                        <KnownStatus tone={w.tone} word={w.word} known={known} />
                      </td>
                      {/* When the hub first saw the condition in this state. */}
                      <td className="mono">{x.since ? <span title={utc(x.since)}>{ago(x.since, now)}</span> : <span className="dim">—</span>}</td>
                    </tr>
                  );
                })
              )}
            </tbody>
          </table>
        </Card>
        <section className="panel" aria-labelledby="comp-h">
          <div className="ph">
            <h2 id="comp-h">System components</h2>
          </div>
          <Components data={components.data} failed={components.isError} observed={Boolean(o)} known={lastKnown(c.attachment.state, components.data?.observedAt ?? c.attachment.lastSeenAt, now)} />
        </section>
      </div>
      <div className="two">
        <Card title="etcd members">
          <table className="t" aria-label="etcd members">
            <thead>
              <tr>
                <th>Member</th>
                <th>Machine</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {!members.length ? (
                <tr key="empty">
                  <td colSpan={3} className="empty">
                    {health.data ? (o ? "The agent reported no etcd member." : NOT_OBSERVED) : ""}
                  </td>
                </tr>
              ) : (
                members.map((m) => (
                  <tr key={m.memberId} className={m.healthy === false && !known ? "bad" : undefined} data-row>
                    <td className="mono">{m.name}</td>
                    <td className="mono">{m.machineId ? hostname(m.machineId) : <span className="dim">—</span>}</td>
                    <td>
                      {m.healthy === undefined ? <Status tone="off" word="unknown" /> : <KnownStatus tone={m.healthy ? "ok" : "crit"} word={m.healthy ? "healthy" : "not healthy"} known={known} />}
                      {m.learner && <span className="tag">learner</span>}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </Card>
        <Card title="Versions on the machines" actions={all.partial && <span className="dim">from the first 1,000 machines</span>}>
          <Versions machines={all.machines} loaded={all.loaded || !o} known={o ? lastKnown(c.attachment.state, c.attachment.lastSeenAt, now) : undefined} />
        </Card>
      </div>
      {!commands.length && (
        <Card title={TERMINAL} icon="terminal" actions={<span className="dim">{TERMINAL_SUB}</span>}>
          <div className="cl-b">
            <Cmds commands={["talosctl health", "talosctl etcd members", "kubectl get nodes -o wide"].map((x) => withFiles(x, files))} label={TERMINAL} />
          </div>
        </Card>
      )}
    </div>
  );
}

/** The cluster's machines, those not ready first, as many as fit the overview. */
function MachinesCard({ c, machines, loaded, partial, known, now }: { c: Cluster; machines: Machine[]; loaded: boolean; partial: boolean; known: string | undefined; now: number }) {
  const rows = useMemo(() => [...machines].sort((a, b) => Number(a.ready) - Number(b.ready) || a.hostname.localeCompare(b.hostname)).slice(0, SHOWN), [machines]);
  const notReady = machines.filter((m) => !m.ready).length;
  const total = c.observed?.machines.total ?? machines.length;
  const list = `/clusters/${c.id}/machines`;
  return (
    <Card
      title="Machines"
      actions={notReady > 0 && <span className="tag crit">{count(notReady)} not ready</span>}
      footer={
        total > 0 && (
          <>
            <span>
              {count(rows.length)} of {count(total)}
              {partial ? " · more than 1,000" : ""}
            </span>
            <Link className="pfr" to={list}>
              All machines
            </Link>
          </>
        )
      }
    >
      <table className="t" aria-label={`Machines of ${c.name}, not ready first`}>
        <thead>
          <tr>
            <th>Machine</th>
            <th>Role</th>
            <th>State</th>
            <th>Talos</th>
            <th>Kubelet</th>
            <th>Kernel</th>
            <th className="r">Last report</th>
          </tr>
        </thead>
        <tbody>
          {!loaded ? (
            <tr key="load">
              <td colSpan={7} className="load">
                Loading…
              </td>
            </tr>
          ) : !rows.length ? (
            <tr key="empty">
              <td colSpan={7} className="empty">
                {c.observed ? "The agent reported no machine." : NOT_OBSERVED}
              </td>
            </tr>
          ) : (
            rows.map((m) => (
              <tr key={m.id} className={known ? undefined : rowTone(machineTone(m))} data-row>
                <td>
                  <Host m={m} />
                </td>
                <td>{m.role === "controlplane" ? "Control plane" : "Worker"}</td>
                <td>
                  <KnownStatus tone={machineTone(m)} word={m.ready ? "Ready" : m.stage === "running" ? "Not ready" : m.stage} known={known} />
                </td>
                <td>
                  <Known known={known} className="mono">
                    {m.versions.talos}
                  </Known>
                </td>
                <td>
                  <Known known={known} className="mono">
                    {m.versions.kubelet ?? "—"}
                  </Known>
                </td>
                <td>
                  <Known known={known} className="mono">
                    {m.versions.kernel ?? "—"}
                  </Known>
                </td>
                <td className="r">{ago(m.lastSeenAt, now)}</td>
              </tr>
            ))
          )}
        </tbody>
      </table>
    </Card>
  );
}

const STATE_TONE: Record<string, string> = {
  healthy: "ok",
  degraded: "warn",
  unhealthy: "crit",
  unknown: "off",
};

function Components({ data, failed, observed, known }: { data: ClusterComponents | undefined; failed: boolean; observed: boolean; known: string | undefined }) {
  const notes = componentNotes(data, observed);
  return (
    <>
      <table className="t" aria-label="Components">
        <thead>
          <tr>
            <th>Name</th>
            <th>Kind</th>
            <th>Version</th>
            <th className="r">Ready</th>
            <th>State</th>
          </tr>
        </thead>
        <tbody>
          {!data ? (
            <tr key="load">
              <td colSpan={5} className="load">
                {failed ? "The hub did not answer." : "Loading…"}
              </td>
            </tr>
          ) : !data.components.length ? (
            <tr key="empty">
              <td colSpan={5} className="empty">
                {observed ? "The agent reported no component." : NOT_OBSERVED}
              </td>
            </tr>
          ) : (
            data.components.map((x) => (
              <tr key={`${x.kind}:${x.name}`} className={known ? undefined : rowTone(STATE_TONE[x.state] ?? "off")} data-row>
                <td title={[...x.images, ...(x.moreImages ? ["and more"] : [])].join(", ") || undefined}>{x.name}</td>
                <td className="dim">{KIND_WORD[x.kind] ?? x.kind}</td>
                <td>
                  <Known known={known} className="mono">
                    {x.versions.join(", ") || "—"}
                  </Known>
                </td>
                <td className="r">
                  <Known known={known}>{`${x.ready}/${x.desired}`}</Known>
                </td>
                <td>
                  <KnownStatus tone={STATE_TONE[x.state] ?? "off"} word={x.state} known={known} />
                </td>
              </tr>
            ))
          )}
        </tbody>
      </table>
      {notes.map((n) => (
        <p key={n} className="dim cl-note">
          {n}
        </p>
      ))}
    </>
  );
}

const KIND_WORD: Record<string, string> = {
  staticPod: "static pod",
  service: "Talos service",
  deployment: "Deployment",
  daemonSet: "DaemonSet",
};

function Labels({ c }: { c: Cluster }) {
  return (
    <>
      {Object.entries(c.labels ?? {}).map(([k, v]) => (
        <span key={k} className="tag mono">
          {k}={v}
        </span>
      ))}
    </>
  );
}

function Versions({
  machines,
  loaded,
  known,
}: {
  machines: {
    versions: {
      talos: string;
      kernel?: string;
      kubelet?: string;
      extensions: { name: string; version: string }[];
    };
  }[];
  loaded: boolean;
  known: string | undefined;
}) {
  const rows = useMemo(() => {
    const tally = (what: string, values: string[]) => {
      const by = new Map<string, number>();
      for (const v of values) {
        by.set(v, (by.get(v) ?? 0) + 1);
      }
      return [...by.entries()].sort((a, b) => b[1] - a[1]).map(([v, n]) => ({ what, v, n }));
    };
    return [
      ...tally(
        "Talos",
        machines.map((m) => m.versions.talos),
      ),
      ...tally(
        "Kernel",
        machines.flatMap((m) => (m.versions.kernel ? [m.versions.kernel] : [])),
      ),
      ...tally(
        "Kubelet",
        machines.flatMap((m) => (m.versions.kubelet ? [m.versions.kubelet] : [])),
      ),
      ...tally(
        "Extension",
        machines.flatMap((m) => m.versions.extensions.map((e) => `${e.name} ${e.version}`)),
      ),
    ];
  }, [machines]);
  return (
    <table className="t" aria-label="Versions on the machines">
      <thead>
        <tr>
          <th>Component</th>
          <th>Version</th>
          <th className="r">Machines</th>
        </tr>
      </thead>
      <tbody>
        {!loaded ? (
          <tr key="load">
            <td colSpan={3} className="load">
              Loading…
            </td>
          </tr>
        ) : !rows.length ? (
          <tr key="empty">
            <td colSpan={3} className="empty">
              Nothing is observed until the agent reports.
            </td>
          </tr>
        ) : (
          rows.map((r) => (
            <tr key={`${r.what}:${r.v}`} data-row>
              <td>{r.what}</td>
              <td className={known ? "mono dim" : "mono"} title={known} data-last-known={known ? "" : undefined}>
                {r.v}
              </td>
              <td className="r">{count(r.n)}</td>
            </tr>
          ))
        )}
      </tbody>
    </table>
  );
}

/** One band when a node of the cluster differs from its intent or cannot take it; none for a cluster the hub no longer hears from by its owner's choice. */
/**
 * The control plane on two versions: an upgrade does this for minutes,
 * one that failed or stopped leaves it so. Said with the components'
 * versions and the command that finishes them; not for a cluster that is
 * detached or waits for its agent.
 */
function mixedIssue(c: Cluster, data: ClusterComponents | undefined): Issue[] {
  const mixed = c.attachment.state === "detached" || c.attachment.state === "pending" ? undefined : mixedControlPlane(data);
  if (!mixed) {
    return [];
  }
  const which = mixed.rows
    .filter((x) => x.mixed && x.name !== "Kubelet")
    .map((x) => `${x.name} ${x.versions.join(", ")}`)
    .join("; ");
  return [
    {
      kind: "control-plane-mixed",
      tone: "warn",
      cluster: c,
      title: "The control plane is mixed",
      tag: "control plane mixed",
      detail: which,
      sentence: `${which}. Inside the skew policy only while an upgrade runs.`,
      next: commandVersion(mixed.highest) ? `If none runs, finish it with talosctl upgrade-k8s --to ${mixed.highest}.` : "If none runs, finish it with talosctl upgrade-k8s.",
      to: { path: `/clusters/${c.id}/upgrades`, text: "Upgrades" },
      commands: [],
    },
  ];
}

function intentIssue(c: Cluster, paths: number): Issue[] {
  if (!paths || c.attachment.state === "detached" || c.attachment.state === "pending") {
    return [];
  }
  return [
    {
      kind: "intent",
      tone: "warn",
      cluster: c,
      title: "Differs from the intent",
      tag: "differs from intent",
      detail: `${paths} ${paths === 1 ? "path" : "paths"}`,
      sentence: `${paths} ${paths === 1 ? "path differs or is" : "paths differ or are"} invalid.`,
      next: "",
      to: { path: `/clusters/${c.id}/intent`, text: "Open the configuration" },
      // No command: the one that would show it prints the whole configuration, secrets included.
      commands: [],
    },
  ];
}
