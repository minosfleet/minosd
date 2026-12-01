// The attach inventory: what `minosctl attach` adds to a cluster, what
// detach does with each part, and what Talos creates and keeps. The data is
// generated from the code of minosctl attach (internal/attach/inventory.go)
// by `make web-inventory-gen`; a Go test fails when the committed file is not
// what that code gives. The page cannot see the cluster: this is what the
// command creates, not what was read from it.

import data from "./attach-inventory.gen.json";
import { minorLine } from "./format";

export interface InventoryLine {
  /** The Talos minor line, "1.14". */
  line: string;
  /** The one change attach makes to the Talos configuration, in the words of the published inventory. */
  change: string;
  /** How detach undoes it. */
  undo: string;
  /** The forms of that change detach can find on a machine of this line, newest first. */
  forms: InventoryForm[];
}

/** One form of attach's change to the Talos configuration. */
export interface InventoryForm {
  form: "field" | "document";
  /** In the words of the published inventory: "the field `machine.features.kubernetesTalosAPIAccess`". */
  name: string;
  /** The line on which attach writes this form. */
  attachedOn: string;
}

/** How detach removes an object. */
export type Removal = "last" | "by-name" | "after-talos" | "with-owner";

export interface InventoryObject {
  /** How the published inventory writes it: "Deployment.apps minosd-system/minosd-agent". */
  ref: string;
  apiVersion: string;
  kind: string;
  namespace: string;
  name: string;
  /** Who creates it: "attach", "the agent", "Talos" or "Kubernetes". */
  by: string;
  why: string;
  removal: Removal;
}

export interface Inventory {
  generated: string;
  namespace: string;
  lines: InventoryLine[];
  objects: InventoryObject[];
  remains: { what: string; note: string }[];
}

export const inventory: Inventory = data as Inventory;

/** The words of each way of removal, as the attachment tab shows them. */
export const removalWords: Record<Removal, string> = {
  last: "deleted last, if nothing foreign is in it",
  "by-name": "deleted by name",
  "after-talos": "deleted once the machines are back",
  "with-owner": "deleted after the Deployment",
};

/**
 * The lines whose configuration change applies to a cluster that reports
 * these Talos versions. A cluster on no supported line, or not observed
 * yet, gets every line: the page cannot tell which one attach used.
 */
export function linesFor(talosVersions: string[]): InventoryLine[] {
  const seen = new Set(talosVersions.map((v) => minorLine(v).replace(/^v/, "")));
  const hit = inventory.lines.filter((l) => seen.has(l.line));
  return hit.length ? hit : inventory.lines;
}

/** Published text without its Markdown code marks, for plain text. */
export function plain(s: string): string {
  return s.replaceAll("`", "");
}
