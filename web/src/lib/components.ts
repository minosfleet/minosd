// What the console says under a cluster's Components table: why a part of
// them is not shown, or not known.

import type { ClusterComponents } from "../api/gen/minosd.schemas";

const KUBE_NOTE: Record<string, string> = {
  denied: "kube-system not readable: attach again to add the agent's Role there.",
  failed: "kube-system could not be read.",
  tooMany: "More than 256 Deployments or DaemonSets in kube-system: the first 256 are shown.",
  notReported: "The agent is older than the hub: attach again to see every component.",
};

/** What a part of Talos's report not answered means, as the note says it. */
const PART_NOTE: Record<string, string> = {
  staticPods: "Talos did not answer for the static pods: those rows are unknown.",
  services: "Talos did not answer for its services: etcd or the kubelet is unknown.",
  etcdStatus: "Talos did not answer for etcd status: its version is missing.",
  kubeletStatus: "Talos did not answer for kubelet status: its image is missing.",
};

/** What the notes under the table say, for the components as read. */
export function componentNotes(data: ClusterComponents | undefined, observed: boolean): string[] {
  if (!data) {
    return [];
  }
  const notes: string[] = [];
  // An agent that never reported says nothing of its age.
  const kube = KUBE_NOTE[data.kubernetes];
  if (kube && (data.kubernetes !== "notReported" || (observed && data.observedAt))) {
    notes.push(kube);
  }
  for (const part of data.talosNotRead) {
    notes.push(PART_NOTE[part] ?? `Talos did not answer for ${part}.`);
  }
  return notes;
}

/** The control plane's components and the kubelet, as the mixed card names them. */
const MIXED_ROWS: [kind: string, name: string, says: string][] = [
  ["staticPod", "kube-apiserver", "API server"],
  ["staticPod", "kube-controller-manager", "Controller manager"],
  ["staticPod", "kube-scheduler", "Scheduler"],
  ["service", "kubelet", "Kubelet"],
];

/** A version as the components give it: v and three numbers, with an optional pre-release. */
const VERSION = /^v?([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(-[0-9A-Za-z.]{1,40})?$/;

/** a against b as versions: by their three numbers, then a pre-release before the release. */
export function versionOrder(a: string, b: string): number {
  const x = VERSION.exec(a);
  const y = VERSION.exec(b);
  if (!x || !y) {
    return a.localeCompare(b);
  }
  for (const i of [1, 2, 3]) {
    const d = Number(x[i]) - Number(y[i]);
    if (d) {
      return d;
    }
  }
  return x[4] ? (y[4] ? x[4].localeCompare(y[4]) : -1) : y[4] ? 1 : 0;
}

/**
 * The control plane is mixed when one of its components (the API server,
 * the controller manager, the scheduler) runs more than one version on
 * its machines, as the agent last read them; undefined otherwise. The
 * rows are those three and the kubelet, each with its versions, and the
 * highest version any of them runs, the one talosctl upgrade-k8s would
 * finish them at. Static pods Talos did not answer for are not judged.
 */
export function mixedControlPlane(data: ClusterComponents | undefined): { rows: { name: string; versions: string[]; mixed: boolean }[]; highest: string } | undefined {
  if (!data || data.talosNotRead.includes("staticPods")) {
    return undefined;
  }
  const rows = MIXED_ROWS.flatMap(([kind, name, says]) => {
    const c = data.components.find((x) => x.kind === kind && x.name === name);
    return c && c.versions.length ? [{ name: says, versions: [...c.versions].sort(versionOrder), mixed: c.versions.length > 1, cp: kind === "staticPod" }] : [];
  });
  if (!rows.some((r) => r.cp && r.mixed)) {
    return undefined;
  }
  const highest = rows
    .filter((r) => r.cp)
    .flatMap((r) => r.versions)
    .sort(versionOrder)
    .at(-1)!;
  return { rows: rows.map(({ name, versions, mixed }) => ({ name, versions, mixed })), highest };
}
