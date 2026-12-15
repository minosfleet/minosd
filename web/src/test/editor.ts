// The YAML editor (CodeMirror) in a test: its text, and a text put in as
// if typed, through the editor's own view of the element the role query
// found (the editor's content, role textbox).
import { EditorView } from "@codemirror/view";
import { act } from "@testing-library/react";

import { lineMarksOf } from "../ui/editor";

function viewOf(el: HTMLElement): EditorView {
  const v = EditorView.findFromDOM(el);
  if (!v) {
    throw new Error("not a YAML editor");
  }
  return v;
}

export function textOf(el: HTMLElement): string {
  return viewOf(el).state.doc.toString();
}

/** Replaces the editor's whole text as typing would. */
export function typeText(el: HTMLElement, text: string) {
  const v = viewOf(el);
  act(() => v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: text }, userEvent: "input.type" }));
}

/** The lines the gutter marks, as "line:class" (crit, warn or kept). */
export function marksOf(el: HTMLElement): string[] {
  return [...lineMarksOf(viewOf(el))].map(([n, c]) => `${n}:${c}`);
}

/** The line the editor's selection covers whole, or 0. */
export function selectedLine(el: HTMLElement): number {
  const s = viewOf(el).state;
  const r = s.selection.main;
  const l = s.doc.lineAt(r.from);
  return r.from === l.from && r.to === l.to ? l.number : 0;
}
