// The frame of a machine's screens: the page header (crumbs, its name and
// state, its role and cluster, the button and the ⋮ menu that patch it, key
// p), and the tabs: the machine (/machines/<id>)
// and the patches that reach it (/machines/<id>/patches), each a screen of
// its own. Patching opens the panel of the machine's own layer on the
// Patches tab (?patch).

import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link, NavLink, useNavigate, useParams, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { getGetClusterQueryOptions, getGetMachineQueryOptions } from "../api/gen/minosd";
import type { Cluster, Machine } from "../api/gen/minosd.schemas";
import { lastKnown, machineTone, viewState } from "../lib/tone";
import { ago } from "../lib/format";
import { useNow } from "../lib/useNow";
import { useScreenKey, useTabKeys } from "../shell/keys";
import { PageHeader, StateBadge } from "./page";
import { RowMenu } from "./parts";

export function MachineFrame({ tab, children }: { tab: "" | "patches"; children(m: Machine, c: Cluster | undefined, known: string | undefined): ReactNode }) {
  const { id = "" } = useParams();
  const machine = useQuery(getGetMachineQueryOptions(id));
  const m = machine.data;
  const cluster = useQuery({ ...getGetClusterQueryOptions(m?.clusterId ?? ""), enabled: Boolean(m) });
  const now = useNow();
  const base = `/machines/${id}`;
  useTabKeys([base, `${base}/patches`], tab === "patches" ? 1 : 0);
  const navigate = useNavigate();
  const [search] = useSearchParams();
  const patching = tab === "patches" && search.has("patch");
  // The panel lives on the Patches tab: from the other tab the address moves there with it.
  const patch = () => navigate(`${base}/patches?patch`, { replace: tab === "patches" });
  const c0 = cluster.data;
  useScreenKey("p", patch, { enabled: Boolean(m && c0) && !patching });

  // A read that fails while the machine is already shown keeps the screen: a
  // patch being typed is not taken away by a read in the background. The
  // failure is said in a line instead.
  if (machine.isError && !m) {
    return (
      <>
        <PageHeader crumbs={[{ label: "Machines", to: "/machines" }]} title="Machine" />
        <section className="panel">
          <p className="note">
            {machine.error instanceof ApiError && machine.error.status === 404
              ? "The hub has no machine with this id: its cluster's agent no longer reports it, or the cluster was removed from the hub."
              : machine.error instanceof ApiError && machine.error.status === 403
                ? "You have no access to this machine's cluster: an admin of this hub gives roles."
                : `The hub did not answer: ${machine.error.message}.`}{" "}
            <Link to="/machines">Open the machines list</Link>.
          </p>
        </section>
      </>
    );
  }
  const c = cluster.data;
  const unread = cluster.isError && (cluster.error instanceof Error ? cluster.error.message : "no answer");
  // Grey, as last known, unless the machine's cluster is known to be connected.
  const known = m ? lastKnown(c ? viewState(c.attachment) : "", m.lastSeenAt, now) : undefined;
  return (
    <>
      <PageHeader
        crumbs={
          m && c
            ? [
                { label: "Clusters", to: "/clusters" },
                { label: c.name, to: `/clusters/${m.clusterId}` },
                { label: "Machines", to: `/clusters/${m.clusterId}/machines` },
                ...(tab === "patches" ? [{ label: m.hostname, to: base }, { label: "Patches" }] : [{ label: m.hostname }]),
              ]
            : []
        }
        title={m?.hostname ?? "Machine"}
        facts={
          m ? (
            <>
              {m.addresses.some((a) => a !== m.hostname) && <span className="mono">{m.addresses.filter((a) => a !== m.hostname).join(", ")} · </span>}
              reported {ago(m.lastSeenAt, now)} ago
            </>
          ) : (
            ""
          )
        }
        badge={
          m && (
            <>
              <StateBadge tone={machineTone(m)} word={m.ready ? "ready" : m.stage === "running" ? "not ready" : m.stage} known={known} />
              <span className="sub">{m.role === "controlplane" ? "control plane" : "worker"}</span>
              {/* Shown once read, so that nothing in the heading moves. */}
              <span className="sub">
                in{" "}
                <Link className="cl" to={`/clusters/${m.clusterId}`}>
                  {c?.name ?? m.clusterId}
                </Link>
              </span>
            </>
          )
        }
        actions={
          m &&
          c && (
            <>
              <button type="button" className="btn" aria-keyshortcuts="p" onClick={patch}>
                Patch this machine <kbd aria-hidden="true">p</kbd>
              </button>
              <RowMenu label="Actions" items={[{ label: "Patch this machine…", onSelect: patch }]} />
            </>
          )
        }
      />
      <nav className="tabs" aria-label="Machine sections">
        <NavLink to={base} end aria-keyshortcuts="1" title="Press 1">
          Overview
        </NavLink>
        <NavLink to={`${base}/patches`} aria-keyshortcuts="2" title="Press 2">
          Patches
        </NavLink>
      </nav>
      {m && machine.isError && (
        <p className="note stale" role="status">
          {machine.error instanceof ApiError && machine.error.status === 404
            ? "The hub no longer has this machine: its cluster's agent no longer reports it, or the cluster was removed from the hub. What is shown is the last read."
            : `The hub did not answer the last read (${machine.error.message}): what is shown may be out of date.`}
        </p>
      )}
      {!m ? (
        <section className="panel">
          <p className="note dim">Loading…</p>
        </section>
      ) : tab === "patches" && !c && unread ? (
        <section className="panel">
          <p className="note">The hub did not answer for this machine&apos;s cluster: {unread}.</p>
        </section>
      ) : (
        children(m, c, known)
      )}
    </>
  );
}
