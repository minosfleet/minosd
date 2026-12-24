// The question before a cluster's configuration is deleted: from the editor,
// and from the page of one that is read-only.

import { useQueryClient } from "@tanstack/react-query";

import { ApiError, isDescribedCluster } from "../api/fetcher";
import { deleteClusterIntent, getGetClusterIntentQueryKey } from "../api/gen/minosd";
import type { Cluster, ClusterIntent } from "../api/gen/minosd.schemas";
import { Confirm } from "../ui/Dialog";
import { SaveStopsApply } from "../ui/saveStops";

/**
 * base is the version the page read: it is the one deleted. One saved since
 * stays, and onKept says why ("moved"), as when a description leads
 * ("described").
 */
export function DeleteIntent({ c, base, onClose, onKept, onDeleted }: { c: Cluster; base: ClusterIntent | undefined; onClose(): void; onKept(why: "moved" | "described"): void; onDeleted(): void }) {
  const client = useQueryClient();
  return (
    <Confirm
      title={`Delete the configuration of ${c.name}?`}
      text="Its patches and sync status are deleted. Nothing changes in the cluster."
      action="Delete configuration"
      onCancel={onClose}
      onConfirm={async () => {
        try {
          await deleteClusterIntent(c.id, base ? { headers: { "If-Match": `"${base.etag}"` } } : undefined);
        } catch (e) {
          if (e instanceof ApiError && e.status === 412) {
            onClose();
            onKept("moved");
            return;
          }
          if (isDescribedCluster(e)) {
            onClose();
            onKept("described");
            return;
          }
          // Already gone (deleted elsewhere, or a first answer was lost): what was asked for is done.
          if (!(e instanceof ApiError && e.status === 404)) {
            throw e;
          }
        }
        // Gone: its paths are none at once, so that the intent is not asked again (a 404) before they are read.
        const paths = `/api/v1alpha1/clusters/${c.id}/intent/paths`;
        client.setQueriesData<{ items: unknown[] }>({ predicate: (q) => q.queryKey[0] === paths }, (old) => (old ? { ...old, items: [], nextCursor: undefined } : old));
        client.removeQueries({ queryKey: getGetClusterIntentQueryKey(c.id), exact: true });
        onDeleted();
        void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`${paths.slice(0, -"/paths".length)}/`) });
      }}
    >
      <SaveStopsApply clusterId={c.id} act="Deleting" />
    </Confirm>
  );
}
