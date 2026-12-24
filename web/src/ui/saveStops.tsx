// What a save of the configuration does to the apply that runs now.

import { Link } from "react-router";

import { isOpen } from "../lib/applyStart";
import { useApplyList } from "./applyList";
import { Alert } from "./parts";

/** Beside a save or a delete: the hub stops a run whose version is no longer the cluster's, and the page says so before it, not after. */
export function SaveStopsApply({ clusterId, act = "Saving" }: { clusterId: string; act?: "Saving" | "Deleting" }) {
  const r = useApplyList(clusterId, 3).data?.items.find(isOpen);
  if (!r) {
    return null;
  }
  return (
    <Alert
      tone="warn"
      title={`Applying version ${r.intentVersion}`}
      action={
        <Link className="btn" to={`/clusters/${clusterId}/intent/requests/${r.id}`}>
          View apply
        </Link>
      }
    >
      <p>
        {act} stops this apply. Machines already updated stay on version {r.intentVersion}.
      </p>
    </Alert>
  );
}
