// A plain line diff of two texts, made in the browser from two reads of
// kept versions: the hub has no diff operation. The longest common
// subsequence of the lines, after the common start and end are taken off;
// a pair too large to compare here gives null instead of freezing the tab.

export type DiffLine = { op: " " | "-" | "+"; text: string };

/** The most cells the comparison may fill: lines left times lines right, after the common ends. */
export const MAX_CELLS = 4_000_000;

function lines(s: string): string[] {
  if (s === "") {
    return [];
  }
  const out = s.split("\n");
  if (out[out.length - 1] === "") {
    out.pop();
  }
  return out;
}

/** The lines of `after` against `before`, in order: kept " ", removed "-", added "+"; null when too large. */
export function lineDiff(before: string, after: string): DiffLine[] | null {
  const a = lines(before);
  const b = lines(after);
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) {
    start++;
  }
  let endA = a.length;
  let endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--;
    endB--;
  }
  const n = endA - start;
  const m = endB - start;
  if (n * m > MAX_CELLS) {
    return null;
  }
  // lcs[i][j]: the longest common subsequence of a[start+i..endA) and b[start+j..endB).
  const w = m + 1;
  const lcs = new Uint32Array((n + 1) * w);
  const cell = (i: number, j: number) => lcs[i * w + j] ?? 0;
  const left = (i: number) => a[start + i] ?? "";
  const right = (j: number) => b[start + j] ?? "";
  for (let i = n - 1; i >= 0; i--) {
    for (let j = m - 1; j >= 0; j--) {
      lcs[i * w + j] = left(i) === right(j) ? cell(i + 1, j + 1) + 1 : Math.max(cell(i + 1, j), cell(i, j + 1));
    }
  }
  const out: DiffLine[] = a.slice(0, start).map((text) => ({ op: " ", text }));
  let i = 0;
  let j = 0;
  while (i < n || j < m) {
    if (i < n && j < m && left(i) === right(j)) {
      out.push({ op: " ", text: left(i) });
      i++;
      j++;
    } else if (i < n && (j === m || cell(i + 1, j) >= cell(i, j + 1))) {
      // A removed line before an added one, where either keeps the common lines.
      out.push({ op: "-", text: left(i) });
      i++;
    } else {
      out.push({ op: "+", text: right(j) });
      j++;
    }
  }
  for (const text of a.slice(endA)) {
    out.push({ op: " ", text });
  }
  return out;
}

/**
 * Whether a diff takes out a value the text set: a removed line of the form "key: value" whose key
 * comes back on no added line at the same indent (a changed value is no removal). Comments and
 * section lines ("key:") do not count. Applying such a text does not remove the value from the
 * machines (D147): the console says so.
 */
export function dropsAValue(diff: DiffLine[] | null): boolean {
  if (!diff) {
    return false;
  }
  const keyOf = (t: string) => /^(\s*(?:- )?)([^#:\s][^:]*):\s+(?!#)\S/.exec(t);
  const added = new Set(diff.filter((d) => d.op === "+").map((d) => keyOf(d.text)).filter((m) => m !== null).map((m) => `${m[1] ?? ""}${m[2] ?? ""}`));
  return diff.some((d) => {
    if (d.op !== "-") {
      return false;
    }
    const m = keyOf(d.text);
    return m !== null && !added.has(`${m[1] ?? ""}${m[2] ?? ""}`);
  });
}
