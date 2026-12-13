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

/**
 * The add wizard's command; [] when the hub gave an address no command can
 * carry. The link is not in it: minosctl asks for it on the terminal and
 * does not show it, so it is in no shell history and no list of processes.
 */
export function attachCommand(p: { url: string; trust: FetchTrust; clusterId: string; files: Files }): string[] {
  if (!safeUrl(p.url)) {
    return [];
  }
  return continued([`minosctl attach --link -`, `${trustFlag(p.trust)} --cluster-id ${word(p.clusterId, "CLUSTER_ID")}`.trim(), ...fileFlags(p.files)]);
}

/** What stands for the address agents dial and the agent's image when the hub did not give them. */
export const HUB_URL_PLACEHOLDER = "HUB_URL";
export const AGENT_IMAGE_PLACEHOLDER = "AGENT_IMAGE";
/** The file the join token dialog saves the hub's link CA certificate as. */
export const HUB_CA_FILE = "hub-ca.pem";

const IMAGE = /^[a-z0-9][a-z0-9.:/_-]*(:[A-Za-z0-9._-]+)?@sha256:[0-9a-f]{64}$/;

// PEM certificates, base64 lines between their markers: nothing a shell
// reads in a quoted heredoc, and no line that would end it.
const PEM = /^(-----BEGIN CERTIFICATE-----\n(?:[A-Za-z0-9+/=]{1,76}\n)+-----END CERTIFICATE-----\n?)+$/;

/**
 * The join token dialog's commands, each copied on its own. The first
 * writes the hub's link CA certificate (public: the hub serves it to
 * anyone) into the file the second names, on the machine that runs it; it
 * is absent when the hub gave no certificate. The second attaches with
 * the hub's address, that file and the agent's image, which minosctl
 * checks; minosctl asks for the token on the terminal and does not show it.
 */
export function joinCommand(p: { clusterId: string; hubUrl?: string; agentImage?: string; authority?: string; files: Files }): { ca: string[] | null; attach: string[] } {
  const url = p.hubUrl && safeUrl(p.hubUrl) ? shellQuote(p.hubUrl) : HUB_URL_PLACEHOLDER;
  const image = p.agentImage && IMAGE.test(p.agentImage) ? p.agentImage : AGENT_IMAGE_PLACEHOLDER;
  const pem = p.authority?.replace(/\r\n/g, "\n");
  return {
    ca: pem && PEM.test(pem) && !pem.split("\n").includes("EOF") ? [`cat > ${HUB_CA_FILE} <<'EOF'`, ...pem.trimEnd().split("\n"), "EOF"] : null,
    attach: continued([`minosctl attach --apply --join-token - --cluster-id ${word(p.clusterId, "CLUSTER_ID")}`, `--hub-url ${url} --hub-ca-file ${HUB_CA_FILE}`, `--agent-image ${image}`, ...fileFlags(p.files)]),
  };
}

/** The remove wizard's command. */
export function detachCommand(p: { clusterId: string; files: Files }): string[] {
  return continued([`minosctl detach --cluster-id ${word(p.clusterId, "CLUSTER_ID")}`, ...fileFlags(p.files)]);
}

/** The kube context and file as kubectl flags, for the checks a wizard gives. */
export function kubeFlags(f: Files): string {
  return `--kubeconfig ${pathWord(f.kubeconfig, PLACEHOLDERS.kubeconfig)} --context ${word(f.kubeContext, PLACEHOLDERS.kubeContext)}`;
}

/** A check command with the cluster's files and contexts, so that talosctl and kubectl never fall back to the current context. */
export function withFiles(command: string, f: Files): string {
  if (command.startsWith("talosctl ")) {
    return `talosctl ${talosFlags(f)} ${command.slice("talosctl ".length)}`;
  }
  if (command.startsWith("kubectl ")) {
    return `kubectl ${kubeFlags(f)} ${command.slice("kubectl ".length)}`;
  }
  return command;
}

/** The Talos context and file as talosctl flags. */
export function talosFlags(f: Files): string {
  return `--talosconfig ${pathWord(f.talosconfig, PLACEHOLDERS.talosconfig)} --context ${word(f.talosContext, PLACEHOLDERS.talosContext)}`;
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

/** The fields last typed for a cluster in this browser; empty until typed, so the command shows a placeholder, never a guess. */
export function loadFiles(clusterId: string): Files {
  const k = keysOf(clusterId);
  return {
    kubeconfig: read(k.kubeconfig) ?? "",
    kubeContext: read(k.kubeContext) ?? "",
    talosconfig: read(k.talosconfig) ?? "",
    talosContext: read(k.talosContext) ?? "",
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
