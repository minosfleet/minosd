// All machines of one cluster, read page by page, for what needs every one
// of them at once: the versions of a cluster, the hostnames of its
// changes. At most MAX_PAGES
// pages are read; past that the screen says the list is partial.

import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { getListClusterMachinesQueryKey, listClusterMachines } from "../api/gen/minosd";
import type { Machine } from "../api/gen/minosd.schemas";

const PAGE = 200;
const MAX_PAGES = 5;

export interface ClusterMachines {
  machines: Machine[];
  hostnames: Map<string, string>;
  /** More machines exist than were read. */
  partial: boolean;
  /** Machines were read, and are kept when a later read fails. Settled and not loaded: the hub did not answer. */
  loaded: boolean;
  /** Why the last read failed. */
  error: unknown;
  /** Read, or failed to be read: nothing more will come of this read. */
  settled: boolean;
}

export function useClusterMachines(clusterId: string, enabled = true): ClusterMachines {
  const q = useQuery({
    queryKey: [...getListClusterMachinesQueryKey(clusterId, { pageSize: PAGE }), "all"],
    enabled,
    queryFn: async ({ signal }) => {
      const out: Machine[] = [];
      let cursor: string | undefined;
      for (let i = 0; i < MAX_PAGES; i++) {
        const page = await listClusterMachines(clusterId, { pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal });
        out.push(...page.items);
        cursor = page.nextCursor;
        if (!cursor) {
          break;
        }
      }
      return { machines: out, partial: Boolean(cursor) };
    },
  });
  return useMemo(
    () => ({
      machines: q.data?.machines ?? [],
      hostnames: new Map((q.data?.machines ?? []).map((m) => [m.id, m.hostname])),
      partial: q.data?.partial ?? false,
      loaded: q.data !== undefined,
      error: q.error,
      settled: q.isSuccess || q.isError,
    }),
    [q.data, q.error, q.isSuccess, q.isError],
  );
}
