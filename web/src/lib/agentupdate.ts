// The agent update of a cluster in the manage mode: the agent changes the
// image of its own container to the hub's manage image, when the owner asks
// through the hub. The console offers it only when the agent says an image
// that is not the hub's, of the same repository; an agent that observes is
// updated by running attach again, and the console says so.

import type { AgentImages, AgentUpdate, AgentUpdateReason, Attachment } from "../api/gen/minosd.schemas";
import { CONTEXT, pathArg, type Where } from "./manage";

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

/** A release or a build after one: three numbers, then what follows the dash. */
const BUILD = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$/;

/** Whether version a is before b. Versions not of that form have no order: false. */
export function before(a: string, b: string): boolean {
  const x = BUILD.exec(a);
  const y = BUILD.exec(b);
  if (!x || !y) {
    return false;
  }
  for (const i of [1, 2, 3]) {
    const d = Number(x[i]) - Number(y[i]);
    if (d) {
      return d < 0;
    }
  }
  // A pre-release is before its release; alpha.9 is before alpha.21.
  return x[4] ? !y[4] || x[4].localeCompare(y[4], "en", { numeric: true }) < 0 : false;
}

/**
 * What the lists of clusters say of an agent the hub has a newer release
 * for, "" where there is nothing to update. Said only of an agent that is
 * connected: one that is silent has another trouble first. An agent in the
 * manage mode says its image, and is behind when the hub's is another of the
 * same repository; one that observes, or of a release that says no image, is
 * judged by its version alone. Where the update is done is on the
 * attachment's page: by a button there, or by attach.
 */
export function agentBehind(a: Pick<Attachment, "state" | "mode" | "agentVersion" | "agentImage">, images: Pick<AgentImages, "agentImage" | "agentManageImage"> | undefined, hubVersion: string | undefined): string {
  const image = a.mode === "manage" ? images?.agentManageImage : images?.agentImage;
  if (a.state !== "connected" || !image || !a.agentVersion || !hubVersion || !before(a.agentVersion, hubVersion)) {
    return "";
  }
  if (a.agentImage && !updatable(a.agentImage, image)) {
    return "";
  }
  return `The agent is ${a.agentVersion}, the hub ${hubVersion}.`;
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
      return "the cluster does not let it change its Deployment. Run minosctl manage on again to allow updates.";
    case "ownedElsewhere":
      return "its image was last set another way than by minosctl. Run minosctl manage on again.";
    case "notOnlyImage":
      return "the cluster would change more than the image; nothing changed.";
    case "signatureMissing":
    case "noSignature":
      return "the hub has no signature of the image.";
    case "signatureInvalid":
      return "the image's signature does not verify against the agent's trusted root. If the release is newer than the agent's root, update with minosctl manage on.";
    case "signerNotRelease":
      return "the image was not signed by minosd's release workflow.";
    case "otherDigest":
    case "notSignature":
    case "otherAgentImage":
    case "versionNotSigned":
      return "the signature is not of this image as the manage agent's release.";
    case "notNewer":
      return "the image is not newer than the agent; no downgrade.";
    case "ownVersionUnknown":
      return "the agent is not a release build.";
    case "agentChanged":
      return "the agent runs another image than when asked; ask again.";
    case "applyOff":
      return "the cluster's setting apply is report.";
    case "deploymentChanged":
      return "its Deployment names another image than its pod runs, or changed meanwhile; nothing was overwritten.";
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
 * update: kubectl rolls the agent's Deployment back to its previous
 * revision, on the context named. minosctl manage on of the previous image
 * is refused by a minosctl of the hub's release, which takes only that
 * release's image. For an update that failed because
 * no agent of the new image came back, whatever the attachment's state: a
 * new image that never starts leaves the old pods running and reporting, so
 * a connected cluster may still need the way back. The image the hub shows
 * is what the last session said: the old pod's (fromImage), or none from an
 * agent that says none. patchedAt is not required: the report of the change
 * can be lost with the old pod.
 */
export function rollbackCommand(u: AgentUpdate, w: Where, agentImage?: string): string | undefined {
  if (u.state !== "failed" || u.reason !== "notBack") {
    return undefined;
  }
  // Any other image shown (the new one: its pod came back after all; or a
  // third the owner put on another way) means the way back is obsolete.
  if (agentImage && digest(agentImage) !== digest(u.fromImage)) {
    return undefined;
  }
  const ctx = w.context.trim();
  return `kubectl --kubeconfig ${pathArg(w.kubeconfig)} --context ${CONTEXT.test(ctx) ? ctx : "KUBE_CONTEXT"} -n minosd-system rollout undo deployment/minosd-agent`;
}

/**
 * What the way back leaves: kubectl then owns the agent's image, so the
 * agent refuses the next update from the hub until minosctl manage on.
 */
export const rollbackAfter = "Updates from here are then refused until minosctl manage on, which applies the hub's image itself.";
