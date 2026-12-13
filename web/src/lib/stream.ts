// Whether the console's live stream was lost after it had been open: then
// nothing it shows is kept current, and the words that say a cluster's state
// go grey as last known, as they do for a silent agent. Set by api/live.ts.

let lostAt: number | undefined;

/** When the stream was lost, or undefined while it is open or before it first opened. */
export function streamLostAt(): number | undefined {
  return lostAt;
}

export function setStreamLost(at: number | undefined): void {
  lostAt = at;
}

/**
 * The window event a read sends when it got no answer at all (the network,
 * not the hub, failed it): the live stream is then taken as lost too, as a
 * stream the browser keeps open does not always see the network go.
 */
export const UNREACHABLE = "minosd:unreachable";
