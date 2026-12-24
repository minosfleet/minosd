// A check of an upgrade made before the request, as the wizard shows it:
// the agent's answer (an UpgradeCheckRequest) turned into rows, each with a
// mark, words and what a person confirms by name.

import type { ManifestChange, UpgradeCheckRequest, UpgradeFinding, UpgradeKind } from "../api/gen/minosd.schemas";
import { plural } from "./format";
import { machineReasonWords } from "./upgrade";

/** The rows an agent's check answers. */
export type AgentRow = "removedApis" | "removedFlags" | "imageSignatures" | "bootstrapManifests" | "installer" | "other";

export interface Row {
  key: AgentRow;
  name: string;
  mark: [string, string];
  says: string;
  findings: UpgradeFinding[];
  manifests: readonly ManifestChange[];
}

const NAMES: Record<AgentRow, string> = {
  removedApis: "Removed APIs",
  removedFlags: "Removed flags",
  imageSignatures: "Image signatures",
  bootstrapManifests: "Bootstrap manifests",
  installer: "Installer and signature",
  other: "The agent's check",
};

/** The rows of a kind, in their order. */
export function agentRows(kind: UpgradeKind): AgentRow[] {
  return kind === "kubernetes" ? ["removedApis", "removedFlags", "imageSignatures", "bootstrapManifests"] : ["installer"];
}

export function agentRowName(k: AgentRow): string {
  return NAMES[k];
}

/** The refusals that say an image's or an installer's signature is not the right one: nobody can accept these. */
const SIGNATURE = new Set([
  "imageSignatureMissing",
  "imageSignatureInvalid",
  "imageSignerOther",
  "imageSignatureOtherImage",
  "signatureMissing",
  "signatureInvalid",
  "signerNotFactory",
  "otherDigest",
  "notSignature",
  "otherInstaller",
]);

/** The refusals the Options step answers: another schematic, or a machine left out. */
const SCHEMATIC_WORDS = new Set(["schematicUnknown", "extensionsNoSchematic", "schematicNotAcknowledged", "schematicNotExtensionsOnly", "ownSchematicNotExtensionsOnly", "notFactory"]);

const MANIFESTS = new Set(["manifestsOutsideSync", "manifestsUnread", "manifestsDiffer"]);

/** The row a refusal belongs to. */
function rowOf(why: string, kind: UpgradeKind): AgentRow {
  if (kind === "talos") {
    return SIGNATURE.has(why) || SCHEMATIC_WORDS.has(why) || ["registryUnreachable", "installerNotFound", "installerRefusesConfig", "kernelArgsConflict", "secureBoot", "stockOtherArch"].includes(why) ? "installer" : "other";
  }
  if (SIGNATURE.has(why) || ["imageNotFound", "imageRegistryUnreachable", "imageRepositoryNotChecked"].includes(why)) {
    return "imageSignatures";
  }
  if (MANIFESTS.has(why)) {
    return "bootstrapManifests";
  }
  return why === "preCheckUnread" ? "removedFlags" : "other";
}

/** A name list in words: "a", "a and b", "a, b and c". */
function listed(names: string[]): string {
  const last = names.at(-1) ?? "";
  return names.length < 2 ? last : `${names.slice(0, -1).join(", ")} and ${last}`;
}

/** A finding as it is named, and what the version does with it. minor is the version's minor, as 1.37. */
export function findingWords(f: UpgradeFinding, minor: string, host: (m: { machine: string; machineId?: string }) => string): { what: string; why: string } {
  const at = f.machines.length > 0 ? ` on ${listed(f.machines.map(host))}` : "";
  const who = f.component === "kubelet" ? "The kubelet" : (f.component ?? "The component");
  switch (f.kind) {
    case "api":
      return { what: `${f.value}, ${plural(f.objects ?? 0, "object")}`, why: `Kubernetes ${minor} does not serve this API.` };
    case "featureGate":
      return { what: `feature gate ${f.value}, ${f.component ?? ""}${at}`, why: `${who} does not start with this gate. Remove it from the configuration first.` };
    case "admissionPlugin":
      return { what: `admission plugin ${f.value}, ${f.component ?? ""}${at}`, why: `${who} does not start with this plugin. Remove it from the configuration first.` };
    default:
      return { what: `--${f.value.replace(/^--/, "")}, ${f.component ?? ""}${at}`, why: `${who} does not start with this flag. Remove it from the configuration first.` };
  }
}

/** A confirmed finding by its name in a request, as words: "flag/kubelet/x" is "--x, kubelet". */
export function findingName(name: string): string {
  const [kind, component, ...value] = name.split("/");
  const v = value.join("/");
  return kind === "api" ? v : `${kind === "flag" ? `--${v.replace(/^--/, "")}` : v}, ${component ?? ""}`;
}

/** An object of the manifests as it is named: "DaemonSet kube-system/kube-proxy". A Secret has no name here. */
export function manifestName(m: ManifestChange): string {
  const at = [m.namespace, m.name].filter(Boolean).join("/");
  return at ? `${m.kind} ${at}${m.name ? "" : " (name hidden)"}` : m.kind;
}

/** What the sync would write, counted: "5 changed, 1 created, 1 deleted". */
export function manifestsCount(ms: readonly ManifestChange[], more: boolean): string {
  const n = (a: string) => ms.filter((m) => m.action === a).length;
  const parts = [
    [n("change"), "changed"],
    [n("create"), "created"],
    [n("delete"), "deleted"],
  ].filter(([k]) => Number(k) > 0);
  return `${plural(ms.length, "object")}${more ? " and more" : ""}: ${parts.map(([k, w]) => `${k} ${w}`).join(", ")}.`;
}

/** What the wizard may do with an answer. */
export interface Verdict {
  rows: Row[];
  /** What still stops the next step, in words; "" for nothing. */
  stops: string;
}

/**
 * The answer as rows. confirmed are the names a person ticked, leave their
 * word to leave the bootstrap manifests alone. A refusal about one machine,
 * or one another schematic answers, does not stop the wizard: the options
 * can leave the machine out or name a schematic, and the agent looks again.
 * A signature stops it always.
 */
export function readCheck(c: UpgradeCheckRequest, confirmed: ReadonlySet<string>, leave: boolean, host: (m: { machine: string; machineId?: string }) => string): Verdict {
  const why = c.refusedBecause ?? "";
  const at = why ? rowOf(why, c.kind) : undefined;
  const left = leave && MANIFESTS.has(why);
  const keys = agentRows(c.kind);
  const rows = (at === "other" ? [...keys, at] : keys).map((key): Row => {
    const row: Row = { key, name: NAMES[key], mark: ["PASS", "ok"], says: "", findings: [], manifests: [] };
    if (key === "removedApis" || key === "removedFlags") {
      row.findings = c.findings.filter((f) => (f.kind === "api") === (key === "removedApis"));
    }
    if (key === at) {
      const words = machineReasonWords(why);
      const on = c.refusedOn ? `${host(c.refusedOn)}: ` : "";
      row.mark = ["FAIL", "crit"];
      row.says = `${on}${on ? words : words.charAt(0).toUpperCase() + words.slice(1)}.${SIGNATURE.has(why) ? " This can't be skipped." : ""}`;
      if (left) {
        row.mark = ["SKIPPED", "off"];
      }
      return row;
    }
    if (row.findings.length > 0) {
      const open = row.findings.some((f) => !confirmed.has(f.name));
      row.mark = open ? ["CONFIRM", "warn"] : ["CONFIRMED", "off"];
      row.says = c.findingsMore ? "There are more than one check names." : "";
      return row;
    }
    if (why) {
      row.mark = ["NOT REACHED", "off"];
      row.says = "The check stopped at the one that failed.";
      return row;
    }
    switch (key) {
      case "removedApis":
      case "removedFlags":
        row.says = "None in use.";
        break;
      case "imageSignatures":
        row.says = "The agent verified every image.";
        break;
      case "installer":
        row.says = "The agent verified every machine's installer.";
        break;
      case "bootstrapManifests":
        if (leave) {
          row.mark = ["SKIPPED", "off"];
        } else if (!c.manifestsRead) {
          row.mark = ["NOT READ", "off"];
          row.says = "The agent could not compare them with the cluster. The upgrade still syncs them last.";
        } else if (c.manifests.length > 0) {
          row.mark = ["CHANGES", "off"];
        } else {
          row.says = "Nothing to change.";
        }
        row.manifests = c.manifests;
        break;
    }
    return row;
  });
  const open = c.findings.filter((f) => !confirmed.has(f.name)).length;
  let stops = "";
  if (why && !left && (SIGNATURE.has(why) || (!c.refusedOn && !SCHEMATIC_WORDS.has(why)))) {
    stops = SIGNATURE.has(why) ? "A signature can't be skipped." : "The agent would refuse this upgrade now.";
  } else if (c.findingsMore) {
    stops = "Too many findings to confirm here. Remove some and check again.";
  } else if (open > 0) {
    stops = `Confirm ${plural(open, "finding")} to continue.`;
  }
  return { rows, stops };
}

/** Why there is no answer, in words. */
export function noCheckWords(failure: string | undefined): string {
  switch (failure) {
    case "timedOut":
      return "The check took too long.";
    case "superseded":
      return "Another upgrade started meanwhile.";
    case "agentLost":
      return "The agent did not answer the check.";
    default:
      return "The check did not run.";
  }
}
