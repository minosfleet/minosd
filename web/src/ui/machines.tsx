// What the machine lists share: the fleet's list and a cluster's.

import type { ReactNode } from "react";

import { MachineSort, type Machine } from "../api/gen/minosd.schemas";
import { lastKnown, machineTone } from "../lib/tone";
import { ago } from "../lib/format";
import type { Column } from "../table/VirtualTable";
import { Known, KnownStatus } from "./bits";
import { MachineMenu } from "./machineMenu";

export const machineSorts: readonly string[] = Object.values(MachineSort);

export const machineChips = [
  { label: "All", q: "" },
  { label: "Not ready", q: "ready:no" },
  { label: "Control plane", q: "role:controlplane" },
];

/**
 * Renders a cell of machine m with the state of its cluster, undefined while
 * that is not known.
 */
export type WithState = (m: Machine, cell: (state: string | undefined) => ReactNode) => ReactNode;

/**
 * The columns of a machine list; the fleet's list adds the cluster. What the
 * agent reported (readiness, stage, versions) is grey, as last known, unless
 * the machine's cluster is known to be connected.
 */
export function machineColumns(now: number, withState: WithState, cluster?: (m: Machine) => ReactNode): Column<Machine>[] {
  const known = (m: Machine, state: string | undefined) => lastKnown(state ?? "", m.lastSeenAt, now);
  return [
    // The API's hostname is the machine's host name when its agent sent it
    // (in the form of a DNS name), and the address the machine is read at
    // otherwise; its addresses stand beside it.
    { id: "hostname", header: "Name", width: "200px", sort: "hostname", cell: (m) => m.hostname },
    { id: "addr", header: "Addresses", width: "200px", cell: (m) => <OtherAddresses m={m} /> },
    ...(cluster ? [{ id: "cluster", header: "Cluster", width: "140px", cell: cluster }] : []),
    { id: "role", header: "Role", width: "104px", cell: (m) => (m.role === "controlplane" ? "control plane" : "worker") },
    { id: "ready", header: "Ready", width: "112px", cell: (m) => withState(m, (st) => <KnownStatus tone={machineTone(m)} word={m.ready ? "ready" : m.stage === "running" ? "not ready" : m.stage} known={known(m, st)} />) },
    { id: "talos", header: "Talos", width: "92px", cell: (m) => withState(m, (st) => <Known known={known(m, st)} className="mono">{m.versions.talos}</Known>) },
    { id: "kubelet", header: "Kubelet", width: "92px", cell: (m) => withState(m, (st) => <Known known={known(m, st)} className="mono">{m.versions.kubelet ?? "—"}</Known>) },
    { id: "up", header: "Up", width: "80px", align: "r", cell: (m) => ago(m.bootedAt, now) },
    { id: "seen", header: "Last report", width: "96px", align: "r", sort: "lastSeenAt", cell: (m) => ago(m.lastSeenAt, now) },
    { id: "actions", header: "Actions", head: <span className="vh">Actions</span>, width: "60px", align: "r", cell: (m) => <MachineMenu m={m} /> },
  ];
}

/** The addresses of a machine, the one it is read at first, besides one it is named by. */
function OtherAddresses({ m }: { m: Machine }) {
  const other = m.addresses.filter((a) => a !== m.hostname);
  return (
    <span className="mono dim" title={other.join(", ")}>
      {other.join(", ") || "—"}
    </span>
  );
}
