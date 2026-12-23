// The warnings an apply of the intent carries: what each word means, and
// which of them a request must acknowledge on the Talos lines of the
// machines it reaches (the intent's applyWarnings, per line). The hub holds
// a request to exactly that set (409 warningsNotAcknowledged otherwise).

import type { ApplyWarning, ApplyWarningPath, ApplyWarningsLine } from "../api/gen/minosd.schemas";

/** What each warning means, in one sentence. */
export const WARNING_WORDS: Record<ApplyWarning, string> = {
  mayCutNetwork: "The network or firewall changes; if the machine stops answering, Talos takes the try back. The first link or DHCP document stops Talos's default DHCP: a machine that lives on it needs a DHCPv4Config in the same change.",
  renamesNode: "The node's name changes; the Node of the old name stays until you delete it. Taken back, the machine may need a reboot to have its name again.",
  restartsKubelet: "The kubelet restarts.",
  restartsContainerd: "containerd restarts.",
  restartsControlPlanePods: "The control plane's static pods restart.",
  nextBoot: "Kept now, in effect only after the next reboot.",
  nextUpgrade: "Kept now, in effect only at the next Talos upgrade.",
  nextEtcdStart: "Kept now, in effect only when etcd starts again.",
  notUndone: "A revert does not take it back: remove it with talosctl.",
  removesDocument: "A whole document goes from the machine; to bring it back, put it in the text again and apply.",
  overwritesChange: "A value changed on the machine goes back to the intent's; to keep it, put it into the intent first.",
  returnsToDefault: "No part of the intent gives it a value: it goes back to Talos's default; give it one to keep it.",
  mayBlockImages: "Registries change: image pulls may fail.",
  createdOnlyIfMissing: "A manifest Talos creates once: an existing object is not changed.",
  noEffect: "Talos ignores it after install.",
  notTriedByMinosd: "Not classified by minosd: Talos accepts it, nothing more is known.",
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
      return "Talos sets this argument itself and takes no other value.";
    case "needsReboot":
      return "Talos 1.13 takes it only with a reboot, and the manage mode applies without one: set it with talosctl.";
    case "argumentName":
      return "Not an argument name Talos uses.";
    case "clusterKeys":
    case undefined:
      // A hub before the rule was named gave only this one.
      return "The cluster's authorities, keys, identity, access and network change only with talosctl.";
    default:
      return "The manage mode does not apply it.";
  }
}
