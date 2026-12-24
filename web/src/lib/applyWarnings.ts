// The warnings an apply of the intent carries: what each word means, and
// which of them a request must acknowledge on the Talos lines of the
// machines it reaches (the intent's applyWarnings, per line). The hub holds
// a request to exactly that set (409 warningsNotAcknowledged otherwise).

import type { ApplyWarning, ApplyWarningPath, ApplyWarningsLine } from "../api/gen/minosd.schemas";

/** What each warning means, in one sentence. */
export const WARNING_WORDS: Record<ApplyWarning, string> = {
  mayCutNetwork: "May cut the machine off the network; the change then rolls back automatically. The first link or DHCP document turns off default DHCP: add a DHCPv4Config if the machine relies on it.",
  renamesNode: "Renames the node. The old Node object stays until you delete it; after a rollback the machine may need a reboot.",
  restartsKubelet: "The kubelet restarts.",
  restartsContainerd: "containerd restarts.",
  restartsControlPlanePods: "Control plane static pods restart.",
  nextBoot: "Takes effect after the next reboot.",
  nextUpgrade: "Takes effect at the next Talos upgrade.",
  nextEtcdStart: "Takes effect when etcd restarts.",
  notUndone: "Rollback and revert don't undo this change. Remove it with talosctl.",
  removesDocument: "Removes a whole document from the machine configuration.",
  overwritesChange: "Overwrites a value changed outside minosd. To keep it, add it to the configuration first.",
  returnsToDefault: "Not set in the configuration: returns to the Talos default.",
  mayBlockImages: "Changes registry or image verification settings; image pulls may fail.",
  createdOnlyIfMissing: "Talos creates this manifest only if missing; an existing object is not updated.",
  noEffect: "Talos ignores this field after installation.",
  notTriedByMinosd: "Not tested with minosd: the effect on a running machine is unknown.",
};

/** Each warning's short name, before its sentence. */
export const WARNING_NAMES: Record<ApplyWarning, string> = {
  mayCutNetwork: "May cut the network",
  renamesNode: "Node rename",
  restartsKubelet: "kubelet restart",
  restartsContainerd: "containerd restart",
  restartsControlPlanePods: "Control plane pods restart",
  nextBoot: "After reboot",
  nextUpgrade: "After Talos upgrade",
  nextEtcdStart: "After etcd restart",
  notUndone: "Not undone by rollback or revert",
  removesDocument: "Document removal",
  overwritesChange: "Overwrites a change",
  returnsToDefault: "Returns to default",
  mayBlockImages: "Image pulls may fail",
  createdOnlyIfMissing: "Created once",
  noEffect: "No effect",
  notTriedByMinosd: "Untested",
};

/** The Talos line ("1.14") of a version tag, or "". */
export function lineOf(tag: string | undefined): string {
  const m = /^v(\d+)\.(\d+)\./.exec(tag ?? "");
  return m ? `${m[1]}.${m[2]}` : "";
}

export interface Needed {
  /** The warnings to acknowledge, each once, in the order the hub lists them. */
  words: ApplyWarning[];
  /** The documents and paths of each warning, as "Document/path". */
  paths: Map<ApplyWarning, string[]>;
  /** The paths the manage mode never changes on those lines. */
  notApplied: ApplyWarningPath[];
  /** Whole form: the machines of those lines with no current comparison, left out of the warnings. */
  notCompared: number;
}

const ORDER = Object.keys(WARNING_WORDS) as ApplyWarning[];

function where(p: ApplyWarningPath): string {
  return p.path ? `${p.document} · ${p.path}` : p.document;
}

/** What a request must acknowledge on lines (null: every line of the read). */
export function needed(read: readonly ApplyWarningsLine[] | undefined, lines: readonly string[] | null): Needed {
  const words = new Set<ApplyWarning>();
  const paths = new Map<ApplyWarning, string[]>();
  const notApplied: ApplyWarningPath[] = [];
  const seen = new Set<string>();
  let notCompared = 0;
  for (const l of read ?? []) {
    if (lines && !lines.includes(l.line)) {
      continue;
    }
    notCompared += l.notCompared ?? 0;
    l.warnings.forEach((w) => words.add(w));
    for (const p of l.paths) {
      const at = where(p);
      if (p.notApplied) {
        if (!seen.has(at)) {
          seen.add(at);
          notApplied.push(p);
        }
        continue;
      }
      for (const w of p.warnings) {
        const list = paths.get(w) ?? [];
        if (!list.includes(at)) {
          list.push(at);
        }
        paths.set(w, list);
      }
    }
  }
  return { words: ORDER.filter((w) => words.has(w)), paths, notApplied, notCompared };
}

/** The words a 409 named, in the hub's order, as what to acknowledge. */
export function fromProblem(words: readonly ApplyWarning[] | undefined): Needed {
  return { words: ORDER.filter((w) => words?.includes(w)), paths: new Map(), notApplied: [], notCompared: 0 };
}

export { where as warningPath };

/** Why the manage mode does not change a path, in words: from the rule the hub names, or the general one. */
export function notAppliedWhy(p: ApplyWarningPath): string {
  switch (p.notAppliedFor) {
    case "talosDenies":
      return "Talos manages this argument itself.";
    case "needsReboot":
      return "Needs a reboot on Talos 1.13. Set it with talosctl.";
    case "argumentName":
      return "Unknown argument name.";
    case "clusterKeys":
    case undefined:
      // A hub before the rule was named gave only this one.
      return "Cluster CAs, keys, identity, access, and network can be changed only with talosctl.";
    default:
      return "Not supported by minosd.";
  }
}
