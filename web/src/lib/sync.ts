// What the lists, the alerts and the bell say of a cluster against its
// configuration: machines out of sync, a version not applied yet, and the
// upgrades its description asks for. The hub judges each; these are words
// and addresses.

import type { Cluster, RequestedUpgrade } from "../api/gen/minosd.schemas";
import { plural } from "./format";

/** Where a cluster's version came from, as the end of a sentence's part: a comma and the words, or nothing. */
export function fromWhere(c: Pick<Cluster, "leadBy"> | undefined): string {
  return c?.leadBy === "external" ? ", from Git" : "";
}

export interface SyncState {
  /** changed: a difference was made outside minosd; waiting: the version was not applied. */
  kind: "changed" | "waiting";
  words: string;
  to: string;
}

/** How a cluster stands against its configuration; undefined when nothing differs, or nothing is known. */
export function syncOf(c: Cluster): SyncState | undefined {
  const n = c.observed?.intent;
  const off = n ? n.differs + n.absent + n.invalid : 0;
  if (!n || off === 0) {
    return undefined;
  }
  const to = `/clusters/${encodeURIComponent(c.id)}/intent`;
  return n.changedOnMachine > 0 ? { kind: "changed", words: `${plural(off, "machine")} out of sync`, to } : { kind: "waiting", words: `Version ${n.version} not applied`, to };
}

const names: Record<string, string> = { talos: "Talos", kubernetes: "Kubernetes" };

export function upgradeName(kind: string): string {
  return names[kind] ?? kind;
}

export function requestedOf(c: Cluster, kind: RequestedUpgrade["kind"]): RequestedUpgrade | undefined {
  return c.observed?.requestedUpgrades?.find((u) => u.kind === kind);
}

/** The wizard at its version step, the version asked for picked. */
export function reviewUpgrade(clusterId: string, kind: string, to: string): string {
  const q = new URLSearchParams({ ...(kind === "kubernetes" ? { kind } : {}), step: "version", to });
  return `/clusters/${encodeURIComponent(clusterId)}/upgrades/new?${q.toString()}`;
}
