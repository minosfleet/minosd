// The panel of a wizard for one cluster, named in the address by its id:
// the cluster is read first, and the wizard starts with that read. The panel
// is the browser's own modal <dialog> (ui/Dialog.tsx) at the right of the
// window: the list stays in sight and live behind it, the focus stays
// inside, Esc or a click outside closes it (unless something would be
// lost, keep), and the focus goes back where it was.

import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, type ReactNode } from "react";

import { ApiError } from "../api/fetcher";
import { getGetClusterQueryOptions } from "../api/gen/minosd";
import type { Cluster } from "../api/gen/minosd.schemas";
import { Dialog } from "../ui/Dialog";

export function ForCluster({ id, verb, onClose, keep, children }: { id: string; verb: string; onClose(): void; keep?: string; children(c: Cluster): ReactNode }) {
  const read = useQuery(getGetClusterQueryOptions(id));
  const c: Cluster | undefined = read.data;
  // The panel opened before the cluster was read: the focus goes in once it is.
  const here = useRef<HTMLDivElement>(null);
  const ready = Boolean(c);
  useEffect(() => {
    if (ready) {
      here.current?.querySelector<HTMLElement>("[data-focus]")?.focus();
    }
  }, [ready]);
  return (
    <Dialog title={c ? `${verb} ${c.name}` : `${verb} a cluster`} onClose={onClose} panel keep={keep}>
      <div className="pw" ref={here}>
        {c ? (
          children(c)
        ) : (
          <p className="sb solo" role="status">
            {read.isError ? (read.error instanceof ApiError && read.error.status === 404 ? "The hub has no such cluster." : `The hub did not answer: ${read.error.message}.`) : "Loading…"}
          </p>
        )}
      </div>
    </Dialog>
  );
}
