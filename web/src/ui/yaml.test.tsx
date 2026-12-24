import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { lineDiff } from "../lib/linediff";
import { CodeLines, DiffLines } from "./code";
import { diffPieces, YamlLine, yamlLines, type Piece } from "./yaml";

// The read views' colours: which class each part of a YAML text gets, the
// badge of a value the machine keeps, and a changed part marked over them.

const classes = (line: Piece[] | undefined) => (line ?? []).filter((p) => p.text.trim()).map((p) => `${p.cls ?? "-"}:${p.text.trim()}`);

describe("YAML in colour", () => {
  it("colours keys, strings, numbers, words, comments and tags", () => {
    const lines = yamlLines('machine:\n  type: worker # role\n  port: 6443\n  on: true\n  name: "a b"\n  token: !kept\n');
    expect(classes(lines[0])).toEqual(["y-k:machine", "y-p::"]);
    expect(classes(lines[1])).toEqual(["y-k:type", "y-p::", "y-s:worker", "y-c:# role"]);
    expect(classes(lines[2])).toEqual(["y-k:port", "y-p::", "y-n:6443"]);
    expect(classes(lines[3])).toEqual(["y-k:on", "y-p::", "y-n:true"]);
    expect(classes(lines[4])).toEqual(["y-k:name", "y-p::", 'y-s:"a b"']);
    expect(classes(lines[5])).toEqual(["y-k:token", "y-p::", "y-t:!kept"]);
  });

  it("reads a block scalar as one string, a comment-like line inside it included", () => {
    const lines = yamlLines("contents: |\n  # not a comment\n  x: 1\nnext: 2\n");
    expect(classes(lines[1])).toEqual(["y-s:# not a comment"]);
    expect(classes(lines[2])).toEqual(["y-s:x: 1"]);
    expect(classes(lines[3])).toEqual(["y-k:next", "y-p::", "y-n:2"]);
  });

  it("shows a kept value as its badge, never as the bare word", () => {
    const { container } = render(<CodeLines text={"machine:\n  token: !kept\n  - !kept\n  x: !kept1\n  y: !kept # c\n"} label="t" kept />);
    expect(container.querySelectorAll(".kept")).toHaveLength(2);
    expect(container.querySelector(".kept")?.textContent).toBe("🔒 stored on the machine");
    const rows = [...container.querySelectorAll(".src > div")].map((r) => r.lastElementChild?.textContent);
    expect(rows[1]).toBe("  token: 🔒 stored on the machine");
    // Not kept values: a bare list element, a token glued to text. A comment may follow one.
    expect(rows[2]).toBe("  - !kept");
    expect(rows[3]).toBe("  x: !kept1");
    expect(rows[4]).toBe("  y: 🔒 stored on the machine # c");
  });

  it("leaves the token as text in the patches form, where the hub refuses it", () => {
    const { container } = render(<CodeLines text={"token: !kept\n"} label="t" />);
    expect(container.querySelector(".kept")).toBeNull();
    expect(container.textContent).toContain("token: !kept");
  });

  it("marks the changed part of a changed line across its colours", () => {
    const { container } = render(<YamlLine pieces={yamlLines("  port: 6443")[0] ?? []} mark={{ from: 4, to: 10, cls: "ta" }} />);
    const marks = [...container.querySelectorAll("mark.ta")];
    expect(marks.map((m) => m.textContent).join("")).toBe("rt: 64");
    expect(container.textContent).toBe("  port: 6443");
    expect(container.querySelector("mark.ta .y-n")?.textContent).toBe("64");
  });

  it("colours a removed line as it stood in the old text", () => {
    const rows = [
      { op: " ", text: "contents: |" },
      { op: "-", text: "  a: 1" },
      { op: "+", text: "b: 2" },
    ];
    const p = diffPieces(rows);
    expect(classes(p[1] ?? undefined)).toEqual(["y-s:a: 1"]);
    // The new text has no block scalar: the added line is a key.
    expect(classes(p[2] ?? undefined)).toEqual(["y-k:b", "y-p::", "y-n:2"]);
  });

  it("keeps the words of a difference whole", () => {
    const d = lineDiff("a: 1\ntoken: !kept\n", "a: 2\ntoken: !kept\n");
    const { container } = render(<DiffLines diff={d ?? []} label="d" kept />);
    const rows = [...container.querySelectorAll(".src > div")].map((r) => r.lastElementChild?.textContent);
    expect(rows).toEqual(["a: 1", "a: 2", "token: 🔒 stored on the machine"]);
    expect(container.querySelector(".del mark.td")?.textContent).toBe("1");
  });

  it("leaves the page's own elements alone", () => {
    expect((globalThis as { Prism?: { manual?: boolean } }).Prism?.manual).toBe(true);
  });
});
