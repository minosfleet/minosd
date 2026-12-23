// A class fixed to the window belongs to one thing: a second use of its name
// elsewhere would lift ordinary text out of its place and over the page.

import { readdirSync, readFileSync } from "node:fs";

import { describe, expect, it } from "vitest";

const dir = "src/styles";
const sheets = readdirSync(dir)
  .filter((f) => f.endsWith(".css"))
  .map((f) => [f, readFileSync(`${dir}/${f}`, "utf8")] as const);

describe("the style sheets", () => {
  it("give a class fixed to the window no second meaning", () => {
    const rules = sheets.flatMap(([file, text]) =>
      [...text.replace(/\/\*[\s\S]*?\*\//g, "").matchAll(/([^{}]+)\{([^{}]*)\}/g)].flatMap(([, sel = "", body = ""]) =>
        sel.split(",").map((s) => ({ file, sel: s.trim(), fixed: /position:\s*fixed/.test(body) })),
      ),
    );
    const fixed = rules.filter((r) => r.fixed && /^\.[\w-]+$/.test(r.sel));
    expect(fixed.length).toBeGreaterThan(0);
    for (const f of fixed) {
      expect(rules.filter((r) => r.sel === f.sel && r.file !== f.file).map((r) => `${r.sel} in ${r.file} and ${f.file}`)).toEqual([]);
    }
  });
});
