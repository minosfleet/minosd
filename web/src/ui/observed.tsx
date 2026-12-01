// Why a list of the fleet is empty, said only when the hub shows it: there
// is no cluster at all, or no agent of any cluster has reported. Otherwise
// the list says its own sentence ("No change observed yet."), which is true
// either way. The clusters are read only when a list is empty, and at most
// MAX_PAGES pages of the clusters an agent has joined; past that the reason
// is not known and the list's own sentence stands.

import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { getListClustersQueryKey, listClusters } from "../api/gen/minosd";
import type { AttachmentState } from "../api/gen/minosd.schemas";

/** The hub holds no cluster. */
export const NO_CLUSTER = "No cluster is attached yet.";
/** No agent has reported: of one cluster, or of any cluster of the fleet. */
export const NOT_OBSERVED = "Nothing is observed until the agent reports.";
/** Said while the reason is read. */
export const LOADING = "Loading…";

const PAGE = 200;
const MAX_PAGES = 5;
/** Only a cluster an agent has joined can have been observed. */
const joined: AttachmentState[] = ["connected", "disconnected", "detached"];

type Observation = "none" | "unobserved" | "observed" | "unknown";

/**
 * The sentence of an empty list of the fleet: `own` once an agent of any
 * cluster has reported, or when that is not known. Pass `enabled` only while
 * the list is empty and unfiltered.
 */
export function useFleetEmpty(enabled: boolean, own: string): string {
  const q = useQuery({
    queryKey: [...getListClustersQueryKey({ attachmentState: joined, pageSize: PAGE }), "observation"],
    enabled,
    queryFn: async ({ signal }): Promise<Observation> => {
      let cursor: string | undefined;
      for (let i = 0; i < MAX_PAGES; i++) {
        const page = await listClusters({ attachmentState: joined, pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal });
        if (page.items.some((c) => c.observed)) {
          return "observed";
        }
        cursor = page.nextCursor;
        if (!cursor) {
          break;
        }
      }
      if (cursor) {
        return "unknown";
      }
      const any = await listClusters({ pageSize: 1 }, { signal });
      return any.items.length ? "unobserved" : "none";
    },
  });
  if (q.isError) {
    return own;
  }
  if (!enabled || !q.data) {
    return LOADING;
  }
  return q.data === "none" ? NO_CLUSTER : q.data === "unobserved" ? NOT_OBSERVED : own;
}

/**
 * The sentence as an element of its own: when "Loading…" gives way to the
 * reason, the text is put in new instead of moving inside its cell, which a
 * centred cell would otherwise count as the page moving.
 */
export function sentence(text: string): ReactNode {
  return <span key={text}>{text}</span>;
}
