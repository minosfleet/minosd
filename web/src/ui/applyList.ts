// The apply requests of a cluster as the pages read them: the newest, a
// fresh read after a write, and the rule of a 409.

import { useQuery, useQueryClient } from "@tanstack/react-query";

import { ApiError } from "../api/fetcher";
import { getListApplyRequestsQueryOptions } from "../api/gen/minosd";
import type { ApplyConflict, ApplyProblem, ApplyRequestState } from "../api/gen/minosd.schemas";

/** The newest requests of a cluster, or those in some states. */
export function useApplyList(clusterId: string, pageSize: number, state?: ApplyRequestState[]) {
  return useQuery(getListApplyRequestsQueryOptions(clusterId, { pageSize, ...(state ? { state } : {}) }));
}

/** Reads every apply request of the cluster again: after a write the stream's event may come later. */
export function useRefresh(clusterId: string) {
  const client = useQueryClient();
  const base = `/api/v1alpha1/clusters/${clusterId}`;
  return () =>
    client.invalidateQueries({
      predicate: (q) => {
        const k = String(q.queryKey[0]);
        return k === base || k.startsWith(`${base}/`);
      },
    });
}

/** The conflict of a 409 answer of an apply request or a cancel; undefined for any other error. */
export function conflictOf(e: unknown): ApplyConflict | undefined {
  if (e instanceof ApiError && e.status === 409) {
    return ((e.problem as ApplyProblem | undefined)?.conflict ?? "") as ApplyConflict;
  }
  return undefined;
}
