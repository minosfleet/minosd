// The agent's update on the Attachment tab. In the manage mode, when the
// agent says an image that is not the hub's manage image (same repository,
// another digest), an operator may ask the agent to change its own image to
// the hub's: one button that names the image, then a state line while it
// runs. The agent takes it only when the image's signature shows a newer
// release of the manage agent. An update that failed because no agent of the
// new image came back shows the owner's command that puts the previous image
// back, whether the old pods still report or none does; minosd does not roll
// back. An agent that observes
// is updated by running attach again. In either mode, a setting of the hub that names an image of
// an older release than the hub is said, with the setting to clear.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { ApiError } from "../api/fetcher";
import { createAgentUpdate, getGetAgentImagesQueryOptions, getListAgentUpdatesQueryOptions } from "../api/gen/minosd";
import type { Cluster } from "../api/gen/minosd.schemas";
import { digest, open, rollbackAfter, rollbackCommand, shortImage, updatable, updateLine } from "../lib/agentupdate";
import { loadWhere, operates } from "../lib/manage";
import { meQuery } from "../shell/session";
import { Cmds } from "./cluster";

export function AgentUpdateLine({ c }: { c: Cluster }) {
  const manage = c.attachment.mode === "manage";
  const me = useQuery(meQuery()).data;
  const images = useQuery(getGetAgentImagesQueryOptions());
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
    return warn ? (
      <span className="acts-in">
        <span>Attach again with the new image.</span>
        {warn}
      </span>
    ) : (
      <span>Attach again with the new image.</span>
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
      setError(e instanceof ApiError ? (e.problem?.detail ?? `The hub answered ${e.status}.`) : "The hub did not answer.");
    } finally {
      const base = `/api/v1alpha1/clusters/${c.id}`;
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(base) });
      setBusy(false);
    }
  };
  const rollback = last ? rollbackCommand(last, loadWhere(c.id, c.name), c.attachment.agentImage) : undefined;
  const can = updatable(c.attachment.agentImage, target);
  const offer = !open(last) && can && operates(me, c.id);
  return (
    <span className="acts-in" data-agent-update={last?.state ?? "none"}>
      {last && <span role="status">{updateLine(last)}</span>}
      {!last && !offer && <span>{idle(c.attachment.agentImage, target, can)}</span>}
      {offer && target && (
        <button type="button" className="btn sm" disabled={busy} title={target} onClick={() => void ask()}>
          Update agent to {shortImage(target)}
        </button>
      )}
      {rollback && <Cmds commands={[rollback]} label="Put the previous image back" />}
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
    ? `The hub's setting ${settings[0]} names an older release: clear it.`
    : `The hub's settings ${settings.join(" and ")} name an older release: clear them.`;
}

/** What is said when no update was asked for and none is offered. */
function idle(agent: string | undefined, hub: string | undefined, can: boolean): string {
  if (!agent) {
    // Agents before 0.2.0-alpha.5 say no image and hold no signature check: they take no update
    // from the hub until the owner runs the switch once with this release's manage image.
    return "This agent predates updates from the hub. Run minosctl manage on once with this release; later updates come from here.";
  }
  if (!hub) {
    return "The hub has no manage image.";
  }
  if (digest(agent) === digest(hub)) {
    return "Runs the hub's image.";
  }
  return can ? `The hub has ${shortImage(hub)}.` : "The hub's image is of another repository: use minosctl manage on.";
}
