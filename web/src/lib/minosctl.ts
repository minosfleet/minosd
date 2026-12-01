// The one minosctl command of each wizard: attach with the one-time link,
// detach by the cluster's id, on the owner's own files and contexts, always
// named. The four fields are remembered per cluster in this browser. The
// command is the one place its text is written; nothing here makes a request.

import type { FetchTrust } from "../api/gen/minosd.schemas";
import { shellQuote } from "./attachcmds";
import { safeUrl } from "./attachlink";

/** The owner's files for one cluster, and the contexts in them. */
export interface Files {
  kubeconfig: string;
  kubeContext: string;
  talosconfig: string;
  talosContext: string;
}

/** What stands in the command for a field left empty. */
export const PLACEHOLDERS: Files = {
  kubeconfig: "KUBECONFIG_FILE",
  kubeContext: "KUBE_CONTEXT",
  talosconfig: "TALOSCONFIG_FILE",
  talosContext: "TALOS_CONTEXT",
};

/** What stands for the hub's certificate authority when the link gives no pin and the hub is not publicly trusted. */
export const LINK_CA_PLACEHOLDER = "HUB_CA_FILE";

// A word a POSIX shell reads as it is: no quote, space, glob, $, ~ or ;.
const PLAIN = /^[A-Za-z0-9@._:/+=,-]+$/;
const PIN = /^sha256\/\/[A-Za-z0-9+/]{43}=$/;

/** A typed value as one shell word: as it is when plain, else in single quotes; the placeholder when empty. */
export function word(value: string, placeholder: string): string {
  const s = value.trim();
  if (!s) {
    return placeholder;
  }
  return PLAIN.test(s) ? s : shellQuote(s);
}

/** A file's path as one shell word; a leading ~/ stays outside the quotes, so that the shell expands it. */
export function pathWord(value: string, placeholder: string): string {
  const s = value.trim();
  if (s.startsWith("~/") && s.length > 2) {
    return `~/${word(s.slice(2), placeholder)}`;
  }
  return word(s, placeholder);
}

function fileFlags(f: Files): string[] {
  return [
    `--kubeconfig ${pathWord(f.kubeconfig, PLACEHOLDERS.kubeconfig)} --kube-context ${word(f.kubeContext, PLACEHOLDERS.kubeContext)}`,
    `--talosconfig ${pathWord(f.talosconfig, PLACEHOLDERS.talosconfig)} --talos-context ${word(f.talosContext, PLACEHOLDERS.talosContext)}`,
  ];
}

/** How minosctl trusts the hub when it fetches the link: nothing more, the pin, or a CA file the owner names. */
function trustFlag(trust: FetchTrust): string {
  if (trust.publiclyTrusted) {
    return "";
  }
  if (trust.pin && PIN.test(trust.pin)) {
    return `--pin ${shellQuote(trust.pin)}`;
  }
  return `--link-ca-file ${LINK_CA_PLACEHOLDER}`;
}

/** Lines joined by a backslash and a newline: one command, as it is copied. */
function continued(parts: string[]): string[] {
  const kept = parts.filter(Boolean);
  return kept.map((p, i) => (i === 0 ? p : `  ${p}`) + (i < kept.length - 1 ? " \\" : ""));
}

/** The add wizard's command; [] when the hub gave an address no command can carry. */
export function attachCommand(p: { url: string; trust: FetchTrust; clusterId: string; files: Files }): string[] {
  if (!safeUrl(p.url)) {
    return [];
  }
  return continued([`minosctl attach --link ${shellQuote(p.url)}`, `${trustFlag(p.trust)} --cluster-id ${word(p.clusterId, "CLUSTER_ID")}`.trim(), ...fileFlags(p.files)]);
}

/** The remove wizard's command. */
export function detachCommand(p: { clusterId: string; files: Files }): string[] {
  return continued([`minosctl detach --cluster-id ${word(p.clusterId, "CLUSTER_ID")}`, ...fileFlags(p.files)]);
}

/** The kube context and file as kubectl flags, for the checks a wizard gives. */
export function kubeFlags(f: Files): string {
  return `--kubeconfig ${pathWord(f.kubeconfig, PLACEHOLDERS.kubeconfig)} --context ${word(f.kubeContext, PLACEHOLDERS.kubeContext)}`;
}

// ---------------------------------------------------------------- remembered per cluster

/** The keys of a cluster's fields; the kube context's is the one the cluster's other commands share. */
export function keysOf(clusterId: string): Files {
  return {
    kubeconfig: `minosd.kubeconfig.${clusterId}`,
    kubeContext: `minosd.kubeContext.${clusterId}`,
    talosconfig: `minosd.talosconfig.${clusterId}`,
    talosContext: `minosd.talosContext.${clusterId}`,
  };
}

const FIELDS = ["kubeconfig", "kubeContext", "talosconfig", "talosContext"] as const;

function read(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

/** The fields last typed for a cluster in this browser; the contexts default to admin@NAME and NAME. */
export function loadFiles(clusterId: string, name: string): Files {
  const k = keysOf(clusterId);
  return {
    kubeconfig: read(k.kubeconfig) ?? "",
    kubeContext: read(k.kubeContext) ?? `admin@${name}`,
    talosconfig: read(k.talosconfig) ?? "",
    talosContext: read(k.talosContext) ?? name,
  };
}

/** Keeps the fields of a cluster in this browser; storage that is blocked keeps them only while the panel is open. */
export function saveFiles(clusterId: string, f: Files): void {
  const k = keysOf(clusterId);
  for (const field of FIELDS) {
    try {
      localStorage.setItem(k[field], f[field]);
    } catch {
      // Blocked storage: nothing to keep.
    }
  }
}
