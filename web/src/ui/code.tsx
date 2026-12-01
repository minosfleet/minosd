// A patch text as the configuration pages show it: numbered lines, read
// only, and the difference between two texts with the removed lines red,
// the added green and the changed part of a changed line marked. The lines
// are data (data-row), not words of the screen. Plain markup over the styles
// in src/styles/config.css.

import { useMemo, type ReactNode } from "react";

import { lineDiff, type DiffLine } from "../lib/linediff";

/** A text's lines, numbered from 1. */
export function CodeLines({ text, label }: { text: string; label: string }) {
  const lines = text.replace(/\n$/, "").split("\n");
  return (
    // Focusable, so that a long line can be scrolled to from the keyboard.
    <div className="src" role="group" aria-label={label} tabIndex={0} data-row>
      {lines.map((l, i) => (
        <div key={i}>
          <span className="no">{i + 1}</span>
          <span className="mk" />
          <span>{l}</span>
        </div>
      ))}
    </div>
  );
}

/** How many lines a difference adds and removes. */
export function diffCounts(d: readonly DiffLine[] | null): { add: number; del: number } {
  return { add: d?.filter((l) => l.op === "+").length ?? 0, del: d?.filter((l) => l.op === "-").length ?? 0 };
}

/** The difference of two texts, or null when they are too long to compare here. */
export function useDiff(before: string, after: string) {
  return useMemo(() => lineDiff(before, after), [before, after]);
}

/** The part two lines share at their ends: the length of the common start, and where each common end begins. */
function ends(a: string, b: string): [number, number, number] {
  let p = 0;
  while (p < a.length && p < b.length && a[p] === b[p]) {
    p++;
  }
  let i = a.length;
  let j = b.length;
  while (i > p && j > p && a[i - 1] === b[j - 1]) {
    i--;
    j--;
  }
  return [p, i, j];
}

function marked(text: string, from: number, to: number, cls: string): ReactNode {
  if (from >= to) {
    return text;
  }
  return (
    <>
      {text.slice(0, from)}
      <mark className={cls}>{text.slice(from, to)}</mark>
      {text.slice(to)}
    </>
  );
}

/**
 * The difference of two texts as lines: the number of the line in the text it
 * belongs to (the old text for a removed line), a mark, the line. A removed
 * line followed by an added one is a changed line: the part that differs is
 * marked in both.
 */
export function DiffLines({ diff, label }: { diff: readonly DiffLine[]; label: string }) {
  const rows: ReactNode[] = [];
  let a = 0;
  let b = 0;
  for (let k = 0; k < diff.length; k++) {
    const l = diff[k] as DiffLine;
    if (l.op === " ") {
      a++;
      b++;
      rows.push(
        <div key={k}>
          <span className="no">{b}</span>
          <span className="mk" />
          <span>{l.text}</span>
        </div>,
      );
      continue;
    }
    // A run of removed lines then a run of added ones: paired line by line.
    let dEnd = k;
    while (dEnd < diff.length && diff[dEnd]?.op === "-") {
      dEnd++;
    }
    let aEnd = dEnd;
    while (aEnd < diff.length && diff[aEnd]?.op === "+") {
      aEnd++;
    }
    const dels = diff.slice(k, dEnd);
    const adds = diff.slice(dEnd, aEnd);
    const pair = dels.length === adds.length;
    dels.forEach((d, i) => {
      a++;
      const [p, x] = pair ? ends(d.text, adds[i]?.text ?? "") : [0, 0];
      rows.push(
        <div key={`${k}-${i}`} className="del">
          <span className="no">{a}</span>
          <span className="mk">−</span>
          <span>{pair ? marked(d.text, p, x, "td") : d.text}</span>
        </div>,
      );
    });
    adds.forEach((d, i) => {
      b++;
      const [p, , y] = pair ? ends(dels[i]?.text ?? "", d.text) : [0, 0, 0];
      rows.push(
        <div key={`${k}+${i}`} className="add">
          <span className="no">{b}</span>
          <span className="mk">+</span>
          <span>{pair ? marked(d.text, p, y, "ta") : d.text}</span>
        </div>,
      );
    });
    k = aEnd - 1;
  }
  return (
    <div className="src" role="group" aria-label={label} tabIndex={0} data-row>
      {rows}
    </div>
  );
}

/** "+n −n" as the header of a difference says it. */
export function Counts({ add, del }: { add: number; del: number }) {
  return (
    <span className="pm" aria-label={`${add} added, ${del} removed`} data-row>
      <span className="a">+{add}</span>
      <span className="d">−{del}</span>
    </span>
  );
}
