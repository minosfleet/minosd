// The ⋮ menu of a machine's row (reference 05): open the machine, patch it,
// see its cluster's Activity, and copy its address or a talosctl command
// that reads it with the owner's own talosconfig.

import type { Machine } from "../api/gen/minosd.schemas";
import { isIPv4, isIPv6 } from "../lib/commands";
import { type MenuItem, RowMenu } from "./menu";

const isIP = (s: string) => isIPv4(s) || isIPv6(s);

/**
 * The address a machine is reached at: its first reported address that is
 * an IP address (the one it is read at comes first). Never its host name,
 * even one that looks like an address: that could be another machine's. A
 * reported text that is not an IP address is never offered to copy
 * (lib/commands.ts).
 */
export function machineAddress(m: Pick<Machine, "addresses">): string | undefined {
  return m.addresses.find(isIP);
}

/**
 * A talosctl command that reads the machine, in the form of the commands on
 * its page: no context and no talosconfig named, which only the owner knows.
 */
export function talosctlCommand(address: string): string {
  return `talosctl -n ${address} version`;
}

/** The items of a machine's menu, in the reference's order. */
export function machineMenuItems(m: Pick<Machine, "id" | "clusterId" | "hostname" | "addresses">, copy: (text: string) => void): MenuItem[] {
  const addr = machineAddress(m);
  return [
    { label: "Open", to: `/machines/${m.id}` },
    // The panel of the machine's own layer, as the machine's page opens it.
    { label: "Patch this machine", to: `/machines/${m.id}/patches?patch` },
    // The history read has no machine filter: the cluster's whole Activity.
    { label: "Changes in Activity", to: `/clusters/${m.clusterId}/history` },
    ...(addr
      ? [
          { label: "Copy address", sep: true, onSelect: () => copy(addr) },
          { label: "Copy talosctl command", onSelect: () => copy(talosctlCommand(addr)) },
        ]
      : []),
  ];
}

const toClipboard = (text: string) => void navigator.clipboard?.writeText(text).catch(() => undefined);

export function MachineMenu({ m }: { m: Machine }) {
  return <RowMenu row label={`Actions for ${m.hostname}`} items={machineMenuItems(m, toClipboard)} />;
}
