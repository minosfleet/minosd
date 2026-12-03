// The settings tab's words and its draft: the path of a setting as the hub
// sends it (field names joined by ".", a map key as {=name} or {#digest}),
// turned into a section's title, a row's name and a Talos patch.

import type { Setting, SettingKind } from "../api/gen/minosd.schemas";

/** One edit of the draft: the new value of a setting. */
export interface Edit {
  document: string;
  path: string;
  kind: SettingKind;
  value: string;
}

/** The draft, by document and path. */
export type Draft = Map<string, Edit>;

const TITLES: Record<string, string> = {
  "v1alpha1 machine.nodeLabels": "Node labels",
  "v1alpha1 machine.nodeTaints": "Node taints",
  "v1alpha1 machine.nodeAnnotations": "Node annotations",
  "v1alpha1 machine.kubelet": "Kubelet",
  "v1alpha1 machine.network": "Network",
  "v1alpha1 machine.time": "Time",
  "v1alpha1 machine.sysctls": "Sysctls",
  "v1alpha1 machine.sysfs": "Sysfs",
  "v1alpha1 machine.registries": "Registries",
  "v1alpha1 machine.logging": "Logging",
  "v1alpha1 machine.features": "Features",
  "v1alpha1 machine.kernel": "Kernel",
  "v1alpha1 cluster.apiServer": "API server",
  "v1alpha1 cluster.controllerManager": "Controller manager",
  "v1alpha1 cluster.scheduler": "Scheduler",
  "KubeNodeConfig labels": "Node labels (KubeNodeConfig)",
  "KubeNodeConfig annotations": "Node annotations (KubeNodeConfig)",
  "KubeNodeConfig taints": "Node taints (KubeNodeConfig)",
};

/** A section's title: a known one in words, any other as the hub names it. */
export function sectionTitle(name: string): string {
  return TITLES[name] ?? name;
}

/** One step of a path: a field name, or a map key in clear (or not). */
type Step = { field: string } | { key: string } | { digest: string };

/** The steps of a setting's path; null when it is not in the hub's form. */
export function steps(path: string): Step[] | null {
  const out: Step[] = [];
  const re = /\.?([A-Za-z][A-Za-z0-9]*)|\{=([^}]+)\}|\{#([0-9a-f]{32})\}/y;
  let m: RegExpExecArray | null;
  while (re.lastIndex < path.length && (m = re.exec(path))) {
    out.push(m[1] ? { field: m[1] } : m[2] ? { key: m[2] } : { digest: m[3] ?? "" });
  }
  return re.lastIndex === path.length && out.length > 0 ? out : null;
}

/** A row's name: the path past its section, keys as they are. */
export function rowName(section: string, path: string): string {
  const skip = section.startsWith("v1alpha1 ") ? 2 : 1;
  const st = steps(path) ?? [];
  return (
    st
      .slice(skip)
      .map((s) => ("field" in s ? s.field : "key" in s ? s.key : "#" + s.digest.slice(0, 8)))
      .join(" ") || path
  );
}

/**
 * Whether a setting can be written from here: one value (not a whole list,
 * not a secret Talos keeps) at a path whose every key is known.
 */
export function editable(s: Setting): boolean {
  return (
    s.kind !== "list" &&
    s.kind !== "secret" &&
    !(s.document === "v1alpha1" && REFUSED.some((re) => re.test(s.path))) &&
    (steps(s.path) ?? [{ digest: "" }]).every((x) => !("digest" in x))
  );
}

/** The draft as the hub's structured edits. */
export function draftEdits(d: Draft): { document: string; path: string; value: string; type: "bool" | "number" | "string" }[] {
  return [...d.values()].map((e) => ({ document: e.document, path: e.path, value: e.value, type: e.kind === "bool" || e.kind === "number" ? e.kind : "string" }));
}

/**
 * Places of the owner's free text that the manage mode does not change (the agent's live list refuses them
 * until each is tried on a stand). An agent of this release does not report them; one of an earlier release
 * still may, and the hub takes them: shown then, never offered for editing.
 */
const REFUSED = [/^machine\.registries\.config(\{|\.|$)/, /^machine\.kubelet\.(extraConfig|credentialProviderConfig)(\.|\{|$)/, /^machine\.(pods|logging)(\.|\{|$)/];

const PLAIN = /^[A-Za-z][A-Za-z0-9]*$/;

/** A value as Talos reads it: a bool and a number bare, any other quoted. */
function scalar(e: Edit): string {
  if ((e.kind === "bool" && (e.value === "true" || e.value === "false")) || (e.kind === "number" && /^-?[0-9]+(\.[0-9]+)?$/.test(e.value))) {
    return e.value;
  }
  return JSON.stringify(e.value);
}

type Tree = { [k: string]: Tree | string };

function emit(t: Tree, indent: string): string {
  return Object.entries(t)
    .map(([k, v]) => {
      const key = PLAIN.test(k) ? k : JSON.stringify(k);
      return typeof v === "string" ? `${indent}${key}: ${v}\n` : `${indent}${key}:\n${emit(v, indent + "  ")}`;
    })
    .join("");
}

/** The draft as Talos patches: one document per document of the edits. */
export function draftPatch(d: Draft): string {
  const docs = new Map<string, Tree>();
  for (const e of [...d.values()].sort((a, b) => (a.document + a.path).localeCompare(b.document + b.path))) {
    const st = steps(e.path);
    if (!st) {
      continue;
    }
    let t = docs.get(e.document) ?? {};
    docs.set(e.document, t);
    st.forEach((s, i) => {
      const name = "field" in s ? s.field : "key" in s ? s.key : s.digest;
      if (i === st.length - 1) {
        t[name] = scalar(e);
      } else {
        const next = t[name];
        t = typeof next === "object" ? next : (t[name] = {});
      }
    });
  }
  return [...docs.entries()]
    .map(([doc, t]) => (doc === "v1alpha1" ? "" : `apiVersion: v1alpha1\nkind: ${doc}\n`) + emit(t, ""))
    .join("---\n");
}
