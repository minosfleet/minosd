// The minosd API contract, written in TypeSpec.
//
// This file and the files it imports are the source; openapi.yaml next to it
// is generated from them by `make api-gen` and is the contract every other
// tool reads. See README.md.

import "@typespec/http";
import "@typespec/openapi";
import "./common.tsp";
import "./clusters.tsp";
import "./machines.tsp";
import "./access.tsp";
import "./intent.tsp";
import "./configimports.tsp";
import "./description.tsp";
import "./lead.tsp";
import "./apply.tsp";
import "./agentupdates.tsp";
import "./upgrades.tsp";
import "./upgradechecks.tsp";
import "./history.tsp";
import "./notifications.tsp";
import "./operations.tsp";

using Http;
using OpenAPI;

/**
 * The API of minosd, a hub for Kubernetes clusters on Talos Linux. It attaches clusters and shows
 * their machines, versions, health and changes, and manages who may see them. It changes a cluster
 * only where the cluster's owner switched its agent to the manage mode in the cluster, and then
 * only through a request the agent runs: an apply request (configuration Talos changes without a
 * reboot), an upgrade request (Talos upgrades: machines drained and rebooted one at a time; or, of
 * kind kubernetes, the control planes' static pods, the kube-proxy field and every kubelet moved to
 * a newer Kubernetes version of the same or the next minor, restarting them and draining nodes,
 * the images' upstream signatures checked by the agent) or an agent update (the agent's own image, signed by
 * this project's release).
 *
 * Every path starts with the API version, /api/v1alpha1. An alpha version may still change in ways
 * that break clients.
 *
 * A query parameter an operation does not declare is refused with 400, which names the parameters
 * the operation takes: a misspelt or guessed one is never ignored.
 *
 * Enum values in responses are open: a later version may add a value to any of them without a new
 * API version, and a client must handle a value it does not know (show it as it is, or fall back to a
 * neutral default). Removing or renaming a value is a breaking change.
 */
@service(#{ title: "minosd API" })
@info(#{
  version: "v1alpha1",
  license: #{ name: "Apache-2.0", url: "https://www.apache.org/licenses/LICENSE-2.0" },
})
@useAuth(BearerAuth | SessionCookie)
@route("/api/v1alpha1")
namespace Minosd;

/** The session cookie the hub sets after sign-in in the browser. */
model SessionCookie is ApiKeyAuth<ApiKeyLocation.cookie, "__Host-minosd-session">;
