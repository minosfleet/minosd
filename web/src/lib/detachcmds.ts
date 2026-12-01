// The remove wizard's states: where the agent's goodbye stands. Nothing here
// makes a request.

/**
 * Where a remove stands:
 *   - waiting:  the agent still reports; it says goodbye when its Deployment goes;
 *   - detached: it said goodbye;
 *   - silent:   no goodbye, and it stopped reporting;
 *   - pending:  no agent ever joined.
 */
export type RemoveState = "waiting" | "detached" | "silent" | "pending";

export function removeState(state: string): RemoveState {
  switch (state) {
    case "detached":
      return "detached";
    case "disconnected":
      return "silent";
    case "pending":
      return "pending";
    default:
      return "waiting";
  }
}

/**
 * Whether "Remove from the hub" is offered without typing the name: only
 * after the goodbye. A silent agent may be a cluster that still runs it, so
 * its removal asks for the name, as a cluster that is gone does; so does
 * any state this console does not know.
 */
export function removable(s: RemoveState): boolean {
  return s === "detached";
}
