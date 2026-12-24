// The frame of a cluster's pages: the page header and, on the Overview, the
// cluster's facts. The pages themselves are the cluster's tree in the left
// navigation (shell/clusterTree.ts): each is a screen of its own
// (/clusters/:id, /clusters/:id/machines …; the intent's edit mode is under
// Configuration), loaded on demand; the digits switch between them.
//
// The Overview's header is the cluster's: its name and health, the agent's
// state, the management slider and Remove. Every other page's header is the
// page's own (crumbs "Clusters › <cluster> › <page>", the page's title), and
// the page fills in its badges, its line of facts and its actions from
// anywhere inside it with <PageHead> (portals into the header), so that the
// state those depend on stays where it is. Everything shown is read from the
// cluster by its agent; nothing here changes the cluster. The management
// slider opens a panel with the owner's command (ui/ManagePanel.tsx).

import { useQuery } from "@tanstack/react-query";
import { Fragment, lazy, Suspense, useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useLocation, useParams, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { getGetClusterQueryOptions } from "../api/gen/minosd";
import type { AgentMode, Cluster } from "../api/gen/minosd.schemas";
import { agentTone, agentWord, healthTone, healthWord, lastKnown, viewState } from "../lib/tone";
import { streamLostAt } from "../lib/stream";
import { ago, count, plural, utc } from "../lib/format";
import { useNow } from "../lib/useNow";
import { clusterTree } from "../shell/clusterTree";
import { useTabKeys } from "../shell/keys";
import { meQuery } from "../shell/session";
import { canOperate, ROLE_WHY } from "../lib/roles";
import { Known, KnownStatus, Status } from "./bits";
import { clusterState, kubernetesVersions } from "./clusterCells";
import { readFailureWords } from "../lib/readfailure";
import { ManageSwitch, switchable } from "./ManageSwitch";
import { RowMenu } from "./menu";
import { HeadSlots, type Head, type TrailCrumb } from "./head";
import { PageHeader, StateBadge, type Crumb } from "./page";

// The panel of the management switch, loaded when first opened; its address is ?manage=on or ?manage=off.
const ManagePanel = lazy(() => import("./ManagePanel"));

/** A cluster's page: the frame, and the page's content once the cluster is read. */
export function ClusterFrame({ children }: { children(c: Cluster): ReactNode }) {
  const { id = "" } = useParams();
  const base = `/clusters/${id}`;
  const cluster = useQuery(getGetClusterQueryOptions(id));
  const c = cluster.data;
  const rest = useLocation().pathname.slice(base.length);
  const tree = clusterTree(c?.attachment.mode === "manage");
  // Named before the cluster is read, so that the title does not change when it arrives.
  const page = clusterTree(true).find((t) => t.holds(rest));
  const overview = !page || page.slug === "";
  // The cluster's own actions (the management slider, Remove) are on its Overview and on its Attachment page, where its mode is.
  const own = overview || page.slug === "/attachment";
  const me = useQuery(meQuery());
  const [badgeEl, setBadgeEl] = useState<HTMLElement | null>(null);
  const [factsEl, setFactsEl] = useState<HTMLElement | null>(null);
  const [actsEl, setActsEl] = useState<HTMLElement | null>(null);
  const [named, setNamed] = useState<{ title?: string; trail?: TrailCrumb[] } | undefined>(undefined);
  const head = useMemo<Head>(() => ({ badge: badgeEl, facts: factsEl, actions: actsEl, name: setNamed }), [badgeEl, factsEl, actsEl]);
  useTabKeys(
    tree.map((t) => base + t.slug),
    Math.max(0, tree.findIndex((t) => t === page)),
  );
  const now = useNow();
  const [search, setSearch] = useSearchParams();
  const m = search.get("manage");
  const towards: AgentMode | undefined = m === "on" ? "manage" : m === "off" ? "observe" : undefined;
  const setTowards = useCallback(
    (to: AgentMode | undefined) =>
      setSearch(
        (cur) => {
          const n = new URLSearchParams(cur);
          n.delete("manage");
          if (to) {
            n.set("manage", to === "manage" ? "on" : "off");
          }
          return n;
        },
        { replace: true },
      ),
    [setSearch],
  );
  const closePanel = useCallback(() => setTowards(undefined), [setTowards]);
  // What the agent reported is last known when its cluster is not connected.
  const known = c?.observed ? lastKnown(viewState(c.attachment), c.attachment.lastSeenAt, now) : undefined;
  // The browser tab names the page and the cluster (the shell names the fleet's screens).
  const pageTitle = named?.title ?? (overview ? undefined : page?.title);
  const name = c?.name;
  useEffect(() => {
    document.title = [pageTitle, name ?? (pageTitle ? undefined : "Cluster"), "minosd"].filter(Boolean).join(" · ");
  }, [pageTitle, name]);

  // A read that fails while the cluster is already shown keeps the screen: a
  // dialog open on it (a secret shown once, a confirmation) is not taken
  // away by a read in the background. The failure is said in a line instead.
  if (cluster.isError && !c) {
    return (
      <>
        <PageHeader crumbs={[{ label: "Clusters", to: "/clusters" }]} title="Cluster" />
        <section className="panel">
          <p className="note">
            {cluster.error instanceof ApiError && cluster.error.status === 404
              ? "Cluster not found. Its record may have been deleted."
              : cluster.error instanceof ApiError && cluster.error.status === 403
                ? "You don't have access to this cluster. Ask an admin to assign you a role."
                : `Couldn't load the cluster: ${cluster.error.message}.`}{" "}
            <Link to="/clusters">View clusters</Link>.
          </p>
        </section>
      </>
    );
  }

  return (
    <>
      <PageHeader
        frame={overview ? "all" : "name"}
        crumbs={c ? crumbs(c, base, overview ? "Overview" : (page?.title ?? ""), named?.trail ?? []) : []}
        title={named?.title ?? (overview ? (c?.name ?? "Cluster") : (page?.title ?? ""))}
        badge={
          <>
            {overview && c && (
              <>
                {/* The cluster's one state, as in the clusters list: its agent's when the agent is not connected, beside the health it last reported. */}
                {viewState(c.attachment) === "connected" || c.attachment.state === "pending" ? (
                  <StateBadge tone={healthTone(c.observed?.health)} word={healthWord(c.observed?.health)} known={known} full />
                ) : (
                  <StateBadge tone={clusterState(c).tone} word={clusterState(c).word} />
                )}
                <span className="sub">
                  {viewState(c.attachment) === "connected" || c.attachment.state === "pending" || !c.observed ? (
                    <>
                      <Status tone={agentTone(c.attachment.state)} word={agentWord(c.attachment.state)} />
                    </>
                  ) : (
                    <KnownStatus tone={healthTone(c.observed.health)} word={healthWord(c.observed.health)} known={known} full />
                  )}
                </span>
              </>
            )}
            <span className="slot" ref={setBadgeEl} />
          </>
        }
        facts={overview ? undefined : <span ref={setFactsEl} />}
        actions={
          <span className="slot" ref={setActsEl}>
            {own && (
              <>
                {c && <ManageSwitch c={c} onOpen={setTowards} />}
                {/* Remove is in the cluster's menu, as in the clusters list, away from the switch; its wizard is on the Clusters screen. */}
                {!me.isPending && c && (
                  <RowMenu
                    label={`Actions for ${c.name}`}
                    items={[
                      canOperate(me.data, id)
                        ? { label: c.attachment.state === "detached" ? "Delete record…" : "Detach…", danger: true, to: `/clusters?wizard=remove&cluster=${encodeURIComponent(id)}` }
                        : { label: c.attachment.state === "detached" ? "Delete record…" : "Detach…", why: ROLE_WHY.remove },
                    ]}
                  />
                )}
              </>
            )}
          </span>
        }
      />
      {overview && <FactsRow c={c} known={known} now={now} />}
      {/* What the agent reported is not current: said on every tab that shows it, but the overview (its header says it),
          Attachment (it is about the agent) and the record of changes (its own marker says where observation stops). */}
      {c && !overview && !said.has(page?.slug ?? "") && <AwayStrip c={c} now={now} />}
      {c && cluster.isError && (
        <p className="note stale" role="status">
          {cluster.error instanceof ApiError && cluster.error.status === 404
            ? "Cluster record deleted. The data shown is no longer updated."
            : `Couldn't refresh the cluster: ${cluster.error.message}. Data may be out of date.`}
        </p>
      )}
      {/* Keyed by the cluster: nothing a tab holds (an issued token, an open confirmation) moves to another cluster with the address. */}
      {c && (
        <HeadSlots.Provider value={head}>
          <Fragment key={c.id}>{children(c)}</Fragment>
        </HeadSlots.Provider>
      )}
      {c && towards && switchable(c) && (
        <Suspense fallback={null}>
          <ManagePanel c={c} to={towards} onClose={closePanel} />
        </Suspense>
      )}
    </>
  );
}
/** The tabs that say themselves that the agent is away. */
const said = new Set(["/attachment", "/history", "/changes"]);

/** Clusters › the cluster › the page, and what the page adds after it (the page's crumb then leads to the page). */
function crumbs(c: Cluster, base: string, page: string, trail: TrailCrumb[]): Crumb[] {
  const slug = clusterTree(true).find((t) => t.title === page)?.slug ?? "";
  return [{ label: "Clusters", to: "/clusters" }, { label: c.name, to: base }, { label: page, to: trail.length ? base + slug : undefined }, ...trail];
}

function FactsRow({ c, known, now }: { c: Cluster | undefined; known: string | undefined; now: number }) {
  const o = c?.observed;
  const items: [string, React.ReactNode][] = [
    ["Talos", o ? <Known known={known} className="mono">{o.talosVersions.join(", ")}</Known> : "—"],
    ["Kubernetes", o && kubernetesVersions(o).length ? <Known known={known} className="mono">{kubernetesVersions(o).join(", ")}</Known> : "—"],
    // The split in short beside the count, whole in its title: a label this long was cut in a cell.
    [
      "Machines",
      o ? (
        <>
          <Known known={known}>{`${count(o.machines.ready)} of ${count(o.machines.total)} ready`}</Known>{" "}
          <span className="dim" title={`${plural(o.machines.controlPlane, "control plane")}, ${plural(o.machines.worker, "worker")}`}>
            · {count(o.machines.controlPlane)} + {count(o.machines.worker)}
          </span>
        </>
      ) : (
        "—"
      ),
    ],
    ["Last seen", c?.attachment.lastSeenAt ? `${ago(c.attachment.lastSeenAt, now)} ago` : "—"],
    ["Attached", c?.attachment.attachedAt ? utc(c.attachment.attachedAt) : "—"],
  ];
  return (
    <div className="facts" data-frame>
      {items.map(([k, v]) => (
        <div key={k}>
          <small>{k}</small>
          <b>{c ? v : "…"}</b>
        </div>
      ))}
    </div>
  );
}

/**
 * One line on a cluster tab when what it shows is not current: the agent
 * is silent, gone or detached, or this tab lost the hub. With the time of
 * the last report, in UTC and as an age, so a view that matched an hour
 * ago is not read as matching now.
 */
export function AwayStrip({ c, now }: { c: Cluster; now: number }) {
  const state = c.attachment.state;
  const at = c.attachment.lastSeenAt;
  const lost = streamLostAt();
  const failure = viewState(c.attachment) === "cannotRead" ? c.attachment.readFailure : undefined;
  if (failure) {
    return (
      <p className="note stale away" role="status">
        <b>Agent can&apos;t read the cluster</b> · since {utc(failure.since)} ({ago(failure.since, now)} ago): {readFailureWords(failure.reason).what}.
        {at ? <> Data last updated {utc(at)}.</> : " No data yet."}
      </p>
    );
  }
  if (state === "pending" || (state === "connected" && lost === undefined)) {
    return null;
  }
  const what =
    state === "connected"
      ? "Can't connect to minosd"
      : state === "stale"
        ? "Agent not responding"
        : state === "detached"
          ? "Detached"
          : "Agent disconnected";
  const since = state === "connected" ? new Date(lost ?? now).toISOString() : at;
  return (
    <p className="note stale away" role="status">
      <b>{what}</b>
      {since ? (
        <>
          {" "}
          · {state === "connected" ? "since" : "last seen"} {utc(since)} ({ago(since, now)} ago)
        </>
      ) : null}
      . Data may be out of date.
    </p>
  );
}
