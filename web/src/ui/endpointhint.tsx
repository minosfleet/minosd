// What to check when the agent listed the machines while Talos held no
// address of an API server: shown only when the cluster's conditions say so.

import { useQuery } from "@tanstack/react-query";
import { getGetClusterHealthQueryOptions } from "../api/gen/minosd";
import { loadFiles, withFiles } from "../lib/minosctl";
import { apiServerAddressesWords, missingAPIServerAddresses } from "../lib/readfailure";
import { Cmds, TERMINAL } from "./cluster";

/** The hint, or nothing while the cluster's conditions do not say it. */
export function EndpointHint({ clusterId }: { clusterId: string }) {
  const health = useQuery(getGetClusterHealthQueryOptions(clusterId));
  if (!missingAPIServerAddresses(health.data?.conditions)) {
    return null;
  }
  const w = apiServerAddressesWords;
  return (
    <div className="stw" data-endpoint-hint>
      <p>
        {w.what[0]?.toUpperCase()}
        {w.what.slice(1)}. {w.next}
      </p>
      <Cmds commands={w.commands.map((x) => withFiles(x, loadFiles(clusterId)))} label={TERMINAL} />
    </div>
  );
}
