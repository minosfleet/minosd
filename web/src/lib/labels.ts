// The labels the owner writes for a cluster: "env=prod, region=eu". On its
// own, so that the add wizard does not load the filter languages with it.

import type { Labels } from "../api/gen/minosd.schemas";

const labelPattern = /^([A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?)=([A-Za-z0-9._-]{0,63})$/;

/** "env=prod, region=eu" as labels, or what is wrong with it. */
export function parseLabels(text: string): { labels: Labels } | { error: string } {
  const labels: Labels = {};
  for (const part of text.split(/[,\s]+/).filter(Boolean)) {
    const m = labelPattern.exec(part);
    if (!m?.[1]) {
      return { error: `"${part}" is not a label: write key=value` };
    }
    // A key written twice would keep its last value in silence: it is said instead.
    if (Object.hasOwn(labels, m[1])) {
      return { error: `"${m[1]}" is written twice: a label has one value` };
    }
    labels[m[1]] = m[3] ?? "";
  }
  return { labels };
}
