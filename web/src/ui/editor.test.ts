import { history, insertNewlineAndIndent, undo } from "@codemirror/commands";
import { yaml } from "@codemirror/lang-yaml";
import { EditorState, type TransactionSpec } from "@codemirror/state";
import { describe, expect, it } from "vitest";

import { keptForm, keptGuard, keptIn, keyIndent } from "./editor";

// The guard of a value the machine keeps, on the editor's state alone: which
// edits it lets through and which it refuses, whatever the screen.

const text = "machine:\n  token: !kept\n  type: worker\ncerts:\n  - name: !kept\n";

function edit(doc: string, spec: (s: EditorState) => TransactionSpec, whole = true) {
  let refused = 0;
  const s = EditorState.create({ doc, extensions: [history(), keptGuard(() => refused++), keptForm.of(whole)] });
  const after = s.update({ ...spec(s), userEvent: "input" }).state;
  return { text: after.doc.toString(), refused, state: after };
}
const at = (s: EditorState, what: string) => s.doc.toString().indexOf(what);

describe("the guard of a kept value", () => {
  it("finds a kept value after a key, a comment after it too, and not a token alone, glued or a bare list element", () => {
    const s = EditorState.create({ doc: text + "  !kept\n  x: !keptx\n  y: !kept # a note\n  - !kept\n" });
    expect(keptIn(s.doc).map((k) => s.doc.lineAt(k.from).number)).toEqual([2, 5, 8]);
  });

  for (const [what, spec] of [
    ["cuts the token", (s: EditorState) => ({ changes: { from: at(s, "!kept") + 1, to: at(s, "!kept") + 3 } })],
    ["deletes the token alone", (s: EditorState) => ({ changes: { from: at(s, "!kept"), to: at(s, "!kept") + 5 } })],
    ["glues text to it", (s: EditorState) => ({ changes: { from: at(s, "!kept") + 5, insert: "x" } })],
    ["writes a value after it", (s: EditorState) => ({ changes: { from: at(s, "!kept") + 5, insert: " 1" } })],
    ["joins its line with the next", (s: EditorState) => ({ changes: { from: at(s, "!kept") + 5, to: at(s, "!kept") + 6 } })],
    ["leaves its key empty", (s: EditorState) => ({ changes: { from: at(s, "token"), to: at(s, "token") + 6 } })],
    ["writes a token alone", (s: EditorState) => ({ changes: { from: s.doc.length, insert: "!kept\n" } })],
  ] as const) {
    it(`refuses an edit that ${what}`, () => {
      const r = edit(text, spec);
      expect([r.text, r.refused]).toEqual([text, 1]);
    });
  }

  it("lets its whole line go, from the key on, and undo brings it back", () => {
    const r = edit(text, (s) => ({ changes: { from: at(s, "token"), to: at(s, "!kept") + 5 } }));
    expect([r.text, r.refused]).toEqual(["machine:\n  \n  type: worker\ncerts:\n  - name: !kept\n", 0]);
    let back = r.state;
    undo({ state: back, dispatch: (tr) => (back = tr.state) });
    expect(back.doc.toString()).toBe(text);
  });

  it("lets an edit elsewhere through, and a new kept value written whole", () => {
    expect(edit(text, (s) => ({ changes: { from: at(s, "worker"), to: at(s, "worker") + 6, insert: "controlplane" } })).refused).toBe(0);
    expect(edit(text, (s) => ({ changes: { from: s.doc.length, insert: "other: !kept\n" } })).refused).toBe(0);
  });

  it("lets a comment be written after it", () => {
    expect(edit(text, (s) => ({ changes: { from: at(s, "!kept") + 5, insert: " # mine" } })).refused).toBe(0);
  });

  it("guards nothing in the patches form, where the hub refuses the token", () => {
    const r = edit(text, (s) => ({ changes: { from: at(s, "!kept"), to: at(s, "!kept") + 5 } }), false);
    expect(r.refused).toBe(0);
    expect(r.text).toBe(text.replace("!kept", ""));
  });

  it("lets a text without the token through untouched", () => {
    expect(edit("a: 1\n", () => ({ changes: { from: 0, to: 5, insert: "b: 2\n" } }))).toMatchObject({ text: "b: 2\n", refused: 0 });
  });
});

describe("Enter after a key", () => {
  const enter = (marked: string) => {
    const at = marked.indexOf("‸");
    let s = EditorState.create({ doc: marked.slice(0, at) + marked.slice(at + 1), selection: { anchor: at }, extensions: [keyIndent, yaml()] });
    insertNewlineAndIndent({ state: s, dispatch: (tr) => void (s = tr.state) });
    return s.doc.toString();
  };

  it("goes two columns in after a key that opens a mapping or a block", () => {
    expect(enter("machine:‸")).toBe("machine:\n  ");
    expect(enter("machine:\n  network:‸\ncluster: {}")).toBe("machine:\n  network:\n    \ncluster: {}");
    expect(enter("machine:\n  files:\n  - content: |‸")).toBe("machine:\n  files:\n  - content: |\n      ");
    expect(enter("machine:\n  files:\n  - path: /x\n    content: >-‸")).toBe("machine:\n  files:\n  - path: /x\n    content: >-\n      ");
    expect(enter("machine: # a comment‸")).toBe("machine: # a comment\n  ");
  });

  it("stays at the key's column after a value, and where the cursor splits a line", () => {
    expect(enter("machine:\n  type: worker‸")).toBe("machine:\n  type: worker\n  ");
    expect(enter("machine:\n  type: ‸worker")).toBe("machine:\n  type: \n    worker");
  });
});
