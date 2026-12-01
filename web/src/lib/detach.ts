// What detach finds of attach's Talos change on a cluster, from the attach
// inventory (inventory.ts), which is generated from the code of minosctl
// attach. The page cannot see the cluster and shows no dry run of its own:
// `minosctl detach --dry-run`, run by the owner with their own kubeconfig
// and talosconfig, says what is there. The agent has no write call.

import { linesFor, type InventoryForm } from "./inventory";

/**
 * The forms of attach's Talos change that a cluster reporting these
 * versions may hold, newest first: the form its line writes, then the
 * older ones an upgrade keeps (a cluster attached on an older line and
 * upgraded keeps the older form). A cluster on no supported line, or not
 * observed yet, may hold any of them.
 */
export function formsFor(talosVersions: string[]): InventoryForm[] {
  const forms: InventoryForm[] = [];
  for (const l of [...linesFor(talosVersions)].reverse()) {
    for (const f of l.forms) {
      if (!forms.some((g) => g.form === f.form)) {
        forms.push(f);
      }
    }
  }
  return forms;
}
