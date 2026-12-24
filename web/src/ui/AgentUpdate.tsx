// The agent's update on the Attachment tab. In the manage mode, when the
// agent says an image that is not the hub's manage image (same repository,
// another digest), an operator may ask the agent to change its own image to
// the hub's: one button that names the image, then a state line while it
// runs. While applying is paused the hub takes no update: the button is off, and
// the line beside it leads to the switch. The agent takes it only when the image's signature shows a newer
// release of the manage agent. An update that failed because no agent of the
// new image came back shows the owner's command that puts the previous image
// back, whether the old pods still report or none does; minosd does not roll
// back. An agent that observes
// is updated by running attach again, which is said only when the hub has
// another image for it. In either mode, a setting of the hub that names an image of
// an older release than the hub is said, with the setting to clear.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { ApiError } from "../api/fetcher";
import { createAgentUpdate, getGetAgentImagesQueryOptions, getGetHubQueryOptions, getListAgentUpdatesQueryOptions } from "../api/gen/minosd";
import type { Cluster } from "../api/gen/minosd.schemas";
import { digest, open, repository, rollbackAfter, rollbackCommand, shortImage, updatable, updateLine } from "../lib/agentupdate";
import { loadWhere, operates } from "../lib/manage";
import { meQuery } from "../shell/session";
import { Cmds } from "./cluster";

/** The id of the button that resumes applying, on the same page (ClusterAttachment). */
export const RESUME = "applying";

export function AgentUpdateLine({ c }: { c: Cluster }) {
  const manage = c.attachment.mode === "manage";
  const me = useQuery(meQuery()).data;
  const images = useQuery(getGetAgentImagesQueryOptions());
  const hub = useQuery({ ...getGetHubQueryOptions(), staleTime: Infinity, retry: false, enabled: !manage });
  const updates = useQuery({ ...getListAgentUpdatesQueryOptions(c.id, { sort: "-createdAt", pageSize: 1 }), enabled: manage });
  const client = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const older = images.data?.olderSettings ?? [];
  const warn = older.length > 0 && (
    <span className="fwarn" role="status">
      {olderLine(older)}
    </span>
  );
  if (!manage) {
    const line = observeLine(c.attachment.agentImage, images.data?.agentImage, Boolean(c.attachment.lastSeenAt), c.attachment.agentVersion, hub.data?.version);
    return warn ? (
      <span className="acts-in">
        <span>{line}</span>
        {warn}
      </span>
    ) : (
      <span>{line}</span>
    );
  }
  const last = updates.data?.items[0];
  const target = images.data?.agentManageImage;
  const ask = async () => {
    setBusy(true);
    setError("");
    try {
      await createAgentUpdate(c.id);
    } catch (e) {
      setError(e instanceof ApiError && e.problem?.detail ? e.problem.detail : "Couldn't start the update. Retry.");
    } finally {
      const base = `/api/v1alpha1/clusters/${c.id}`;
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(base) });
      setBusy(false);
    }
  };
  const rollback = last ? rollbackCommand(last, loadWhere(c.id), c.attachment.agentImage) : undefined;
  const can = updatable(c.attachment.agentImage, target);
  const offer = !open(last) && can && operates(me, c.id);
  const paused = (c.apply ?? "report") !== "onRequest";
  return (
    <span className="acts-in" data-agent-update={last?.state ?? "none"}>
      {last && <span role="status">{updateLine(last)}</span>}
      {!last && !offer && <span>{idle(c.attachment.agentImage, target, can)}</span>}
      {offer && target && (
        <button type="button" className="btn sm" disabled={busy || paused} title={target} aria-describedby={paused ? "update-paused" : undefined} onClick={() => void ask()}>
          Update to {shortImage(target)}
        </button>
      )}
      {offer && paused && (
        <span id="update-paused">
          Applying is paused. <a href={`#${RESUME}`}>Resume it</a> to update the agent.
        </span>
      )}
      {rollback && <Cmds commands={[rollback]} label="Roll back the agent image" />}
      {rollback && <span>{rollbackAfter}</span>}
      {warn}
      {error && (
        <span className="fwarn" role="alert">
          {error}
        </span>
      )}
    </span>
  );
}

/** The hub's settings whose image is of an older release than the hub, and what to do. */
function olderLine(settings: readonly string[]): string {
  return settings.length === 1
    ? `The minosd setting ${settings[0]} points to an older release. Clear it.`
    : `The minosd settings ${settings.join(" and ")} point to an older release. Clear them.`;
}

/** Whether two images are the same: by digest when the agent's has one, otherwise as written. */
function same(agent: string, hub: string): boolean {
  return digest(agent) ? digest(agent) === digest(hub) : agent === hub;
}

/**
 * An observe agent's update, which only attach gives it: nothing to say
 * before an agent reported; the hub's own image said as such; the hub's
 * newer image of the same repository named.
 */
export function observeLine(agent: string | undefined, hub: string | undefined, reported: boolean, agentVersion?: string, hubVersion?: string): string {
  // The agent's release is the hub's: nothing to update, however each of them names its image.
  const bare = (v: string | undefined) => v?.replace(/^v/, "");
  if (reported && agentVersion && bare(agentVersion) === bare(hubVersion)) {
    return "Up to date";
  }
  if (!agent) {
    // An agent before 0.2.0-alpha.5 says no image.
    return reported ? "Attach again to update the agent." : "—";
  }
  if (!hub) {
    return "No agent image is configured in minosd";
  }
  if (same(agent, hub)) {
    return "Up to date";
  }
  if (updatable(agent, hub)) {
    return `${shortImage(hub)} available. Attach again to update.`;
  }
  // Without a digest on both, the repository is not known.
  return repository(agent) && repository(hub) ? "Image from another repository. Attach again to use the image configured in minosd." : "Attach again to update the agent.";
}

/** What is said when no update was asked for and none is offered. */
function idle(agent: string | undefined, hub: string | undefined, can: boolean): string {
  if (!agent) {
    // Agents before 0.2.0-alpha.5 say no image and hold no signature check: they take no update
    // from the hub until the owner runs the switch once with this release's manage image.
    return "Agent too old to update from here. Run minosctl manage on once.";
  }
  if (!hub) {
    return "No agent image is configured in minosd";
  }
  if (digest(agent) === digest(hub)) {
    return "Up to date";
  }
  return can ? `${shortImage(hub)} available` : "Image from another repository. Update with minosctl manage on.";
}
