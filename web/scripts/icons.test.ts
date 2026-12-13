import { readdirSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

// The console's icons are drawn from web/icons/svg through web/icons/build.py.
// A source changed without the component rebuilt, or the component edited by
// hand, fails here; so does a path that leaves its paint to the page's styles.
const file = (path: string) => readFileSync(fileURLToPath(new URL(path, import.meta.url)), "utf8");
const attr = (tag: string, name: string) => new RegExp(`\\s${name}="([^"]*)"`).exec(tag)?.[1];
const tags = (text: string) => [...text.matchAll(/<path\s[^>]*>/g)].map((m) => m[0]);
const paint = (tag: string, jsx: boolean) => ({
  d: attr(tag, "d"),
  fill: attr(tag, "fill"),
  stroke: attr(tag, "stroke"),
  width: attr(tag, jsx ? "strokeWidth" : "stroke-width"),
  cap: attr(tag, jsx ? "strokeLinecap" : "stroke-linecap"),
  join: attr(tag, jsx ? "strokeLinejoin" : "stroke-linejoin"),
  rule: attr(tag, jsx ? "fillRule" : "fill-rule"),
});

const manifest = JSON.parse(file("../icons/manifest.json")) as { icons: Record<string, unknown> };
const component = file("../src/shell/icons.tsx");
const shapes = new Map(
  [...component.matchAll(/^ {2}"([a-z0-9-]+)": ([\s\S]*?)(?=^ {2}"|^\} satisfies)/gm)].map((m) => [m[1], m[2]]),
);

describe("the icons", () => {
  it("are the same names in the manifest, svg/ and the component", () => {
    const names = Object.keys(manifest.icons).sort();
    const svgs = readdirSync(fileURLToPath(new URL("../icons/svg", import.meta.url)))
      .map((f) => f.replace(/\.svg$/, ""))
      .sort();
    expect(svgs).toEqual(names);
    expect([...shapes.keys()].sort()).toEqual(names);
  });

  it("draw each source's paths with the source's paint", () => {
    for (const name of Object.keys(manifest.icons)) {
      const want = tags(file(`../icons/svg/${name}.svg`)).map((t) => paint(t, false));
      const got = tags(shapes.get(name) ?? "").map((t) => paint(t, true));
      expect(got, name).toEqual(want);
      for (const p of got) {
        // Every path says its fill and stroke, so `.i` cannot round or double them.
        expect(p.fill, name).toBeDefined();
        expect(p.stroke, name).toBeDefined();
      }
    }
  });
});
