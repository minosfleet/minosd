// The fleet overview: four summary cards, the alerts across the fleet with
// the next step of each, and the clusters, worst first; with nothing wrong,
// a calm line in place of the alerts. The recent changes close the page.
//
// The contract has no fleet summary yet, so the counts are made from the
// first page of clusters (up to 200, the largest page the API gives); when
// there are more, the screen says so. Styles in styles/fleet.css.

import { useQuery } from "@tanstack/react-query";
import { useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router";

import { getListChangesQueryOptions, getListClustersQueryOptions } from "../api/gen/minosd";
import type { Change, ChangeKind, Cluster } from "../api/gen/minosd.schemas";
import { fleetIssues, isLive, viewState, type Issue, type IssueKind, type Tone } from "../lib/attention";
import { ago, count, minorLine, plural } from "../lib/format";
import { membershipWords } from "../lib/membership";
import { useNow } from "../lib/useNow";
import { Icon, type IconName } from "../shell/icons";
import { useListKeys } from "../shell/keys";
import { meQuery } from "../shell/session";
import "../styles/fleet.css";
import { Value } from "../ui/bits";
import { clusterTint, KubernetesCell, LabelChips, ModeBox, ReadyCell, Reported, StateCell, TalosCell, useAgentBehind } from "../ui/clusterCells";
import { NO_CLUSTER, NOT_OBSERVED, sentence, useFleetEmpty } from "../ui/observed";
import { PageHeader, StateBadge } from "../ui/page";
import { Card } from "../ui/parts";
import { Gated } from "../ui/gated";
import { canAttach, ROLE_WHY } from "../lib/roles";
import { MidName } from "../ui/names";

const FLEET_PAGE = 200;
/** The alerts shown, and a row that says how many more. */
const ALERT_ROWS = 9;
/** The clusters shown here, worst first; the list has the rest. */
const CLUSTER_ROWS = 15;
/** The recent changes shown, as many as the room kept for them (.chg). */
const RECENT_CHANGES = 10;

const toneWord: Record<Tone, string> = { crit: "Critical", warn: "Warning", acc: "Info", off: "Info" };
/** What happened to a path. */
const kindWord: Record<ChangeKind, string> = { added: "Added", removed: "Removed", modified: "Modified" };

const toneBadge: Record<Tone, string> = { crit: "crit", warn: "warn", acc: "acc", off: "off" };

/** Where the next step of an issue is taken, and its button's words. */
function nextStep(i: Issue): [string, string] {
  const at = `/clusters/${i.cluster.id}`;
  const by: Partial<Record<IssueKind, [string, string]>> = {
    "agent-silent": [`${at}/attachment`, "View agent"],
    "agent-offline": [`${at}/attachment`, "View agent"],
    "cannot-read": [`${at}/attachment`, "View agent"],
    "not-ready": [`${at}/machines`, "View machines"],
    "mixed-versions": [`${at}/machines`, "View machines"],
    waiting: [`/clusters?wizard=connect&cluster=${i.cluster.id}`, "Attach"],
    "went-back": [`${at}/upgrades`, "View upgrades"],
  };
  return by[i.kind] ?? (i.to ? [i.to.path, i.to.text] : [at, "View cluster"]);
}

/** The order of a cluster's state, worst first. */
const worst: Record<string, number> = { "hl-err": 0, hl: 1 };

export default function Overview() {
  const now = useNow();
  const [since] = useState(() => new Date(Math.floor((Date.now() - 86_400_000) / 60_000) * 60_000).toISOString());
  const clusters = useQuery(getListClustersQueryOptions({ pageSize: FLEET_PAGE }));
  const changes24 = useQuery(getListChangesQueryOptions({ since, pageSize: 200 }));
  const recent = useQuery(getListChangesQueryOptions({ sort: "-observedAt", pageSize: RECENT_CHANGES }));

  const list = useMemo(() => clusters.data?.items ?? [], [clusters.data]);
  const loaded = Boolean(clusters.data);
  const partial = Boolean(clusters.data?.nextCursor);
  const issues = useMemo(() => fleetIssues(list), [list]);
  const names = useMemo(() => new Map(list.map((c) => [c.id, c.name])), [list]);
  const machines = list.reduce((n, c) => n + (c.observed?.machines.total ?? 0), 0);
  const plus = partial ? "+" : "";
  const me = useQuery(meQuery());
  const behind = useAgentBehind();

  const changes = <RecentChanges items={recent.data?.items} failed={recent.isError} names={names} now={now} />;
  const table = <ClusterTable clusters={list} partial={partial} now={now} behind={behind} />;
  return (
    <>
      <PageHeader
        title="Overview"
        facts={loaded ? `${plural(list.length, "cluster")}${plus} · ${plural(machines, "machine")}${plus}` : clusters.isError ? "" : ""}
        actions={
          me.isPending ? undefined : canAttach(me.data) ? (
            <Link className="btn primary" to="/clusters?wizard=add">
              <Icon name="plus" />
              Attach cluster
            </Link>
          ) : (
            <Gated why={ROLE_WHY.attach}>
              <Icon name="plus" />
              Attach cluster
            </Gated>
          )
        }
      />
      <Summary clusters={list} loaded={loaded} partial={partial} changes={changes24.data} behind={behind} />
      {/* What follows is drawn once the clusters are read, so that nothing below the alerts moves when they arrive. */}
      {loaded ? (
        issues.length ? (
          <>
            <Alerts issues={issues} partial={partial} counted={list.length} now={now} />
            {table}
            {changes}
          </>
        ) : (
          <>
            <section className="panel calm">
              <span className="big">
                <Icon name="check" />
              </span>
              <div>
                <h2>No alerts</h2>
                <p>{partial ? `Only the first ${plural(list.length, "cluster")} by name checked` : list.length ? "" : sentence(NO_CLUSTER)}</p>
              </div>
            </section>
            {changes}
            {table}
          </>
        )
      ) : (
        <Card title="Alerts">
          <p className="load">{clusters.isError ? "Couldn't load clusters" : "Loading…"}</p>
        </Card>
      )}
    </>
  );
}

function Summary({ clusters, loaded, partial, changes, behind }: { clusters: Cluster[]; loaded: boolean; partial: boolean; changes?: { items: Change[]; nextCursor?: string } | undefined; behind: (c: Cluster) => string }) {
  const plus = partial ? "+" : "";
  const by = (f: (c: Cluster) => boolean) => clusters.filter(f).length;
  // Health is counted only where it is current: a cluster that is not
  // connected has a last known health, and is counted by its agent's state.
  const health = (h: string) => by((c) => isLive(viewState(c.attachment)) && c.observed?.health === h);
  const silent = by((c) => c.attachment.state === "stale" || c.attachment.state === "disconnected");
  const pending = by((c) => c.attachment.state === "pending");
  const sum = (f: (c: Cluster) => number) => clusters.reduce((n, c) => n + f(c), 0);
  const total = sum((c) => c.observed?.machines.total ?? 0);
  const ready = sum((c) => c.observed?.machines.ready ?? 0);
  const lastKnown = sum((c) => (c.observed && !isLive(viewState(c.attachment)) ? c.observed.machines.total : 0));
  const versions = new Map<string, number>();
  for (const c of clusters) {
    for (const v of c.observed?.talosVersions ?? []) {
      versions.set(v, (versions.get(v) ?? 0) + 1);
    }
  }
  const lines = new Set([...versions.keys()].map(minorLine)).size;
  const mixed = by((c) => (c.observed?.talosVersions.length ?? 0) > 1);
  const old = by((c) => behind(c) !== "");
  // The changes of the last 24 hours, up to the page read, and the
  // clusters they were observed in; "+" where the page did not hold them all.
  const more = changes?.nextCursor ? "+" : "";
  const nChanges = changes ? `${count(changes.items.length)}${more}` : "…";
  const changedIn = new Set(changes?.items.map((c) => c.clusterId)).size;
  // Machines and versions are counted only where an agent reported. Where
  // none of the counted clusters was observed, nothing was counted: those
  // cards show no number, and say why.
  const unobserved = loaded && !clusters.some((c) => c.observed);
  // With no cluster at all there is nothing to count: none, as the Clusters card says.
  const none = unobserved && !partial && !clusters.length;
  const fig = (n: number) => (unobserved && !none ? "—" : v(n));
  const why = useFleetEmpty(
    unobserved,
    partial ? `No agent data in the first ${plural(clusters.length, "cluster")}` : clusters.length ? NOT_OBSERVED : NO_CLUSTER,
  );
  const v = (n: number) => (loaded ? count(n) + plus : "…");
  /** Lines of counts, only once the clusters are read: before, they would state zeros nobody counted. */
  const rows = (r: [number, ReactNode, string?][], all = false) => (loaded ? r.filter(([n], i) => all || i === 0 || n > 0).map(([n, text, tone], i) => <Line key={i} n={n} tone={tone}>{text}</Line>) : null);
  const seen = (r: ReactNode) => (unobserved ? <li className="why">{sentence(why)}</li> : r);

  return (
    <div className="sums">
      <SumCard icon="layers" title="Clusters" to="/clusters" fig={v(clusters.length)}>
        {rows([
          [health("healthy"), "healthy", "ok"],
          [health("degraded"), "degraded", "warn"],
          [health("unhealthy"), "unhealthy", "crit"],
          [silent, "agent not connected", "warn"],
          [pending, "waiting for agent", "off"],
        ])}
      </SumCard>
      <SumCard icon="server" title="Machines" to="/machines" fig={fig(ready)} small={unobserved ? "" : `of ${v(total)} ready`}>
        {seen(
          rows([
            [sum((c) => c.observed?.machines.controlPlane ?? 0), "control planes", undefined],
            [sum((c) => c.observed?.machines.worker ?? 0), "workers", undefined],
            [total - ready, "not ready", "crit"],
            [lastKnown, "with stale data", "warn"],
          ]),
        )}
      </SumCard>
      <SumCard icon="layers" title="Versions" fig={fig(lines)} small={unobserved && !none ? "" : lines === 1 ? "Talos minor version" : "Talos minor versions"}>
        {seen(
          loaded && (
            <>
              {[...versions.entries()]
                .sort((a, b) => b[1] - a[1] || b[0].localeCompare(a[0], "en", { numeric: true }))
                .slice(0, mixed ? 2 : 3)
                .map(([ver, n]) => (
                  <li key={ver}>
                    <b className="mono">{ver}</b>on {plural(n, "cluster")}
                  </li>
                ))}
              {mixed > 0 && <Line n={mixed} tone="warn">{mixed === 1 ? "cluster with mixed versions" : "clusters with mixed versions"}</Line>}
              {old > 0 && <Line n={old} tone="acc">{old === 1 ? "agent update available" : "agent updates available"}</Line>}
            </>
          ),
        )}
      </SumCard>
      <SumCard icon="history" title="Changes" to="/changes" fig={nChanges} small="in last 24 h">
        {changes && changes.items.length > 0 ? (
          <li>
            in <b>{count(changedIn)}{more}</b>
            {changedIn === 1 && !more ? "cluster" : "clusters"}
          </li>
        ) : null}
      </SumCard>
    </div>
  );
}

function SumCard({ icon, title, to, fig, small, children }: { icon: IconName; title: string; to?: string; fig: string; small?: string; children: ReactNode }) {
  return (
    <section className="panel sum" aria-label={title}>
      <div className="st-t">
        <Icon name={icon} />
        {title}
        {to && (
          <Link to={to} aria-label={`View all ${title.toLowerCase()}`}>
            View all
          </Link>
        )}
      </div>
      <div className="fig">
        {/* The words after the figure come with it, so that nothing moves when it is counted. */}
        <b>{fig}</b> {small && fig !== "…" && <small>{small}</small>}
      </div>
      <ul>{children}</ul>
    </section>
  );
}

const lineIcon: Record<string, IconName> = { ok: "circle-check", warn: "triangle-alert", crit: "circle-x", off: "circle", acc: "bot" };

function Line({ n, tone, children }: { n: number; tone?: string | undefined; children: ReactNode }) {
  return (
    <li>
      {tone && (
        <span className={`s st ${tone}`}>
          <Icon name={lineIcon[tone] ?? "circle"} />
        </span>
      )}
      <b>{count(n)}</b> {children}
    </li>
  );
}

function Alerts({ issues, partial, counted, now }: { issues: Issue[]; partial: boolean; counted: number; now: number }) {
  const [cursor, setCursor] = useState(0);
  const shown = issues.slice(0, ALERT_ROWS);
  const crit = issues.filter((i) => i.tone === "crit").length;

  useListKeys({
    move(d) {
      const next = Math.min(shown.length - 1, Math.max(0, cursor + d));
      setCursor(next);
      document.querySelector<HTMLElement>(`#att tr[data-index="${next}"] a`)?.focus();
    },
    open() {
      document.querySelector<HTMLElement>(`#att tr[data-index="${cursor}"] a.btn`)?.click();
    },
  });

  return (
    <Card
      title="Alerts"
      className="alerts"
      actions={
        <>
          <span className={crit ? "tag crit" : "tag warn"}>
            {count(issues.length)}
            {partial ? "+" : ""}
          </span>
          {partial && <span className="dim">first {plural(counted, "cluster")} only</span>}
        </>
      }
    >
      <table className="t" id="att" aria-label="Alerts">
        <thead>
          <tr>
            <th className="sev">Severity</th>
            <th>Alert</th>
            <th className="cl">Cluster</th>
            <th className="since">Last seen</th>
            <th className="go">
              <span className="vh">Action</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {shown.map((i, n) => {
            const [to, verb] = nextStep(i);
            return (
              <tr key={`${i.cluster.id}:${i.kind}:${i.title}`} data-index={n} aria-current={n === cursor || undefined} className={i.tone === "crit" ? "hl-err" : i.tone === "warn" ? "hl" : undefined}>
                <td>
                  <StateBadge tone={toneBadge[i.tone]} word={toneWord[i.tone]} />
                </td>
                <td className="c2">
                  {i.title}
                  {i.detail && <small>{i.detail}</small>}
                </td>
                <td>
                  <Link className="cl" to={`/clusters/${i.cluster.id}`} tabIndex={n === cursor ? 0 : -1}>
                    {i.cluster.name}
                  </Link>
                </td>
                <td>{i.cluster.attachment.lastSeenAt ? `${ago(i.cluster.attachment.lastSeenAt, now)} ago` : <span className="dim">Never</span>}</td>
                <td className="r">
                  <Link className="btn sm" to={to}>
                    {verb}
                    <Icon name="chevron-right" />
                  </Link>
                </td>
              </tr>
            );
          })}
          {issues.length > shown.length && (
            <tr>
              <td colSpan={5} className="dim">
                {count(issues.length - shown.length)} more · <Link to="/clusters?q=health%3Adegraded+health%3Aunhealthy">View clusters</Link>
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Card>
  );
}

/** The clusters worst first, as many as fit here; the list has filters and the rest. */
function ClusterTable({ clusters, partial, now, behind }: { clusters: Cluster[]; partial: boolean; now: number; behind: (c: Cluster) => string }) {
  const rows = [...clusters].sort((a, b) => (worst[clusterTint(a) ?? ""] ?? 2) - (worst[clusterTint(b) ?? ""] ?? 2) || a.name.localeCompare(b.name)).slice(0, CLUSTER_ROWS);
  const more = clusters.length > rows.length || partial;
  return (
    <Card
      title="Clusters"
      actions={
        <Link className="btn sm" to="/clusters">
          View all
          <Icon name="chevron-right" />
        </Link>
      }
      footer={more ? <span data-row>{count(rows.length)} of {count(clusters.length)}{partial ? "+" : ""}</span> : undefined}
    >
      <table className="t rows2" aria-label="Clusters">
        <thead>
          <tr>
            <th className="nm">Name</th>
            <th>State</th>
            <th className="md">Mode</th>
            <th className="ver">Talos</th>
            <th className="ver">Kubernetes</th>
            <th className="rd r">Ready</th>
            <th className="rp">Last seen</th>
            <th>Labels</th>
          </tr>
        </thead>
        <tbody>
          {rows.length ? (
            rows.map((c) => (
              <tr key={c.id} className={clusterTint(c)}>
                <td>
                  <Link className="cl" to={`/clusters/${c.id}`}>
                    <MidName name={c.name} />
                  </Link>
                </td>
                <td>
                  <StateCell c={c} now={now} />
                </td>
                <td>
                  <ModeBox c={c} behind={behind(c)} />
                </td>
                <td>
                  <TalosCell c={c} now={now} />
                </td>
                <td>
                  <KubernetesCell c={c} now={now} />
                </td>
                <td className="r">
                  <ReadyCell c={c} now={now} />
                </td>
                <td>
                  <Reported c={c} now={now} />
                </td>
                <td>
                  <LabelChips labels={c.labels} />
                </td>
              </tr>
            ))
          ) : (
            <tr>
              <td colSpan={8} className="empty">
                {sentence(NO_CLUSTER)}
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </Card>
  );
}

function RecentChanges({ items, failed, names, now }: { items: Change[] | undefined; failed: boolean; names: Map<string, string>; now: number }) {
  const empty = useFleetEmpty(Boolean(items) && !items?.length, "No changes yet");
  return (
    <Card
      title="Recent changes"
      className="chg"
      actions={
        <Link className="btn sm" to="/changes">
          View all
          <Icon name="chevron-right" />
        </Link>
      }
    >
      <table className="t" aria-label="Recent changes">
        <thead>
          <tr>
            <th className="when">Time</th>
            <th className="cl">Cluster</th>
            <th className="path">Path</th>
            <th className="kind">Change</th>
            <th>Before</th>
            <th>After</th>
          </tr>
        </thead>
        <tbody>
          {!items ? (
            <tr>
              <td colSpan={6} className="load">
                {failed ? "Couldn't load changes" : "Loading…"}
              </td>
            </tr>
          ) : !items.length ? (
            <tr>
              <td colSpan={6} className="empty">
                {sentence(empty)}
              </td>
            </tr>
          ) : (
            items.map((c) => (
              <tr key={c.id}>
                <td className="mono">{ago(c.observedAt, now)} ago</td>
                <td>
                  <Link className="cl" to={`/clusters/${c.clusterId}`}>
                    {names.get(c.clusterId) ?? c.clusterId}
                  </Link>
                </td>
                {c.membership ? <td>{`${membershipWords(c.membership)}: ${c.membership.hostname}`}</td> : <td className="mono">{c.path}</td>}
                <td>{kindWord[c.kind]}</td>
                <td>{c.kind === "added" || c.membership ? <span className="dim">—</span> : <Value v={c.before} digestWord="Hidden" />}</td>
                <td>{c.kind === "removed" || c.membership ? <span className="dim">—</span> : <Value v={c.after} digestWord="Hidden" />}</td>
              </tr>
            ))
          )}
        </tbody>
      </table>
    </Card>
  );
}
