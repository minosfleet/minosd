// The YAML editor of the two screens that edit an intent's text (the
// intent's edit page and a layer's panel): CodeMirror 6, with folding,
// search and replace, the hub's validation problems in the text and in the
// gutter, and, in a text of the whole form, a value the machine keeps
// (`!kept`) shown as a badge that the cursor steps over and no edit can cut;
// Talos fields complete from the cluster's line (fieldCompletion.ts). It loads with those screens only:
// nothing of it is in the shell or on another screen.
//
// Its styles go into a <style> element with the page's nonce, which the hub
// writes into index.html and its policy for each response.

import { autocompletion, closeBrackets, closeBracketsKeymap, insertBracket } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { yaml } from "@codemirror/lang-yaml";
import { bracketMatching, foldGutter, foldKeymap, HighlightStyle, indentOnInput, indentService, syntaxHighlighting } from "@codemirror/language";
import { setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { highlightSelectionMatches, search, searchKeymap } from "@codemirror/search";
import { Annotation, Compartment, EditorSelection, EditorState, Facet, Prec, RangeSet, RangeSetBuilder, StateEffect, StateField, type Text } from "@codemirror/state";
import {
  Decoration,
  drawSelection,
  EditorView,
  GutterMarker,
  gutterLineClass,
  highlightActiveLine,
  highlightActiveLineGutter,
  keymap,
  lineNumbers,
  MatchDecorator,
  ViewPlugin,
  WidgetType,
  type DecorationSet,
  type ViewUpdate,
} from "@codemirror/view";
import { tags as t } from "@lezer/highlight";
import { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type RefObject } from "react";

import { keptMatch } from "../lib/kept";
import { fieldSource } from "./fieldCompletion";

/** What a screen does with its editor besides its text. */
export interface EditorHandle {
  focus(): void;
  /** Selects line n (from 1) and puts the focus there. */
  selectLine(n: number): void;
}

/** The line's mark in the gutter, by its worst problem. */
export type LineMark = "error" | "warning";

/** A problem of the text at a line, as the editor shows it: a wave under the line and its message. */
export interface LineProblem {
  line: number;
  severity: LineMark;
  message: string;
}

/** The refusal said when an edit would cut a value the machine keeps. */
export const KEPT_REFUSAL = "The value stays on the machine: it cannot be edited here. Delete its whole line to drop it from the text.";

/** Whether the text is of the whole form, where a value may be kept; in the patches form the token is refused like any tag. */
export const keptForm = Facet.define<boolean, boolean>({ combine: (v) => v.some(Boolean) });

interface Kept {
  /** Where the line's text starts, after its indent. */
  start: number;
  from: number;
  to: number;
}

/** Every value the machine keeps in a text, by its token. */
export function keptIn(doc: Text): Kept[] {
  const out: Kept[] = [];
  for (let n = 1; n <= doc.lines; n++) {
    const l = doc.line(n);
    const m = keptMatch(l.text);
    if (m) {
      out.push({ start: l.from + m.start, from: l.from + m.at, to: l.from + m.at + 5 });
    }
  }
  return out;
}

/** How many times the token is written anywhere, a kept value or not. */
function tokens(doc: Text): number {
  let n = 0;
  for (const s of doc.iterLines()) {
    for (let i = s.indexOf("!kept"); i >= 0; i = s.indexOf("!kept", i + 5)) {
      n++;
    }
  }
  return n;
}

/** Text put in by the screen (a load, Format's replace): never refused, never sent back as typed. */
const external = Annotation.define<boolean>();

/**
 * An edit may drop a kept value only with its whole line from the key on,
 * and may leave no token that is not a kept value where there was none: so
 * cutting the token, gluing text to it, joining its line with the next or
 * leaving its key empty is refused. Undo and redo pass, as do texts the
 * screen puts in.
 */
export function keptGuard(refused: () => void) {
  return EditorState.transactionFilter.of((tr) => {
    if (!tr.docChanged || !tr.startState.facet(keptForm) || tr.annotation(external) || tr.isUserEvent("undo") || tr.isUserEvent("redo")) {
      return tr;
    }
    const before = keptIn(tr.startState.doc);
    const allBefore = tokens(tr.startState.doc);
    const allAfter = tokens(tr.newDoc);
    if (!allBefore && !allAfter) {
      return tr;
    }
    let dropped = 0;
    for (const k of before) {
      let whole = false;
      tr.changes.iterChangedRanges((fromA, toA) => {
        if (fromA <= k.start && toA >= k.to) {
          whole = true;
        }
      });
      if (whole) {
        dropped++;
      }
    }
    const after = keptIn(tr.newDoc);
    const strayBefore = allBefore - before.length;
    const strayAfter = allAfter - after.length;
    if (after.length < before.length - dropped || strayAfter > strayBefore) {
      refused();
      return [];
    }
    return tr;
  });
}

class KeptBadge extends WidgetType {
  override eq() {
    return true;
  }
  override toDOM() {
    const s = document.createElement("span");
    s.className = "cm-kept";
    s.textContent = "🔒 kept on the machine";
    s.title = "The machine keeps this value; the hub holds none.";
    return s;
  }
  override ignoreEvent() {
    return false;
  }
}

function badges(s: EditorState): DecorationSet {
  const b = new RangeSetBuilder<Decoration>();
  for (const k of s.facet(keptForm) ? keptIn(s.doc) : []) {
    b.add(k.from, k.to, Decoration.replace({ widget: new KeptBadge() }));
  }
  return b.finish();
}

/** The badges, which the cursor and a deletion step over whole. */
const keptBadges = StateField.define<DecorationSet>({
  create: (s) => badges(s),
  update: (d, tr) => (tr.docChanged || tr.reconfigured ? badges(tr.state) : d),
  provide: (f) => [EditorView.decorations.from(f), EditorView.atomicRanges.of((v) => v.state.field(f))],
});

class Mark extends GutterMarker {
  constructor(readonly cls: string) {
    super();
  }
  override eq(o: GutterMarker) {
    return o instanceof Mark && o.cls === this.cls;
  }
}
const crit = new Mark("crit");
const warn = new Mark("warn");
const keptMark = new Mark("kept");

const setMarks = StateEffect.define<Map<number, LineMark>>();

/** The gutter's marks: lines with a problem by its worst severity, and lines of a kept value. */
const marks = StateField.define<{ byLine: Map<number, LineMark>; set: RangeSet<GutterMarker> }>({
  create: (s) => ({ byLine: new Map(), set: gutterSet(s, new Map()) }),
  update(m, tr) {
    for (const e of tr.effects) {
      if (e.is(setMarks)) {
        return { byLine: e.value, set: gutterSet(tr.state, e.value) };
      }
    }
    // Lines move with the text until the hub's next answer.
    return tr.docChanged || tr.reconfigured ? { byLine: m.byLine, set: gutterSet(tr.state, m.byLine, m.set.map(tr.changes)) } : m;
  },
  provide: (f) => gutterLineClass.from(f, (m) => m.set),
});

/** The gutter's marks of an editor, by line (from 1): crit, warn or kept. */
export function lineMarksOf(v: EditorView): Map<number, string> {
  const out = new Map<number, string>();
  for (let c = v.state.field(marks).set.iter(); c.value; c.next()) {
    out.set(v.state.doc.lineAt(c.from).number, (c.value as Mark).cls);
  }
  return out;
}

function gutterSet(s: EditorState, byLine: Map<number, LineMark>, moved?: RangeSet<GutterMarker>): RangeSet<GutterMarker> {
  const doc = s.doc;
  const at = new Map<number, GutterMarker>();
  if (moved) {
    for (let c = moved.iter(); c.value; c.next()) {
      if (c.value !== keptMark) {
        at.set(doc.lineAt(c.from).from, c.value);
      }
    }
  } else {
    for (const [n, sev] of byLine) {
      if (n >= 1 && n <= doc.lines) {
        at.set(doc.line(n).from, sev === "error" ? crit : warn);
      }
    }
  }
  for (const k of s.facet(keptForm) ? keptIn(doc) : []) {
    const from = doc.lineAt(k.from).from;
    if (!at.has(from)) {
      at.set(from, keptMark);
    }
  }
  const b = new RangeSetBuilder<GutterMarker>();
  for (const from of [...at.keys()].sort((x, y) => x - y)) {
    b.add(from, from, at.get(from)!);
  }
  return b.finish();
}

// Plain words YAML reads as numbers, booleans and null, coloured as such;
// the grammar gives them as text.
const literals = new MatchDecorator({
  regexp: /(?<=^[ \t]*|:[ \t]+|[[,{][ \t]*|(?:^|[ \t])-[ \t]+)(true|false|null|~|-?\d+(?:\.\d+)?)(?=[ \t]*(?:[,\]}#]|$))/gm,
  decoration: Decoration.mark({ class: "cm-lit" }),
});
const literalMarks = ViewPlugin.define(
  (v) => ({
    d: literals.createDeco(v),
    update(u: ViewUpdate) {
      this.d = literals.updateDeco(u, this.d);
    },
  }),
  { decorations: (p) => p.d },
);

const colours = HighlightStyle.define([
  { tag: t.definition(t.propertyName), color: "var(--y-key)" },
  { tag: [t.content, t.string, t.special(t.string)], color: "var(--y-str)" },
  { tag: [t.number, t.bool, t.null], color: "var(--y-num)" },
  { tag: [t.lineComment, t.comment], color: "var(--y-com)", fontStyle: "italic" },
  { tag: [t.typeName, t.labelName], color: "var(--y-tag)" },
  { tag: [t.meta, t.separator, t.punctuation, t.squareBracket, t.brace], color: "var(--y-punct)" },
]);

const look = EditorView.theme({
  "&": { height: "100%", backgroundColor: "var(--panel)", color: "var(--fg)", fontSize: "12.5px", border: "1px solid var(--field)", borderRadius: "var(--r)" },
  "&.cm-focused": { outline: "none", borderColor: "var(--accent)", boxShadow: "0 0 0 3px color-mix(in srgb, var(--accent-solid) 22%, transparent)" },
  ".cm-scroller": { fontFamily: "var(--mono)", lineHeight: "20px" },
  ".cm-content": { padding: "8px 0", caretColor: "var(--fg)" },
  "&.cm-focused .cm-cursor": { borderLeftColor: "var(--fg)" },
  ".cm-gutters": { backgroundColor: "var(--panel)", color: "var(--fg-3)", borderRight: "1px solid var(--line)" },
  ".cm-gutterElement.crit": { backgroundColor: "var(--err-soft)" },
  ".cm-gutterElement.warn": { backgroundColor: "var(--warn-soft)" },
  ".cm-lineNumbers .cm-gutterElement.kept": { boxShadow: "inset 3px 0 var(--fg-3)" },
  ".cm-activeLine": { backgroundColor: "color-mix(in srgb, var(--fg) 4%, transparent)" },
  ".cm-activeLineGutter": { backgroundColor: "color-mix(in srgb, var(--fg) 6%, transparent)" },
  ".cm-lit": { color: "var(--y-num)" },
  ".cm-kept": {
    display: "inline-block",
    backgroundColor: "var(--y-kept-bg)",
    border: "1px dashed var(--y-kept-line)",
    color: "var(--y-kept-fg)",
    borderRadius: "var(--r)",
    padding: "0 6px",
    font: "11.5px/17px var(--font)",
    verticalAlign: "1px",
    cursor: "default",
  },
  ".cm-lintRange-error": { backgroundImage: "none", textDecoration: "underline wavy var(--err)", textUnderlineOffset: "3px" },
  ".cm-lintRange-warning": { backgroundImage: "none", textDecoration: "underline wavy var(--warn)", textUnderlineOffset: "3px" },
  ".cm-tooltip": { backgroundColor: "var(--surface)", color: "var(--fg)", border: "1px solid var(--border)" },
  ".cm-tooltip.cm-tooltip-autocomplete > ul": { fontFamily: "var(--mono)", fontSize: "12.5px" },
  ".cm-tooltip-autocomplete ul li[aria-selected]": { backgroundColor: "var(--accent-solid)", color: "var(--accent-ink)" },
  ".cm-completionDetail": { color: "var(--fg-3)", fontStyle: "normal", marginLeft: "8px" },
  ".cm-tooltip.cm-completionInfo": { maxWidth: "360px", padding: "4px 8px", font: "12px/17px var(--font)" },
  ".cm-panels": { backgroundColor: "var(--surface-2)", color: "var(--fg)" },
  ".cm-panels.cm-panels-bottom": { borderTop: "1px solid var(--line)" },
  ".cm-searchMatch": { backgroundColor: "color-mix(in srgb, var(--warn) 25%, transparent)" },
  ".cm-foldPlaceholder": { backgroundColor: "var(--surface-3)", border: "1px solid var(--border)", color: "var(--fg-2)", padding: "0 6px" },
});

/** The nonce the hub gave this page for style elements, when it gave one. */
function pageNonce(): string | undefined {
  return document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')?.nonce || undefined;
}

function problemsAt(doc: Text, problems: LineProblem[]): Diagnostic[] {
  const out: Diagnostic[] = [];
  for (const p of problems) {
    if (p.line < 1 || p.line > doc.lines) {
      continue;
    }
    const l = doc.line(p.line);
    const indent = l.text.length - l.text.trimStart().length;
    out.push({ from: l.from + Math.min(indent, l.length), to: l.to, severity: p.severity, message: p.message });
  }
  return out;
}

// A key with nothing after it opens a mapping, and "|" or ">" a block of
// text: the line after it goes two columns in from the key. The YAML
// language leaves such a line at the key's own column.
const OPENS = /^([ \t]*)((?:-[ \t]+)?)[^\s#][^#]*:[ \t]*(?:[|>][-+0-9]*[ \t]*)?(?:#.*)?$/;

/** The indent of a new line after a key that opens a mapping or a block; undefined leaves it to the language. */
export const keyIndent = indentService.of((cx, pos) => {
  const before = cx.lineAt(pos, -1);
  const m = OPENS.exec(before.text.slice(0, pos - before.from));
  return m ? (m[1]?.length ?? 0) + (m[2]?.length ?? 0) + 2 : undefined;
});

/** The text's name, and the mark the screen's dialog puts the focus on when it opens. */
function contentAttrs(label: string, focus: boolean) {
  return EditorView.contentAttributes.of({ "aria-label": label, ...(focus ? { "data-focus": "" } : {}) });
}

/**
 * The editor of a YAML text. Its text is the screen's (value, onChange);
 * keys the screen takes (save, Format) reach onKeyDown first, and a key it
 * takes (preventDefault) goes no further.
 */
export function YamlEditor(p: {
  area: RefObject<EditorHandle | null>;
  value: string;
  onChange(v: string): void;
  onKeyDown?(e: KeyboardEvent): void;
  problems: LineProblem[];
  rows: number;
  label: string;
  focus: boolean;
  /** The text is of the whole form: a value the machine keeps is a badge, and guarded. */
  kept: boolean;
  /** The Talos line whose fields complete, "1.14"; none, nothing completes. */
  talos?: string | null;
}) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const [refusedAt, setRefusedAt] = useState(0);
  // The text the editor last gave the screen, or was given: a value that
  // differs from it is the screen's own (a load, Format), never an older
  // copy of what was typed.
  const sent = useRef(p.value);
  const form = useRef(new Compartment());
  const attrs = useRef(new Compartment());
  // The latest callbacks, read by the editor made once.
  const cb = useRef(p);
  useLayoutEffect(() => {
    cb.current = p;
  });

  // Made before the screen's own layout effects run, so that a screen may
  // put the focus in it at once.
  useLayoutEffect(() => {
    const nonce = pageNonce();
    const v = new EditorView({
      parent: host.current!,
      state: EditorState.create({
        doc: cb.current.value,
        extensions: [
          Prec.highest(
            EditorView.domEventHandlers({
              keydown(e) {
                cb.current.onKeyDown?.(e);
                return e.defaultPrevented;
              },
              // Typing over a selection is done here, not by the browser:
              // Chrome's own replace of coloured text writes a style
              // attribute, which the page's policy refuses (and reports).
              beforeinput(e, v) {
                if (e.inputType !== "insertText" || !e.data || v.state.selection.ranges.every((r) => r.empty) || v.composing) {
                  return false;
                }
                e.preventDefault();
                // A bracket or a quote wraps the selection, as closeBrackets does.
                v.dispatch(insertBracket(v.state, e.data) ?? v.state.update(v.state.replaceSelection(e.data), { userEvent: "input.type", scrollIntoView: true }));
                return true;
              },
            }),
          ),
          ...(nonce ? [EditorView.cspNonce.of(nonce)] : []),
          lineNumbers(),
          foldGutter(),
          highlightActiveLineGutter(),
          history(),
          drawSelection(),
          EditorState.allowMultipleSelections.of(true),
          keyIndent,
          indentOnInput(),
          bracketMatching(),
          closeBrackets(),
          autocompletion({ override: [fieldSource(() => cb.current.talos)] }),
          highlightActiveLine(),
          highlightSelectionMatches(),
          search({ top: true }),
          yaml(),
          syntaxHighlighting(colours),
          literalMarks,
          keptBadges,
          marks,
          keptGuard(() => setRefusedAt(Date.now())),
          form.current.of(keptForm.of(cb.current.kept)),
          look,
          EditorState.tabSize.of(2),
          keymap.of([...closeBracketsKeymap, ...defaultKeymap, ...searchKeymap, ...historyKeymap, ...foldKeymap, indentWithTab]),
          attrs.current.of(contentAttrs(cb.current.label, cb.current.focus)),
          EditorView.contentAttributes.of({ spellcheck: "false", autocapitalize: "off", autocorrect: "off" }),
          EditorView.updateListener.of((u) => {
            if (u.docChanged && !u.transactions.some((tr) => tr.annotation(external))) {
              setRefusedAt(0);
              sent.current = u.state.doc.toString();
              cb.current.onChange(sent.current);
            }
          }),
        ],
      }),
    });
    view.current = v;
    if (cb.current.focus) {
      v.focus();
    }
    return () => {
      v.destroy();
      view.current = null;
    };
  }, []);

  // The screen's text, when it is not what the editor gave it: a load, or Format's replace.
  useEffect(() => {
    const v = view.current;
    if (v && p.value !== sent.current) {
      sent.current = p.value;
      setRefusedAt(0);
      if (v.state.doc.toString() !== p.value) {
        v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: p.value }, annotations: external.of(true) });
      }
    }
  }, [p.value]);

  // A load may change the form, and with it the label.
  useEffect(() => {
    view.current?.dispatch({ effects: [form.current.reconfigure(keptForm.of(p.kept)), attrs.current.reconfigure(contentAttrs(p.label, p.focus))] });
  }, [p.kept, p.label, p.focus]);

  useEffect(() => {
    const v = view.current;
    if (!v) {
      return;
    }
    const byLine = new Map<number, LineMark>();
    for (const x of p.problems) {
      if (byLine.get(x.line) !== "error") {
        byLine.set(x.line, x.severity);
      }
    }
    v.dispatch(setDiagnostics(v.state, problemsAt(v.state.doc, p.problems)), { effects: setMarks.of(byLine) });
  }, [p.problems]);

  useImperativeHandle(
    p.area,
    () => ({
      focus: () => view.current?.focus(),
      selectLine(n: number) {
        const v = view.current;
        if (!v) {
          return;
        }
        // A line past the text (the hub's answer to an older one) is its last.
        const l = v.state.doc.line(Math.min(Math.max(n, 1), v.state.doc.lines));
        v.dispatch({ selection: EditorSelection.range(l.from, l.to), scrollIntoView: true });
        v.focus();
      },
    }),
    [],
  );

  return (
    <div className="cmw">
      <div ref={host} style={{ height: `${p.rows * 20 + 18}px` }} className="cmh" data-row />
      {/* One line always there, so that nothing moves when an edit is refused; said again at each refusal. */}
      <p className="dim cmr" aria-live="polite">
        {refusedAt ? <span key={refusedAt}>{KEPT_REFUSAL}</span> : ""}
      </p>
    </div>
  );
}
