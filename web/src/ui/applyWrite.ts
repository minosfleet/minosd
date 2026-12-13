// The cluster's setting `apply`, written with the cluster's replace at the
// version it was read at (If-Match): a change made meanwhile is refused, not
// overwritten. Used by the management slider's panel, by the pause of
// applying on the Attachment tab and by Resume applying beside a paused reason.

import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";

import { ApiError } from "../api/fetcher";
import { replaceCluster } from "../api/gen/minosd";
import type { ApplySetting, Cluster } from "../api/gen/minosd.schemas";

/** Why a write of `apply` failed, in words. */
export function applyWriteError(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 412) {
      return "Changed meanwhile: try again.";
    }
    return e.status === 403 ? "Not saved: your role does not allow it." : `Not saved: the hub answered ${e.status}.`;
  }
  return "Not saved: the hub did not answer.";
}

/** Writes `apply` of the cluster; the cluster and everything under it is read again after it, whatever the answer. */
export function useApplyWrite() {
  const client = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // State is set on the next render; the lock holds from the first call.
  const inFlight = useRef(false);
  const write = async (c: Cluster, apply: ApplySetting): Promise<boolean> => {
    if (inFlight.current) {
      return false;
    }
    inFlight.current = true;
    setBusy(true);
    setError("");
    let ok = false;
    try {
      await replaceCluster(c.id, { name: c.name, description: c.description ?? null, labels: c.labels ?? {}, apply }, { headers: { "If-Match": `"${c.etag}"` } });
      ok = true;
    } catch (e) {
      setError(applyWriteError(e));
    } finally {
      const base = `/api/v1alpha1/clusters/${c.id}`;
      await client.invalidateQueries({
        predicate: (q) => {
          const k = String(q.queryKey[0]);
          return k === base || k.startsWith(`${base}/`);
        },
      });
      inFlight.current = false;
      setBusy(false);
    }
    return ok;
  };
  return { write, busy, error };
}
