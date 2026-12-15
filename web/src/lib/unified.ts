// A unified diff as the hub's preview gives it (Talos's textdiff: a
// "--- a" and "+++ b" header, then hunks "@@ -a,n +b,m @@"), as rows the
// console shows: a hunk's start, then its lines with the number each has in
// the text it belongs to (the machine's for a removed line, the result's for
// the others).

export type UnifiedRow = { op: "@" | " " | "-" | "+"; no: number; text: string };

const HUNK = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/;

/** The rows of a unified diff; a line outside a hunk is left out. */
export function unifiedRows(diff: string): UnifiedRow[] {
  const out: UnifiedRow[] = [];
  let a = 0;
  let b = 0;
  let inHunk = false;
  const lines = diff.split("\n");
  if (lines[lines.length - 1] === "") {
    lines.pop();
  }
  for (const l of lines) {
    const h = HUNK.exec(l);
    if (h) {
      a = Number(h[1]);
      b = Number(h[2]);
      inHunk = true;
      out.push({ op: "@", no: b, text: l });
      continue;
    }
    if (!inHunk) {
      continue;
    }
    const op = l[0];
    if (op === "-") {
      out.push({ op, no: a++, text: l.slice(1) });
    } else if (op === "+") {
      out.push({ op, no: b++, text: l.slice(1) });
    } else if (op === " " || l === "") {
      out.push({ op: " ", no: b++, text: l.slice(1) });
      a++;
    }
  }
  return out;
}
