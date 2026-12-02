// The agent update of a cluster in the manage mode: the agent changes the
// image of its own container to the hub's manage image, when the owner asks
// through the hub. The console offers it only when the agent says an image
// that is not the hub's, of the same repository; an agent that observes is
// updated by running attach again, and the console says so.

import type { AgentUpdate, AgentUpdateReason } from "../api/gen/minosd.schemas";
import { manageCommand, type Where } from "./manage";

/** The repository of a pinned image (registry and name, without tag and digest); "" for another form. */
export function repository(image: string): string {
  const at = image.indexOf("@sha256:");
  if (at < 0) {
    return "";
  }
  const name = image.slice(0, at);
  const slash = name.lastIndexOf("/");
  const colon = name.lastIndexOf(":");
  return colon > slash ? name.slice(0, colon) : name;
}

/** The digest of a pinned image, "" for another form. */
export function digest(image: string): string {
  const at = image.indexOf("@sha256:");
  return at < 0 ? "" : image.slice(at + 1);
}

/** The short name of an image for a button: its last part with its tag, or its digest's first characters. */
export function shortImage(image: string): string {
  const name = image.slice(0, Math.max(0, image.indexOf("@")) || image.length);
  const last = name.slice(name.lastIndexOf("/") + 1);
  return last.includes(":") ? last : `${last}@${digest(image).slice(7, 19)}`;
}

/** Whether the console offers an update: the agent says an image, the hub has one of the same repository, with another digest. */
export function updatable(agentImage: string | undefined, hubImage: string | undefined): boolean {
  if (!agentImage || !hubImage) {
    return false;
  }
  const a = repository(agentImage);
  return a !== "" && a === repository(hubImage) && digest(agentImage) !== digest(hubImage);
}

/** Whether an update is still open. */
export function open(u: AgentUpdate | undefined): boolean {
  return u?.state === "requested" || u?.state === "sent";
}

/** The state line of an update. */
export function updateLine(u: AgentUpdate): string {
  const to = shortImage(u.toImage);
  switch (u.state) {
    case "requested":
      return `Update to ${to}: waiting for the agent to take it.`;
    case "sent":
      return u.patchedAt ? `Update to ${to}: the agent changed its Deployment; waiting for the new pod.` : `Update to ${to}: given to the agent.`;
    case "done":
      return `Updated to ${to}.`;
    case "refused":
      return `Update to ${to} refused by the agent: ${reasonWords(u.reason)}`;
    default:
      return `Update to ${to} failed: ${reasonWords(u.reason)}`;
  }
}

/** A reason in words. */
export function reasonWords(r: AgentUpdateReason | undefined): string {
  switch (r) {
    case "noRight":
      return "the cluster does not let it change its Deployment. Switch the mode on again with minosctl to allow updates.";
    case "deploymentChanged":
      return "its Deployment changed meanwhile; nothing was overwritten.";
    case "notBack":
      return "the agent did not come back with the new image within ten minutes.";
    case "notTaken":
      return "the agent did not take it within ten minutes; nothing changed.";
    case "agentObserves":
      return "the agent observes now.";
    case "hubImageChanged":
      return "the hub's image changed; ask again.";
    case "sameImage":
      return "it runs that image already.";
    case "otherRepository":
      return "the image is of another repository.";
    case undefined:
      return "no reason given.";
    default:
      return `${r}.`;
  }
}

/**
 * The owner's command that puts the previous image back after a failed
 * update: minosctl writes the agent's Deployment again for the manage mode
 * with that image, on the context named. Only for an update that changed the
 * Deployment and did not come back.
 */
export function rollbackCommand(u: AgentUpdate, clusterId: string, w: Where): string | undefined {
  if (u.state !== "failed" || u.reason !== "notBack") {
    return undefined;
  }
  return manageCommand(true, clusterId, w, u.fromImage);
}
