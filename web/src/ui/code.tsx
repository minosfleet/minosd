// A patch text as the configuration pages show it: numbered lines, read
// only, in colour, and the difference between two texts with the removed
// lines red, the added green and the changed part of a changed line marked.
// The lines are data (data-row), not words of the screen. Plain markup over
// the styles in src/styles/config.css.

import { useMemo, type ReactNode } from "react";

import { lineDiff, type DiffLine } from "../lib/linediff";
import { diffPieces, YamlLine, yamlLines } from "./yaml";

/**
 * A text's lines, numbered from 1; kept: a text of the configuration, where a
 * value may be kept; note: what to say at the end of a line (by its number).
 */
export function CodeLines({ text, label, kept = false, note, className }: { text: string; label: string; kept?: boolean; note?(line: number): ReactNode; className?: string }) {
  const lines = useMemo(() => yamlLines(text.replace(/\n$/, "")), [text]);
  return (
    // Focusable, so that a long line can be scrolled to from the keyboard.
    <div className={["src", note && "noted", className].filter(Boolean).join(" ")} role="group" aria-label={label} tabIndex={0} data-row>
      {lines.map((l, i) => (
        <div key={i}>
          <span className="no">{i + 1}</span>
          <span className="mk" />
          <span>
            <YamlLine pieces={l} kept={kept} />
          </span>
          {note && <span className="note-at">{note(i + 1)}</span>}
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

/**
 * The difference of two texts as lines: the number of the line in the text it
 * belongs to (the old text for a removed line), a mark, the line. A removed
 * line followed by an added one is a changed line: the part that differs is
 * marked in both.
 */
export function DiffLines({ diff, label, kept = false }: { diff: readonly DiffLine[]; label: string; kept?: boolean }) {
  const pieces = useMemo(() => diffPieces(diff), [diff]);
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
          <span>
            <YamlLine pieces={pieces[k] ?? []} kept={kept} />
          </span>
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
          <span>
            <YamlLine pieces={pieces[k + i] ?? []} mark={pair ? { from: p, to: x, cls: "td" } : undefined} kept={kept} />
          </span>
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
          <span>
            <YamlLine pieces={pieces[dEnd + i] ?? []} mark={pair ? { from: p, to: y, cls: "ta" } : undefined} kept={kept} />
          </span>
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
