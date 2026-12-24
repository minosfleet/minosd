// Every key of the interface, for the keys dialog and the settings screen.
// Tabs and the side bar show their keys only in a tooltip, so this list is
// where every key is written down (keylist.test.ts holds it to the code).

import { screens } from "./screens";

export const keyList: [string, string][] = [
  ["Ctrl K / :", "Search"],
  ["/", "Filter list"],
  ["j / ↓", "Next row"],
  ["k / ↑", "Previous row"],
  ["Enter", "Open row"],
  ["Shift F10 / ContextMenu", "Open row menu"],
  ["1 … 9", "Go to page 1 … 9"],
  ["[ ]", "Previous / next page"],
  ["e", "Edit configuration"],
  ["a", "Apply configuration"],
  ["p", "Patch machine"],
  ["n", "Attach cluster / assign role"],
  ["g / p", "Assign role to group / user (Access)"],
  ["Delete", "Remove role assignment"],
  ["Shift Delete", "Delete user"],
  ["Ctrl Enter", "Submit form"],
  ["Alt Shift F", "Format YAML"],
  ["Esc", "Leave filter / close"],
  ["?", "Keyboard shortcuts"],
  ...screens.map((s): [string, string] => [`g ${s.key}`, `Go to ${s.title}`]),
];

/** A key as aria-keyshortcuts names it ("Control+Enter"), as this list writes it ("Ctrl Enter"); Cmd is written as Ctrl. */
export function asWritten(key: string): string {
  const words: Record<string, string> = { Control: "Ctrl", Meta: "Ctrl", Escape: "Esc" };
  return key
    .split("+")
    .map((k) => words[k] ?? k)
    .join(" ");
}

/** Every key of the list, one per alternative: "j / ↓" is j and ↓, "1 … 5" each digit. */
export function listedKeys(): Set<string> {
  const out = new Set<string>();
  for (const [k] of keyList) {
    const range = /^(\d) … (\d)$/.exec(k);
    if (range) {
      for (let d = Number(range[1]); d <= Number(range[2]); d++) {
        out.add(String(d));
      }
      continue;
    }
    for (const alt of k.split(" / ")) {
      out.add(alt);
    }
  }
  return out;
}
