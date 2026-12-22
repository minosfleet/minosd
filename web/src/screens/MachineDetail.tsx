// One machine (ADR 0088), as its cluster's agent last reported
// it: a band while it is not ready, its details, the changes observed on it,
// the commands that read the same from the machine, and beside them the
// health conditions that name it, how it stands against the declared
// configuration and the parts of it that reach it. Its frame, with the
// Patches tab beside it, is ui/MachineFrame.tsx.

import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { Link, useSearchParams } from "react-router";

import { getGetClusterHealthQueryOptions, getGetMachineIntentReportQueryOptions } from "../api/gen/minosd";
import { ChangeSort, type Cluster, type ClusterIntent, type IntentLayer, type IntentReport, type Machine } from "../api/gen/minosd.schemas";
import { conditionWord } from "../lib/attention";
import { asData, machineCommands } from "../lib/commands";
import { ago, plural, utc } from "../lib/format";
import { inOrder, reaches, roleWords, targetWords } from "../lib/layers";
import { newestEnd, oldestEnd } from "../lib/timeline";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { Known, KnownStatus, Status } from "../ui/bits";
import { Cmds, rowTone, TERMINAL, TERMINAL_SUB } from "../ui/cluster";
import { loadFiles, withFiles } from "../lib/minosctl";
import { type IntentRead, shown, useIntent, useIntentLayers } from "../ui/intent";
import { MachineFrame } from "../ui/MachineFrame";
import { Alert, Card, Details } from "../ui/parts";
import { changeSorts, Timeline } from "../ui/Timeline";
import "../styles/cluster.css";

export default function MachineDetail() {
  return <MachineFrame tab="">{(m, c, known) => <Body m={m} cluster={c} known={known} />}</MachineFrame>;
}

function Body({ m, cluster, known }: { m: Machine; cluster: Cluster | undefined; known: string | undefined }) {
  const now = useNow();
  const [search, setSearch] = useSearchParams();
  const sortParam = search.get("sort") ?? "-observedAt";
  const sort = (changeSorts.includes(sortParam) ? sortParam : "-observedAt") as ChangeSort;
  // Reported text goes into a command only as an address or a host name.
  const check = useMemo(() => machineCommands({ hostname: m.hostname, addresses: m.addresses }), [m.hostname, m.addresses]);
  const params = useMemo(() => ({ machineId: [m.id] }), [m.id]);
  const health = useQuery(getGetClusterHealthQueryOptions(m.clusterId));
  const conds = (health.data?.conditions ?? []).filter((x) => x.machineId === m.id);
  const failing = conds.filter((x) => x.status !== "true");
  const since = failing.find((x) => x.since)?.since;
  // The side column is drawn once its reads answered, so that nothing in it moves when one arrives.
  const report = useQuery(getGetMachineIntentReportQueryOptions(m.id));
  const read = useIntent(m.clusterId);
  const layers = useIntentLayers(m.clusterId);
  const side = !health.isPending && !report.isPending && read.state !== "loading" && (read.state !== "declared" || !layers.isPending);
  return (
    <div className="stack">
      {!m.ready && !known && (
        <Alert tone="err" title={`Not ready${since ? ` since ${utc(since)} (${ago(since, now)})` : ""}`}>
          <p>{failing.length ? `Not met: ${failing.map((x) => `${x.source === "talos" ? "Talos" : "Kubernetes"} ${x.type}`).join(", ")}.` : `Stage: ${m.stage}.`}</p>
        </Alert>
      )}
      <div className="grid">
        <div className="stack c8">
          <Card title="Details" actions={<span className="dim">read {ago(m.lastSeenAt, now)} ago</span>}>
            <Details
              two
              items={[
                ["Name", <span className="mono">{m.hostname}</span>],
                [
                  "Talos",
                  <Known known={known} className="mono">
                    {m.versions.talos}
                  </Known>,
                ],
                ["Addresses", <span className="mono">{m.addresses.filter((a) => a !== m.hostname).join(", ") || "—"}</span>],
                [
                  "Kubelet",
                  m.versions.kubelet ? (
                    <Known known={known} className="mono">
                      {m.versions.kubelet}
                    </Known>
                  ) : (
                    "—"
                  ),
                ],
                ["Role", m.role === "controlplane" ? "Control plane" : "Worker"],
                [
                  "Kernel",
                  m.versions.kernel ? (
                    <Known known={known} className="mono">
                      {m.versions.kernel}
                    </Known>
                  ) : (
                    "—"
                  ),
                ],
                [
                  "Ready",
                  <>
                    <KnownStatus tone={m.ready ? "ok" : "crit"} word={m.ready ? "Yes" : "No"} known={known} />
                    {m.stage !== "running" && <span className="dim"> · {m.stage}</span>}
                  </>,
                ],
                ["Extensions", m.versions.extensions.length ? <span className="mono">{m.versions.extensions.map((e) => `${e.name} ${e.version}`).join(", ")}</span> : "none"],
                [
                  "Cluster",
                  cluster ? (
                    <>
                      <Link to={`/clusters/${m.clusterId}`}>{cluster.name}</Link>
                      <span className="dim"> · {cluster.attachment.mode}</span>
                    </>
                  ) : (
                    <span className="mono">{m.clusterId}</span>
                  ),
                ],
                [
                  "Up",
                  m.bootedAt ? (
                    <span>
                      {ago(m.bootedAt, now)} · <span className="mono">since {utc(m.bootedAt)}</span>
                    </span>
                  ) : (
                    "—"
                  ),
                ],
                ["Hub id", <span className="mono">{m.id}</span>],
                ["Last report", `${ago(m.lastSeenAt, now)} ago`],
              ]}
            />
          </Card>
          <section className="panel" aria-labelledby="mc-h">
            <div className="ph">
              <Icon name="history" />
              <h2 id="mc-h">Changes on this machine</h2>
            </div>
            <div className="cl-b">
              {/* The cluster is read beside the changes and may answer after them, so the empty
                  sentence does not name it: grown when the name came, a centred line would move.
                  The heading names the cluster. */}
              <Timeline
                label={`Changes on ${m.hostname}`}
                params={params}
                sort={sort}
                onSort={(s) =>
                  setSearch((cur) => {
                    const n = new URLSearchParams(cur);
                    if (s === "-observedAt") {
                      n.delete("sort");
                    } else {
                      n.set("sort", s);
                    }
                    return n;
                  })
                }
                newest={cluster ? newestEnd(cluster) : undefined}
                oldest={cluster ? oldestEnd(cluster) : undefined}
                hideMachine
                height="300px"
                empty={`No change observed on ${m.hostname}.`}
              />
            </div>
          </section>
          <Card title={TERMINAL} icon="terminal" actions={<span className="dim">{TERMINAL_SUB}</span>}>
            <div className="cl-b">
              <Cmds commands={check.commands.map((x) => withFiles(x, loadFiles(m.clusterId)))} label={TERMINAL} />
              {check.withheld.map((w) => (
                <p key={w.placeholder} className="dim withheld">
                  The agent reported the {w.what} <code>{asData(w.value)}</code>, which is not {w.what === "address" ? "an IP address" : "a host name"}: it is not put into a command. Write the
                  machine&apos;s {w.placeholder === "NODE_NAME" ? "node name" : "address"} in place of <code>{w.placeholder}</code> yourself.
                </p>
              ))}
            </div>
          </Card>
        </div>
        {side && (
          <div className="stack c4">
            <Card title="Conditions" actions={failing.length > 0 && <span className="tag crit">{failing.length} not met</span>}>
              <table className="t" aria-label="Conditions of this machine">
                <thead>
                  <tr>
                    <th>Condition</th>
                    <th>State</th>
                    <th>Since</th>
                  </tr>
                </thead>
                <tbody>
                  {!conds.length ? (
                    <tr key="empty">
                      <td colSpan={3} className="empty">
                        {health.data ? "No condition names this machine." : health.isError ? "The hub did not answer." : "Loading…"}
                      </td>
                    </tr>
                  ) : (
                    conds.map((x, n) => {
                      const w = conditionWord(x.status, health.data?.status);
                      return (
                        <tr key={`${x.source}:${x.type}:${n}`} className={known ? undefined : rowTone(w.tone)} data-row>
                          <td title={x.message}>
                            {x.source === "talos" ? "Talos" : "Kubernetes"} · <span className="mono">{x.type}</span>
                          </td>
                          <td>
                            <KnownStatus tone={w.tone} word={w.word} known={known} />
                          </td>
                          <td className="mono">{x.status !== "true" && x.since ? utc(x.since).slice(5, 16) : <span className="dim">—</span>}</td>
                        </tr>
                      );
                    })
                  )}
                </tbody>
              </table>
            </Card>
            <Reaches m={m} read={read} items={layers.data?.items ?? []} unread={layers.isError && !layers.data} />
            <Declared m={m} q={report} intent={read.state === "declared" ? read.intent : undefined} />
          </div>
        )}
      </div>
    </div>
  );
}

/** How the machine stands against the declared configuration, path by path. */
function Declared({ m, q, intent }: { m: Machine; q: { data?: IntentReport; isError: boolean }; intent: ClusterIntent | undefined }) {
  const r = q.data;
  const only = r?.unnamedExtra ?? 0;
  const note =
    !r || r.comparison === "none"
      ? q.isError
        ? "The hub did not answer."
        : r
          ? "Not compared yet."
          : "Loading…"
      : r.paths?.length
        ? ""
        : only
          ? `${plural(only, "field")} only this machine has; its agent does not name them.`
          : // A whole configuration's report names only what does not match.
            intent?.form === "whole" || intent?.form === "settings"
            ? "Nothing on it differs."
            : "No path of the declared configuration reaches it.";
  return (
    <Card
      title={<>Declared configuration {r?.intentVersion && <span className="sub mono">v{r.intentVersion}</span>}</>}
      actions={<Link to={`/clusters/${m.clusterId}/intent`}>Open</Link>}
      footer={r?.comparison === "outdated" && "Compared to an older version."}
    >
      <table className="t" aria-label="Paths on this machine">
        <colgroup>
          <col />
          <col style={{ width: "104px" }} />
        </colgroup>
        <tbody>
          {note || !r ? (
            <tr key="note">
              <td className="empty">{note}</td>
            </tr>
          ) : (
            r.paths.map((p) => {
              const s = shown(p.state);
              return (
                <tr key={`${p.document} ${p.path}`} data-row title={p.message}>
                  <td className="mono wrap">
                    {p.document === "v1alpha1" ? p.path : `${p.document}: ${p.path}`}
                    {p.message && <small className="sub2">{p.message}</small>}
                    {p.state === "extra" && p.talosDefault && <small className="sub2">No setting names it: the next apply puts Talos&apos;s default back.</small>}
                  </td>
                  <td className="r">
                    <Status tone={s.tone} word={s.word} />
                  </td>
                </tr>
              );
            })
          )}
        </tbody>
      </table>
    </Card>
  );
}

/** The parts of the declared configuration that reach the machine, the narrowest last. */
function Reaches({ m, read, items, unread }: { m: Machine; read: IntentRead; items: IntentLayer[]; unread: boolean }) {
  const parts = inOrder(items).filter((l) => reaches(l.target, m, l.matched) !== "no");
  const rows: [string, string][] =
    read.state !== "declared"
      ? []
      : [
          ...(read.intent.patches ? [["Common", "all machines"] as [string, string]] : []),
          ...parts.map((l): [string, string] => [l.target.kind === "machine" ? "This machine" : l.target.kind === "role" ? roleWords(m.role, true) : targetWords(l.target), `${l.target.kind} layer`]),
        ];
  return (
    <Card
      title={
        <>
          Patches <span className="sub">what reaches this machine</span>
        </>
      }
      footer={
        <Link className="btn sm" to={`/machines/${m.id}/patches?patch`}>
          <Icon name="plus" />
          Patch this machine
        </Link>
      }
    >
      <table className="t" aria-label="Patches that reach this machine">
        <tbody>
          {read.state !== "declared" ? (
            <tr key="note">
              <td className="empty">{read.state === "none" ? "Nothing is declared for this cluster." : read.state === "loading" ? "Loading…" : "The hub did not answer."}</td>
            </tr>
          ) : (
            <>
              {rows.map(([k, v]) => (
                <tr key={k} data-row>
                  <td>
                    <b>{k}</b>
                  </td>
                  <td className="dim">{v}</td>
                </tr>
              ))}
              {!parts.length && (
                <tr key="none">
                  <td colSpan={2} className="dim">
                    {unread ? "The hub did not answer." : "No layer for the role, a label or this machine."}
                  </td>
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </Card>
  );
}
