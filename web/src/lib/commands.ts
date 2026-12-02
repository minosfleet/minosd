// Commands the owner is invited to run with their own talosconfig and
// kubeconfig. A machine's hostname and addresses are text that its cluster's
// agent reported: the hub limits their length and nothing else, and an agent
// may lie. Such a text is put into a command only when it is an IP address
// or a host name and nothing more; anything else leaves a placeholder in the
// command and is shown apart from it, as data.

import type { Machine } from "../api/gen/minosd.schemas";

/** What stands in a command where a reported value was not put. */
export const ADDRESS_PLACEHOLDER = "MACHINE_ADDRESS";
export const NODE_PLACEHOLDER = "NODE_NAME";

const label = /^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$/;

/** An RFC 1123 host name: labels of letters, digits and dashes, 253 characters at most. */
export function isHostName(s: string): boolean {
  return s.length > 0 && s.length <= 253 && s.split(".").every((l) => label.test(l));
}

/** An IPv4 address in dotted decimal. */
export function isIPv4(s: string): boolean {
  const parts = s.split(".");
  return parts.length === 4 && parts.every((p) => /^(0|[1-9][0-9]{0,2})$/.test(p) && Number(p) <= 255);
}

/** An IPv6 address, without a zone: groups of hexadecimal digits, "::" once at most, an IPv4 tail allowed. */
export function isIPv6(s: string): boolean {
  if (s.length < 2 || s.length > 45 || !/^[0-9A-Fa-f:.]+$/.test(s)) {
    return false;
  }
  const halves = s.split("::");
  if (halves.length > 2) {
    return false;
  }
  const groups = halves.flatMap((h) => (h === "" ? [] : h.split(":")));
  let n = 0;
  for (const [i, g] of groups.entries()) {
    if (i === groups.length - 1 && g.includes(".")) {
      if (!isIPv4(g)) {
        return false;
      }
      n += 2;
    } else if (/^[0-9A-Fa-f]{1,4}$/.test(g)) {
      n += 1;
    } else {
      return false;
    }
  }
  return halves.length === 2 ? n <= 7 : n === 8;
}


function isControl(code: number): boolean {
  return code < 0x20 || (code >= 0x7f && code <= 0x9f) || code === 0x2028 || code === 0x2029;
}

/** Whether a text has a line break or another control character. */
export function hasControl(s: string): boolean {
  return Array.from(s).some((c) => isControl(c.codePointAt(0) ?? 0));
}

/** A reported text the way data is shown: quoted, control characters escaped, cut at 80 characters. */
export function asData(s: string): string {
  const cut = s.length > 80 ? `${s.slice(0, 80)}…` : s;
  const shown = Array.from(cut, (c) => {
    const code = c.codePointAt(0) ?? 0;
    return isControl(code) ? `\\u${code.toString(16).padStart(4, "0")}` : c === '"' || c === "\\" ? `\\${c}` : c;
  }).join("");
  return `"${shown}"`;
}

export interface MachineCommands {
  commands: string[];
  /** What was reported and not put into a command, with what stands there instead. */
  withheld: { what: string; value: string; placeholder: string }[];
}

/** The commands that read a machine with the standard tools alone. */
export function machineCommands(m: Pick<Machine, "hostname" | "addresses">): MachineCommands {
  const withheld: MachineCommands["withheld"] = [];
  let addr = m.addresses.find((a) => isIPv4(a) || isIPv6(a));
  if (addr === undefined && isHostName(m.hostname)) {
    addr = m.hostname;
  }
  if (addr === undefined) {
    addr = ADDRESS_PLACEHOLDER;
    withheld.push({ what: m.addresses.length ? "address" : "hostname", value: m.addresses[0] ?? m.hostname, placeholder: ADDRESS_PLACEHOLDER });
  }
  // A machine is named by its host name when the agent sends it (Talos
  // names the node after it by default), else by its address, the node's
  // InternalIP: kubectl then finds the node by that column, not by name.
  let node = `kubectl get node ${m.hostname} -o wide`;
  if (isIPv4(m.hostname) || isIPv6(m.hostname)) {
    node = "kubectl get nodes -o wide   # the machine's address is usually its node's INTERNAL-IP";
  } else if (!isHostName(m.hostname)) {
    withheld.push({ what: "hostname", value: m.hostname, placeholder: NODE_PLACEHOLDER });
    node = `kubectl get node ${NODE_PLACEHOLDER} -o wide`;
  }
  return {
    commands: [
      `talosctl -n ${addr} version`,
      `talosctl -n ${addr} get machinestatus`,
      `talosctl -n ${addr} get machineconfig -o yaml   # prints the machine's keys and tokens: not on a shared screen`,
      node,
    ],
    withheld,
  };
}
