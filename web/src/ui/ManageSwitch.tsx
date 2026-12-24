// The management slider of a cluster's frame: the agent's mode and the
// hub's setting `apply` as one state, in words. For an operator of the
// cluster it is a switch that opens the panel of the switch (loaded when
// first opened); it never changes the agent itself, and stands where the
// agent's report and the hub's setting put it, also while the panel is
// open. Off and paused move towards on (paused: the panel's one step left
// is Apply on request); on moves towards off. Anyone else reads the state
// as text.

import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";

import type { AgentMode, Cluster } from "../api/gen/minosd.schemas";
import { operates, slider, sliderWords } from "../lib/manage";
import { meQuery } from "../shell/session";

/** Whether a cluster has an agent whose mode can be switched: not before one joined, not after its goodbye. */
export function switchable(c: Cluster): boolean {
  return c.attachment.state !== "pending" && c.attachment.state !== "detached";
}

export function ManageSwitch({ c, onOpen }: { c: Cluster; onOpen(to: AgentMode): void }) {
  const me = useQuery(meQuery()).data;
  if (!switchable(c)) {
    return null;
  }
  const s = slider(c.attachment.mode, c.apply);
  const words = (
    <>
      Management <span className="dim" title={sliderWords(s)}>{sliderWords(s)}</span>
    </>
  );
  if (!operates(me, c.id)) {
    return (
      <span className="mgmt" data-state={s}>
        {words}
      </span>
    );
  }
  return (
    <button type="button" className="mgmt" role="switch" aria-checked={s === "on"} data-state={s} onClick={() => onOpen(s === "on" ? "observe" : "manage")}>
      <span className="sw" aria-hidden="true" />
      {words}
    </button>
  );
}

/**
 * Beside a reason that applying is paused: for an operator of the cluster, a link to its
 * Attachment page, where the switch resumes it (the one way to resume); nothing for anyone else.
 */
export function ResumeLink({ c }: { c: Cluster }) {
  const me = useQuery(meQuery()).data;
  const paused = c.attachment.mode === "manage" && (c.apply ?? "report") !== "onRequest";
  if (!paused || !operates(me, c.id)) {
    return null;
  }
  return (
    <>
      <Link to={`/clusters/${encodeURIComponent(c.id)}/attachment`}>Resume applying on the Agent page</Link>.
    </>
  );
}
