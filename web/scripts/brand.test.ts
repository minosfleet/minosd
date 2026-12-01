import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

import { LOGO } from "../src/shell/brand.ts";

// The interface draws the logo of docs/brand: the logo (the mark and the
// word) in the side bar and on the sign-in card, and the small mark as the
// favicon, all copied from those files. A change to a file that is not
// carried into the interface fails here, and so does a favicon that asks for
// anything or needs a style the hub's policy refuses.
const file = (path: string) => readFileSync(fileURLToPath(new URL(path, import.meta.url)), "utf8");
const attr = (svg: string, name: string) => new RegExp(`\\s${name}=["']([^"']+)["']`).exec(svg)?.[1];
const paths = (svg: string) => [...svg.matchAll(/<path\s[^>]*>/g)].map((m) => m[0]);

describe("the logo", () => {
  it("in the side bar and on the sign-in card is docs/brand/minosd-logo.svg", () => {
    const svg = file("../../docs/brand/minosd-logo.svg");
    expect(LOGO.viewBox).toBe(attr(svg, "viewBox"));
    const [mark, word, ...rest] = paths(svg);
    expect(rest).toEqual([]);
    expect(LOGO.mark).toBe(attr(mark, "d"));
    expect(attr(mark, "fill")).toBe("currentColor");
    // The stroke rounds the mark's corners; the interface draws it from LOGO too.
    expect(attr(mark, "stroke")).toBe("currentColor");
    expect(String(LOGO.strokeWidth)).toBe(attr(mark, "stroke-width"));
    expect(LOGO.strokeLinejoin).toBe(attr(mark, "stroke-linejoin"));
    expect(LOGO.word).toBe(attr(word, "d"));
    expect(attr(word, "fill")).toBe("currentColor");
    expect(attr(word, "stroke")).toBeUndefined();
  });

  it("for GitHub's two themes is docs/brand/minosd-logo.svg in one fixed colour each", () => {
    // An image on GitHub cannot take the page's text colour, so the README
    // shows one of these two files by the reader's colour scheme.
    const svg = file("../../docs/brand/minosd-logo.svg");
    for (const [name, colour] of [
      ["minosd-logo-on-light.svg", "#0c1016"],
      ["minosd-logo-on-dark.svg", "#e8ebf1"],
    ] as const) {
      expect(file(`../../docs/brand/${name}`), name).toBe(svg.replaceAll("currentColor", colour));
    }
  });

  it("as the favicon is docs/brand/minosd-mark-small.svg, two files of the hub, in the themes' text colours", () => {
    // index.html links exactly two icons, files of the hub's own origin,
    // chosen by the system's colour scheme. A browser that ignores media
    // takes the last one, so the last is the light theme's: a dark mark,
    // visible on a light tab bar.
    const html = file("../index.html");
    const icons = [...html.matchAll(/<link\s[^>]*rel="icon"[^>]*>/g)].map((m) => m[0]);
    expect(icons).toEqual([
      '<link rel="icon" type="image/svg+xml" href="/favicon-dark.svg" media="(prefers-color-scheme: dark)" />',
      '<link rel="icon" type="image/svg+xml" href="/favicon-light.svg" media="(prefers-color-scheme: light)" />',
    ]);
    expect(html).not.toContain("data:");

    // The colours are the text colours of tokens.css: the first --fg is the
    // light theme's, the second the dark theme's.
    const tokens = file("../src/styles/tokens.css");
    const fg = [...tokens.matchAll(/--fg:\s*(#[0-9a-f]{6});/g)].map((m) => m[1]);
    expect(fg.length).toBeGreaterThanOrEqual(2);
    const small = file("../../docs/brand/minosd-mark-small.svg");
    expect(attr(small, "fill")).toBe("currentColor");

    for (const [name, colour] of [
      ["favicon-light.svg", fg[0]],
      ["favicon-dark.svg", fg[1]],
    ] as const) {
      const icon = file(`../public/${name}`);
      expect(attr(icon, "viewBox"), name).toBe(attr(small, "viewBox"));
      expect(attr(icon, "d"), name).toBe(attr(small, "d"));
      expect(attr(icon, "fill"), name).toBe(colour);
      // The stroke that rounds the mark's corners, in the same colour.
      expect(attr(small, "stroke")).toBe("currentColor");
      expect(attr(icon, "stroke"), name).toBe(colour);
      for (const a of ["stroke-width", "stroke-linejoin"]) {
        expect(attr(icon, a), `${name} ${a}`).toBe(attr(small, a));
      }
      // One element drawn, nothing styled, nothing referred to: no style
      // element or attribute, no script, no href, no url(), no address of
      // any origin other than the SVG namespace name.
      expect(icon.match(/<[a-z]+/g), name).toEqual(["<svg", "<path"]);
      expect(icon, name).not.toMatch(/<style|style=|<script|\son[a-z]+=/i);
      expect(icon.replace('xmlns="http://www.w3.org/2000/svg"', ""), name).not.toMatch(/href|url\(|\/\/|data:/i);
    }
  });
});
