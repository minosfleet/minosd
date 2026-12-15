// The editor's completion of Talos fields: what it offers where, that it
// reads the fields of the newest line only when asked, and that a key
// comes with its colon.

import { CompletionContext } from "@codemirror/autocomplete";
import { EditorState } from "@codemirror/state";
import { describe, expect, it, vi } from "vitest";

import type { TalosDocumentFields } from "../api/gen/minosd.schemas";
import { fieldSource, newestLine } from "./fieldCompletion";

const docs: TalosDocumentFields[] = [
  {
    kind: "v1alpha1",
    fields: [
      { path: "machine", type: "object" },
      { path: "machine.network", type: "object", description: "The machine's network." },
      { path: "machine.nodeLabels", type: "object" },
      { path: "machine.type", type: "string", values: ["controlplane", "worker"] },
    ],
  },
];

async function complete(marked: string, opts: { explicit?: boolean; line?: string | null } = {}) {
  const pos = marked.indexOf("|");
  const state = EditorState.create({ doc: marked.slice(0, pos) + marked.slice(pos + 1) });
  const fields = vi.fn(async () => docs);
  const src = fieldSource(() => (opts.line === undefined ? "1.14" : opts.line), fields);
  const r = await src(new CompletionContext(state, pos, opts.explicit ?? false));
  return { r, fields };
}

describe("fieldSource", () => {
  it("offers the keys of the mapping, each with its colon, type and sentence", async () => {
    const { r, fields } = await complete("machine:\n  n|");
    expect(fields).toHaveBeenCalledWith("1.14");
    expect(r?.from).toBe(11);
    expect(r?.options).toEqual([
      { label: "network", type: "property", detail: "object", info: "The machine's network.", apply: "network:" },
      { label: "nodeLabels", type: "property", detail: "object", apply: "nodeLabels:" },
    ]);
  });

  it("a scalar key comes with a space after its colon; a value comes alone", async () => {
    expect((await complete("machine:\n  ty|")).r?.options[0]?.apply).toBe("type: ");
    const { r } = await complete("machine:\n  type: w|");
    expect(r?.options).toEqual([{ label: "worker", type: "enum", detail: "string" }]);
  });

  it("an empty place offers only when asked, and then reads the fields", async () => {
    const quiet = await complete("machine:\n  |");
    expect(quiet.r).toBeNull();
    expect(quiet.fields).not.toHaveBeenCalled();
    expect((await complete("machine:\n  |", { explicit: true })).r?.options.map((o) => o.label)).toEqual(["network", "nodeLabels", "type"]);
  });

  it("nothing without a Talos line, in a comment, or where nothing matches", async () => {
    const none = await complete("machine:\n  n|", { line: null });
    expect(none.r).toBeNull();
    expect(none.fields).not.toHaveBeenCalled();
    expect((await complete("# mach|")).r).toBeNull();
    expect((await complete("machine:\n  zz|")).r).toBeNull();
  });
});

describe("newestLine", () => {
  it("the newest minor line among versions, by number", () => {
    expect(newestLine(["v1.13.12", "v1.14.7", "v1.9.5"])).toBe("1.14");
    expect(newestLine(["1.9.0", "1.10.1"])).toBe("1.10");
    expect(newestLine(["v2.0.0", "v1.14.7"])).toBe("2.0");
  });

  it("none when no version is one", () => {
    expect(newestLine([])).toBeNull();
    expect(newestLine(["unknown"])).toBeNull();
  });
});
