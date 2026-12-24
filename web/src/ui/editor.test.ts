import { insertNewlineAndIndent } from "@codemirror/commands";
import { yaml } from "@codemirror/lang-yaml";
import { EditorState } from "@codemirror/state";
import { describe, expect, it } from "vitest";

import { keptIn, keyIndent } from "./editor";

describe("a value the machine keeps", () => {
  it("is found after a key, a comment after it too, and not a token alone, glued, in a flow map or a bare list element", () => {
    const doc = EditorState.create({ doc: "machine:\n  token: !kept\ncerts:\n  - name: !kept # a note\n  !kept\n  x: !keptx\n  y: {z: !kept}\n  - !kept\n" }).doc;
    expect(keptIn(doc).map((k) => [doc.lineAt(k.from).number, doc.sliceString(k.from, k.to)])).toEqual([[2, "!kept"], [4, "!kept"]]);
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
