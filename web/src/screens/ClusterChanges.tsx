// What changed in a cluster, as its agent observed it, with the ends of the
// record said out loud.

import { useMemo } from "react";
import { useSearchParams } from "react-router";

import type { ChangeSort, Cluster } from "../api/gen/minosd.schemas";
import { newestEnd, oldestEnd } from "../lib/timeline";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { useClusterMachines } from "../ui/clusterMachines";
import { changeSorts, Timeline } from "../ui/Timeline";
import "../styles/changes.css";

export default function ClusterChanges() {
  return <ClusterFrame>{(c) => <Changes c={c} />}</ClusterFrame>;
}

function Changes({ c }: { c: Cluster }) {
  const [search, setSearch] = useSearchParams();
  const all = useClusterMachines(c.id, Boolean(c.observed));
  const sortParam = search.get("sort") ?? "-observedAt";
  const sort = (changeSorts.includes(sortParam) ? sortParam : "-observedAt") as ChangeSort;
  const params = useMemo(() => ({ clusterId: [c.id] }), [c.id]);
  return (
    <section className="panel tlp">
    <PageHead facts="seen by the agent, newest first" />
    <Timeline
      label={`Changes in ${c.name}`}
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
      newest={newestEnd(c)}
      oldest={oldestEnd(c)}
      hostnames={all.hostnames}
      height="calc(100vh - 380px)"
      empty={c.observed ? "The agent has observed no change yet." : "Nothing is observed until the agent reports."}
    />
    </section>
  );
}
