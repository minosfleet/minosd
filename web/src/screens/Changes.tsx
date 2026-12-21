// The changes the agents observed across the fleet, newest first, paged by
// the server. A cluster is named in the filter by its name and found through
// the API. Where the agents did not watch, the timeline says so.

import { useQuery } from "@tanstack/react-query";
import { useCallback, useState } from "react";
import { useSearchParams } from "react-router";

import { getListClustersQueryOptions } from "../api/gen/minosd";
import { ChangeSort, type ListChangesParams } from "../api/gen/minosd.schemas";
import { parseChangeFilter } from "../lib/filters";
import { fleetNewestEnd, fleetOldestEnd, newestEnd, oldestEnd } from "../lib/timeline";
import { FilterBar, NoMatch, useUrlFilter } from "../ui/filter";
import { useClusterNames } from "../ui/names";
import { sentence, useFleetEmpty } from "../ui/observed";
import { changeSorts, Timeline } from "../ui/Timeline";
import { PageHeader } from "../ui/page";
import "../styles/changes.css";

const chips = [
  { label: "All", q: "" },
  { label: "Modified", q: "kind:modified" },
  { label: "Added", q: "kind:added" },
  { label: "Removed", q: "kind:removed" },
];

export default function Changes() {
  const [search, setSearch] = useSearchParams();
  const filter = useUrlFilter();
  const sortParam = search.get("sort") ?? "-observedAt";
  const sort = (changeSorts.includes(sortParam) ? sortParam : "-observedAt") as ChangeSort;
  const names = useClusterNames();

  const parsed = parseChangeFilter(filter.q);
  const typed = parseChangeFilter(filter.text);
  const clusterName = parsed.params?.clusterName;
  // A cluster named in the filter is found through the API by its name.
  const named = useQuery({ ...getListClustersQueryOptions({ name: [clusterName ?? ""], pageSize: 1 }), enabled: Boolean(clusterName) });
  const cluster = clusterName ? named.data?.items[0] : undefined;
  const unknown = clusterName && named.data && !cluster ? `no cluster is named ${clusterName}` : undefined;
  // Clusters whose agent stopped reporting: their recent changes are not known.
  const silent = useQuery({ ...getListClustersQueryOptions({ attachmentState: ["disconnected"], pageSize: 20 }), enabled: !clusterName });

  // The timeline keys its reads by the text of these, so a new object each
  // render reads nothing again.
  const p = parsed.params;
  const params: Omit<ListChangesParams, "pageSize" | "cursor" | "sort"> = {
    ...(p?.q ? { q: p.q } : {}),
    ...(p?.kind ? { kind: p.kind } : {}),
    ...(p?.pathPrefix ? { pathPrefix: p.pathPrefix } : {}),
    ...(cluster ? { clusterId: [cluster.id] } : {}),
  };
  // What is typed counts at once: rows of the last valid filter are not shown under one that is not.
  const ready = !typed.error && !parsed.error && (!clusterName || Boolean(cluster));

  const [loaded, setLoaded] = useState<{ n: number; more: boolean } | null>(null);
  const onLoaded = useCallback((n: number, more: boolean) => setLoaded({ n, more }), []);
  const empty = useFleetEmpty(!filter.q && loaded?.n === 0, "No change observed yet.");

  return (
    <>
      <PageHeader title="Changes" facts={`${cluster ? `in ${cluster.name}` : "across the fleet"}, as the agents observed them`} />
      <section className="panel tlp">
      <FilterBar
        label="Filter changes"
        placeholder="path, cluster:prod-eu-core, kind:modified"
        filter={filter}
        error={typed.error ?? parsed.error ?? unknown}
        chips={chips}
        loaded={loaded}
      />
      <Timeline
        label="Changes"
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
        newest={cluster ? newestEnd(cluster) : fleetNewestEnd(silent.data?.items ?? [], Boolean(silent.data?.nextCursor))}
        oldest={cluster ? oldestEnd(cluster) : fleetOldestEnd()}
        showCluster={!cluster}
        clusterNames={names}
        enabled={ready}
        disabledText={typed.error || parsed.error || unknown ? undefined : named.isError ? "The hub did not answer." : "Looking the cluster up…"}
        height="calc(100vh - 280px)"
        empty={filter.q ? <NoMatch things="changes" filter={filter} /> : sentence(empty)}
        onLoaded={onLoaded}
      />
      </section>
    </>
  );
}
