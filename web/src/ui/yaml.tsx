// YAML in colour where the console shows it read only: Prism's tokenizer
// (prismjs) cut into lines of React elements, with the colours of the
// editor (the --y-* tokens), and in a text of the whole form a value the
// machine keeps (`!kept`) shown as its badge, never as the bare word. Prism
// builds no markup here.

import "./prismSetup";

import Prism, { type Token } from "prismjs/components/prism-core";
import "prismjs/components/prism-yaml";
import type { ReactNode } from "react";

import { keptAt } from "../lib/kept";

/** A piece of a line and its class: y-k key, y-s string, y-n number or word, y-c comment, y-p punctuation, y-t tag. */
export interface Piece {
  text: string;
  cls?: string;
}

const classOf: Record<string, string> = {
  key: "y-k",
  atrule: "y-k",
  string: "y-s",
  scalar: "y-s",
  number: "y-n",
  datetime: "y-n",
  boolean: "y-n",
  null: "y-n",
  comment: "y-c",
  punctuation: "y-p",
  tag: "y-t",
  important: "y-t",
  directive: "y-t",
};

function walk(t: string | Token | (string | Token)[], cls: string | undefined, out: Piece[]) {
  if (typeof t === "string") {
    out.push({ text: t, cls });
  } else if (Array.isArray(t)) {
    for (const x of t) {
      walk(x, cls, out);
    }
  } else {
    walk(t.content, classOf[t.type] ?? cls, out);
  }
}

/**
 * A text's lines as pieces. The text is read whole, so that a key at the
 * end of its line and a block scalar are known; what Prism leaves plain
 * that is not blank (a plain scalar) takes the colour of a string.
 */
export function yamlLines(text: string): Piece[][] {
  const grammar = Prism.languages.yaml;
  const flat: Piece[] = [];
  if (grammar) {
    walk(Prism.tokenize(text, grammar), undefined, flat);
  } else {
    flat.push({ text });
  }
  const lines: Piece[][] = [[]];
  for (const p of flat) {
    p.text.split("\n").forEach((part, i) => {
      if (i > 0) {
        lines.push([]);
      }
      if (part) {
        (lines[lines.length - 1] as Piece[]).push({ text: part, cls: p.cls ?? (part.trim() ? "y-s" : undefined) });
      }
    });
  }
  return lines;
}

/** A part of a line marked over its colours: the changed part of a changed line. */
export interface Mark {
  from: number;
  to: number;
  cls: string;
}

/**
 * One line in colour. In a text of the whole form a value the machine keeps
 * is its badge; a mark wraps the part of the line it covers, cut along the
 * pieces.
 */
export function YamlLine({ pieces, mark, kept: whole = false }: { pieces: readonly Piece[]; mark?: Mark; kept?: boolean }): ReactNode {
  const line = pieces.map((p) => p.text).join("");
  const kept = whole ? keptAt(line) : -1;
  const out: ReactNode[] = [];
  let at = 0;
  const push = (text: string, cls: string | undefined, from: number) => {
    const node = cls ? (
      <span key={out.length} className={cls}>
        {text}
      </span>
    ) : (
      text
    );
    if (mark && from >= mark.from && from + text.length <= mark.to) {
      out.push(
        <mark key={out.length} className={mark.cls}>
          {node}
        </mark>,
      );
    } else {
      out.push(node);
    }
  };
  for (const p of pieces) {
    // Cut the piece at the mark's ends and at the kept value.
    const cuts = [0, p.text.length];
    for (const c of [mark?.from, mark?.to, kept, kept >= 0 ? kept + 5 : undefined]) {
      if (c !== undefined && c > at && c < at + p.text.length) {
        cuts.push(c - at);
      }
    }
    cuts.sort((a, b) => a - b);
    for (let i = 0; i + 1 < cuts.length; i++) {
      const a = cuts[i] as number;
      const b = cuts[i + 1] as number;
      if (a === b) {
        continue;
      }
      const from = at + a;
      if (kept >= 0 && from >= kept && from < kept + 5) {
        if (from === kept) {
          out.push(
            <span key={out.length} className="kept">
              🔒 kept on the machine
            </span>,
          );
        }
        continue;
      }
      push(p.text.slice(a, b), p.cls, from);
    }
    at += p.text.length;
  }
  return out;
}

/**
 * The pieces of a difference's rows: the old text (kept and removed lines)
 * and the new one (kept and added lines) are each read whole, so a line is
 * coloured as it stands in its own text. A row of another kind gets none.
 */
export function diffPieces(rows: readonly { op: string; text: string }[]): (Piece[] | null)[] {
  const sides = { old: { at: [] as number[], text: [] as string[] }, now: { at: [] as number[], text: [] as string[] } };
  rows.forEach((r, i) => {
    if (r.op === " " || r.op === "-") {
      sides.old.at.push(i);
      sides.old.text.push(r.text);
    }
    if (r.op === " " || r.op === "+") {
      sides.now.at.push(i);
      sides.now.text.push(r.text);
    }
  });
  const out: (Piece[] | null)[] = rows.map(() => null);
  for (const s of [sides.old, sides.now]) {
    const lines = yamlLines(s.text.join("\n"));
    s.at.forEach((i, k) => {
      out[i] = lines[k] ?? [];
    });
  }
  return out;
}
