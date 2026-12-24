// A machine joining or leaving a cluster, in words: the hub records it as a
// change of the cluster's machines (membership), and as an entry of the
// cluster's history.

import type { MachineMembership } from "../api/gen/minosd.schemas";

/** What happened, in a few words; an event a later hub adds is shown as it is. */
export function membershipWords(m: MachineMembership): string {
  switch (m.event) {
    case "joined":
      return m.olderTalos ? "Machine joined with an older Talos version" : "Machine joined";
    case "left":
      return "Machine left";
  }
  return `Machine ${String(m.event)}`;
}

/** The machine's role and Talos version then. */
export function membershipLine(m: MachineMembership): string {
  const role = m.role === "controlplane" ? "control plane" : "worker";
  if (!m.talos) {
    return role;
  }
  return `${role} · Talos ${m.talos}`;
}
