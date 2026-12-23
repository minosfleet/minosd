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
      title={`Version ${r.intentVersion} is being applied`}
      action={
        <Link className="btn" to={`/clusters/${clusterId}/intent/requests/${r.id}`}>
          Open the apply
        </Link>
      }
    >
      <p>
        {act} stops that apply. Machines already confirmed keep version {r.intentVersion}; the others keep what they had before it.
      </p>
    </Alert>
  );
}
