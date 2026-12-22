// Names for ids. A change, a machine and an audit entry name their cluster
// or machine by id only, so the screens look the names up through the API:
// the first page of clusters (read once and shared), and for anything not
// on it, the object itself. Only rows in the page ask, so a long list asks
// for at most the ids it shows.

import { ApiError } from "../api/fetcher";
import { useQuery } from "@tanstack/react-query";
import { useMemo, type ReactNode } from "react";
import { Link } from "react-router";

import { getGetClusterQueryOptions, getGetMachineQueryOptions, getListClustersQueryOptions } from "../api/gen/minosd";
import { viewState } from "../lib/tone";

/** Names change seldom; a live event about an object reads it again anyway. */
const NAMES_STALE = 5 * 60_000;

/** The first page of clusters as a map from id to name; undefined while it loads. */
export function useClusterNames(): Map<string, string> | undefined {
  const q = useQuery({ ...getListClustersQueryOptions({ pageSize: 200 }), staleTime: NAMES_STALE });
  return useMemo(() => (q.data ? new Map(q.data.items.map((c) => [c.id, c.name])) : undefined), [q.data]);
}

/**
 * The first page of clusters as a map from id to the state of its agent;
 * undefined while it loads. The same read as the names: a live event about
 * a cluster reads it again, whatever its age.
 */
export function useClusterStates(): Map<string, string> | undefined {
  const q = useQuery({ ...getListClustersQueryOptions({ pageSize: 200 }), staleTime: NAMES_STALE });
  return useMemo(() => (q.data ? new Map(q.data.items.map((c) => [c.id, viewState(c.attachment)])) : undefined), [q.data]);
}

/**
 * Renders children with the state of a cluster's agent: from the first page
 * of clusters, or, for a cluster not on it, from the cluster itself (the
 * read ClusterLink makes); undefined while neither has answered.
 */
export function ClusterState({ id, states, children }: { id: string; states: Map<string, string> | undefined; children: (state: string | undefined) => ReactNode }) {
  const known = states?.get(id);
  const q = useQuery({ ...getGetClusterQueryOptions(id), enabled: states !== undefined && !known, staleTime: NAMES_STALE });
  return <>{children(known ?? (q.data ? viewState(q.data.attachment) : undefined))}</>;
}

/**
 * Whether the first page of clusters has answered, with names or with an
 * error: a screen whose layout changes with the names waits for this before
 * it draws them, so that nothing moves when they arrive.
 */
export function useClusterNamesRead(): boolean {
  const q = useQuery({ ...getListClustersQueryOptions({ pageSize: 200 }), staleTime: NAMES_STALE });
  return q.isSuccess || q.isError;
}

/** A link to a cluster, by its name. */
export function ClusterLink({ id, names, suffix = "" }: { id: string; names: Map<string, string> | undefined; suffix?: string }) {
  const known = names?.get(id);
  const q = useQuery({ ...getGetClusterQueryOptions(id), enabled: names !== undefined && !known, staleTime: NAMES_STALE });
  const name = known ?? q.data?.name;
  // A binding may still name a cluster that was removed from the hub: said, not linked.
  if (!name && q.error instanceof ApiError && q.error.status === 404) {
    return (
      <span className="dim" title={id}>
        a removed cluster
      </span>
    );
  }
  return (
    <Link className="cl" to={`/clusters/${id}${suffix}`} title={name ? undefined : id}>
      {name ?? <span className="mono dim">{id}</span>}
    </Link>
  );
}

/** A link to a machine, by its hostname. */
export function MachineLink({ id, hostnames }: { id: string; hostnames?: Map<string, string> }) {
  const known = hostnames?.get(id);
  const q = useQuery({ ...getGetMachineQueryOptions(id), enabled: !known, staleTime: NAMES_STALE });
  const name = known ?? q.data?.hostname;
  return (
    <Link className="cl" to={`/machines/${id}`} title={name ? undefined : id}>
      {name ?? <span className="mono dim">{q.error instanceof ApiError && q.error.status === 404 ? "gone" : id}</span>}
    </Link>
  );
}

/** How many characters of a name's end stay in sight however narrow its cell. */
export const NAME_TAIL = 12;

/**
 * A name that is cut in the middle when its cell is too narrow: the start
 * gives way first, the last characters stay, so names that share a long
 * prefix stay apart. The text is the whole name, so its accessible name is
 * too; the whole name shows on hover and, for a long one, on focus.
 */
export function MidName({ name }: { name: string }) {
  // A short name is cut at its end like any text: no tail to keep apart.
  const cut = name.length > 20 ? name.length - NAME_TAIL : name.length;
  return (
    <span className="mid" title={name} data-full={name.length > 20 ? name : undefined}>
      <span className="head">{name.slice(0, cut)}</span>
      <span className="tail">{name.slice(cut)}</span>
    </span>
  );
}
