// What to check when the agent listed the machines while Talos held no
// address of an API server: shown only when the cluster's conditions say so.

import { useQuery } from "@tanstack/react-query";
import { getGetClusterHealthQueryOptions } from "../api/gen/minosd";
import { loadFiles, withFiles } from "../lib/minosctl";
import { Cmds, TERMINAL } from "./cluster";

/** The member list's problem code when it was made while Talos held no API server's address. */
const NO_API_SERVER_ADDRESSES = "no-api-server-addresses";

/** Whether the cluster's conditions say that its machines were listed while Talos held no API server's address. */
export function missingAPIServerAddresses(conditions: readonly { reason?: string }[] | undefined): boolean {
  return (conditions ?? []).some((x) => x.reason === NO_API_SERVER_ADDRESSES);
}

/** What to check then: the machines are listed, from the Nodes, and apply and upgrade refuse the list. */
const apiServerAddressesWords = {
  what: "No API server address found in Talos. Control planes may not reach the cluster endpoint.",
  next: "Applies and upgrades are blocked until Talos has the addresses. With split DNS, add a StaticHostConfig with the internal address.",
  commands: ["talosctl -n CONTROL_PLANE_IP get endpoints kube-apiserver", "talosctl -n CONTROL_PLANE_IP get resolvers"],
};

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
        {w.what} {w.next}
      </p>
      <Cmds commands={w.commands.map((x) => withFiles(x, loadFiles(clusterId)))} label={TERMINAL} />
    </div>
  );
}
