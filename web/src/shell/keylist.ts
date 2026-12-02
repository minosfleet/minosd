// Every key of the interface, for the keys dialog and the settings screen.
// Tabs and the side bar show their keys only in a tooltip, so this list is
// where every key is written down (keylist.test.ts holds it to the code).

import { screens } from "./screens";

export const keyList: [string, string][] = [
  ["Ctrl K / :", "search and commands"],
  ["/", "filter this list"],
  ["j / ↓", "next row"],
  ["k / ↑", "previous row"],
  ["Enter", "open the row"],
  ["Shift F10 / ContextMenu", "the row's menu"],
  ["1 … 9", "switch pages"],
  ["[ ]", "previous, next page"],
  ["e", "edit intent"],
  ["a", "apply"],
  ["p", "patch this machine"],
  ["n", "add a cluster, add access"],
  ["g / p", "card: add a group, a person"],
  ["Delete", "remove a card's line"],
  ["Shift Delete", "delete a user"],
  ["Ctrl Enter", "send, save"],
  ["Alt Shift F", "format patches"],
  ["Esc", "leave the filter, close"],
  ["?", "this help"],
  ...screens.map((s): [string, string] => [`g ${s.key}`, s.title.toLowerCase()]),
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
