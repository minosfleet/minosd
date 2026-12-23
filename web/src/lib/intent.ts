// The words of a cluster's intent: how a path stands on a node, why the hub
// refused a part of the text, and how the nodes of a cluster add up. The
// enums of the contract are open: a value this interface does not know is
// shown plainly, never dropped.

import type { ClusterIntent, IntentPathResult, IntentPathSummary, IntentRefusalReason, IntentReport } from "../api/gen/minosd.schemas";
import type { Tone } from "./attention";

/** A tag that settings take and patches refuse. One in a comment counts too: it only skips Format. */
const SETTINGS_TAG = /(^|[\s[{,])!(kept|remove|replace)\b/;

/**
 * Whether the hub's Format reads this text of the intent: it reads patches, and settings while they
 * hold no tag of their own.
 */
export const textFormatted = (i: Pick<ClusterIntent, "form"> | undefined, text: string): boolean => i?.form !== "whole" && !(i?.form === "settings" && SETTINGS_TAG.test(text));

/** The form a text is checked in, named in the request only when it is not patches. */
export const checkedForm = (i: Pick<ClusterIntent, "form"> | undefined): "settings" | undefined => (i?.form === "settings" ? "settings" : undefined);

/** The states of a path on a node, worst first, with how each is shown. */
export const states = [
  { state: "invalid", tone: "crit", word: "invalid" },
  { state: "differs", tone: "warn", word: "differs" },
  // Only of an intent of the whole form: the node holds a field the intent does not.
  { state: "extra", tone: "warn", word: "set only on the machine" },
  { state: "absent", tone: "off", word: "absent" },
  { state: "matches", tone: "ok", word: "matches" },
] as const satisfies readonly { state: string; tone: Tone | "ok"; word: string }[];

export type ShownState = (typeof states)[number]["state"];

/**
 * How a node stands as a whole: its worst path, or "not compared" when its report is not against the current version.
 * A state this interface does not know is given as it is: such a node is never one that matches.
 */
export function worstOf(r: IntentReport): string {
  if (r.comparison !== "current") {
    return "notCompared";
  }
  for (const s of states) {
    // Fields the agent counted and did not name are extra too.
    if ((s.state !== "matches" && r.paths.some((p) => p.state === s.state)) || (s.state === "extra" && (r.unnamedExtra ?? 0) > 0)) {
      return s.state;
    }
  }
  return r.paths.find((p) => p.state !== "matches")?.state ?? "matches";
}

/**
 * The paths of a report that do not match, and how many they are with the
 * fields the agent counted and did not name: those are in no path, so a
 * count of the paths alone would say "0" of a machine that differs.
 */
export function offOf(r: IntentReport | undefined): { n: number; named: IntentPathResult[] } {
  const named = (r?.paths ?? []).filter((x) => x.state !== "matches");
  return { n: named.length + (r?.unnamedExtra ?? 0), named };
}

/** Why a part was refused, in a few words. Never a value of the text: the hub sends none. */
export function reasonWords(reason: IntentRefusalReason | string): string {
  switch (reason) {
    case "keyMaterial":
      return "A private key. Set keys with talosctl.";
    case "redactedPath":
      return "Talos hides this field, so it could never be compared.";
    case "secretField":
      return "A document that exists to carry a registry's credentials. Set it with talosctl.";
    case "json6902":
      return "A JSON patch. Write it as a strategic-merge patch.";
    case "notYaml":
      return "Not YAML the hub takes: no anchors, aliases or repeated keys.";
    case "notConfigDocument":
      return "Not a Talos configuration document.";
    case "duplicateDocument":
      return "A second document of this kind. Merge it into the first.";
    case "empty":
      return "No document, only comments or blank lines.";
    case "headerOnly":
      return "A document of its header alone names no field, so it could not be compared. Give it one, with its usual value if need be (for a kernel module, parameters: []).";
    case "unknownField":
      return "Talos has no field of this name here.";
    case "invalidValue":
      return "Talos cannot read this value as the field's.";
    case "patchDirective":
      return "A merge directive. Only a node label or taint key may hold one: $patch: delete removes it.";
    case "identityValue":
      return "The cluster's identity or a machine's type: it stays on the machines as it is. Leave it out, or write !kept where the text is the whole configuration.";
    case "ownedByUpgrades":
      return "An image the upgrades set. Leave it out, and change the version on the Upgrades page.";
    case "keptMisplaced":
      return "!kept stands only where the machine keeps a secret or the cluster's identity.";
    case "limit":
      return "Over a limit: at most 1,000 paths of bounded length, 2,000 keys in one map and 100 levels. A very long document takes few empty fields.";
    default:
      return `Refused (${reason}).`;
  }
}

/** The key of a path: its document and its path. */
export const pathKey = (p: Pick<IntentPathResult, "document" | "path" | "layerId">) => `${p.layerId ?? ""}\u0000${p.document}\u0000${p.path}`;

/** A field of the v1alpha1 document that a Talos line moved into a document of its own. */
export interface MovedField {
  /** The first Talos line, major and minor, where the old field is refused. */
  since: readonly [number, number];
  /** The old field, as the agent's message names it. */
  from: string;
  /** The document that holds it now, and its key there (same shape as before). */
  kind: string;
  to: string;
  /** What it is, in words: "On Talos 1.14 node labels are in …". */
  what: string;
}

/**
 * The fields Talos moved, in one place. Checked against the Talos machinery v1.14.5
 * (config/types/k8s/node.go: KubeNodeConfigV1Alpha1.V1Alpha1ConflictValidate refuses each old
 * field while the configuration holds a KubeNodeConfig, which `talosctl gen config` of 1.14
 * writes: internal/intent/testdata/corpus/gen-config-1.14-*.yaml), and against the agent's
 * message for it (internal/agent/compare/compare_test.go, TestAPartTheMachineWouldRefuse:
 * "the patched configuration fails Talos validation at machine.nodeLabels" on 1.14).
 */
export const movedFields: readonly MovedField[] = [
  { since: [1, 14], from: "machine.nodeLabels", kind: "KubeNodeConfig", to: "labels", what: "node labels" },
  { since: [1, 14], from: "machine.nodeAnnotations", kind: "KubeNodeConfig", to: "annotations", what: "node annotations" },
  { since: [1, 14], from: "machine.nodeTaints", kind: "KubeNodeConfig", to: "taints", what: "node taints" },
  { since: [1, 14], from: "machine.kubelet.nodeIP", kind: "KubeNodeConfig", to: "nodeIP", what: "the kubelet's node IP" },
  { since: [1, 14], from: "machine.kubelet.registerWithFQDN", kind: "KubeNodeConfig", to: "registerWithFQDN", what: "registerWithFQDN" },
  { since: [1, 14], from: "machine.kubelet.skipNodeRegistration", kind: "KubeNodeConfig", to: "skipNodeRegistration", what: "skipNodeRegistration" },
  // Talos 1.14 refuses cluster.apiServer, controllerManager and scheduler beside their own documents
  // (config/types/k8s of the machinery: "... config is already set in v1alpha1 config (.cluster.apiServer)"),
  // whose extraArgs keep the name; the agent's message names the section, "... at cluster.apiServer".
  { since: [1, 14], from: "cluster.apiServer.extraArgs", kind: "KubeAPIServerConfig", to: "extraArgs", what: "the API server's arguments" },
  { since: [1, 14], from: "cluster.controllerManager.extraArgs", kind: "KubeControllerManagerConfig", to: "extraArgs", what: "the controller manager's arguments" },
  { since: [1, 14], from: "cluster.scheduler.extraArgs", kind: "KubeSchedulerConfig", to: "extraArgs", what: "the scheduler's arguments" },
];

/** A Talos version's line as major and minor ("v1.14.5" -> [1, 14]), or undefined. */
function lineOf(version: string | undefined): [number, number] | undefined {
  const m = /^v?(\d+)\.(\d+)\./.exec(version ?? "");
  return m ? [Number(m[1]), Number(m[2])] : undefined;
}

/**
 * The moved field an invalid path's message names on a machine of that Talos version, with the
 * line in words ("1.14"); undefined when the message names no moved field or the line predates it.
 */
export function movedFor(message: string | undefined, talosVersion: string | undefined): { field: MovedField; line: string } | undefined {
  const at = / at (\S+)$/.exec(message ?? "")?.[1];
  const line = lineOf(talosVersion);
  if (!at || !line) {
    return undefined;
  }
  const since = (f: MovedField) => line[0] > f.since[0] || (line[0] === f.since[0] && line[1] >= f.since[1]);
  // The field itself or a path under it; else the one moved field under the section the message names.
  const under = movedFields.filter((f) => since(f) && f.from.startsWith(`${at}.`));
  const field = movedFields.find((f) => since(f) && (at === f.from || at.startsWith(`${f.from}.`))) ?? (under.length === 1 ? under[0] : undefined);
  return field ? { field, line: `${line[0]}.${line[1]}` } : undefined;
}

/**
 * The owner's own block of a moved field, written as the document that holds it now; undefined
 * when the text has no such block. A plain reading of the YAML by indentation: the block keeps
 * its lines as the owner wrote them.
 */
export function movedText(patches: string, f: MovedField): string | undefined {
  const names = f.from.split(".");
  const lines = patches.split("\n");
  const indent = (l: string) => l.length - l.trimStart().length;
  const key = (l: string) => /^\s*([A-Za-z][A-Za-z0-9]*):(.*)$/.exec(l);
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? "";
    const m = key(line);
    if (!m || m[1] !== names[names.length - 1]) {
      continue;
    }
    // Its parents, read upwards by indentation, must be the field's own.
    const own = indent(line);
    const parents: string[] = [];
    for (let j = i - 1, at = own; j >= 0 && at > 0; j--) {
      const l = lines[j] ?? "";
      if (!l.trim() || l.trimStart().startsWith("#") || indent(l) >= at) {
        continue;
      }
      if (l.startsWith("---")) {
        break;
      }
      at = indent(l);
      parents.unshift(key(l)?.[1] ?? "");
    }
    if (parents.join(".") !== names.slice(0, -1).join(".")) {
      continue;
    }
    const body: string[] = [];
    // Comments no deeper than the field itself do not end its block: kept if the block goes on after them.
    let comments: string[] = [];
    for (let j = i + 1; j < lines.length; j++) {
      const l = lines[j] ?? "";
      if (!l.trim()) {
        continue;
      }
      if (indent(l) <= own) {
        if (l.trimStart().startsWith("#")) {
          comments.push(`  ${l.trim()}`);
          continue;
        }
        break;
      }
      body.push(...comments, l.slice(own));
      comments = [];
    }
    const rest = (m[2] ?? "").trimEnd();
    if (!rest.trim() && !body.length) {
      return undefined;
    }
    return [`apiVersion: v1alpha1`, `kind: ${f.kind}`, `${f.to}:${rest}`, ...body].join("\n");
  }
  return undefined;
}

/** A path some machine does not match, or the hub refuses: shown without asking. */
export function isOff(p: IntentPathSummary): boolean {
  return Boolean(p.refused || p.invalid || p.differs || p.absent);
}
