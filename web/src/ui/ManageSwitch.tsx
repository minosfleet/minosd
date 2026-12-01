// The management slider of a cluster's frame: the agent's mode and the
// hub's setting `apply` as one state, in words. For an operator of the
// cluster it is a switch that opens the panel of the switch (loaded when
// first opened); it never changes the agent itself, and stands where the
// agent's report puts it. Anyone else reads the state as text.

import { useQuery } from "@tanstack/react-query";

import type { AgentMode, Cluster } from "../api/gen/minosd.schemas";
import { operates, slider, sliderWords } from "../lib/manage";
import { meQuery } from "../shell/session";

/** Whether a cluster has an agent whose mode can be switched: not before one joined, not after its goodbye. */
export function switchable(c: Cluster): boolean {
  return c.attachment.state !== "pending" && c.attachment.state !== "detached";
}

export function ManageSwitch({ c, towards, onOpen }: { c: Cluster; towards: AgentMode | undefined; onOpen(to: AgentMode): void }) {
  const me = useQuery(meQuery()).data;
  if (!switchable(c)) {
    return null;
  }
  const operator = operates(me, c.id);
  // Half way only for whoever has the panel of a switch open: an address with ?manage= moves nothing for a viewer.
  const s = slider(c.attachment.mode, c.apply, operator ? towards : undefined);
  const words = (
    <>
      Management <span className="dim" title={sliderWords(s)}>{sliderWords(s)}</span>
    </>
  );
  if (!operator) {
    return (
      <span className="mgmt" data-state={s}>
        {words}
      </span>
    );
  }
  // On (or paused) moves towards off; off moves towards on; half way, the panel of the switch under way opens again.
  const to: AgentMode = s === "switching" && towards ? towards : s === "off" ? "manage" : "observe";
  return (
    <button type="button" className="mgmt" role="switch" aria-checked={c.attachment.mode === "manage"} aria-busy={s === "switching" || undefined} data-state={s} onClick={() => onOpen(to)}>
      <span className="sw" aria-hidden="true" />
      {words}
    </button>
  );
}
