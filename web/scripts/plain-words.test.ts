// The words a person reads in the console are the usual ones (ADR 0249):
// this reads every text of the sources (the text between tags, the
// attributes that are read out or shown, and the strings that hold a
// phrase) and refuses the project's own words where a usual one exists.
// Comments, identifiers, addresses and keys are not texts.

import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";

const SRC = join(import.meta.dirname, "..", "src");

/** The word not to use, and what to say instead. */
const USUAL: [RegExp, string][] = [
  [/\b(the|this|a) hubs?\b|\bhub('s|’s)\b/i, "minosd"],
  [/\bgoodbye\b/i, "detached"],
  [/(?<!-)\bintents?\b/i, "configuration"],
  [/\blayers?\b/i, "patch"],
  [/\bdeclared? (configuration|patch|version)/i, "configuration, save"],
  [/\bbindings?\b/i, "role assignment"],
  [/\b(the|whole|your) fleet\b/i, "all clusters"],
  [/\b(leads?|led) (by|from|back)\b|\bthe lead\b/i, "managed by"],
  [/\bis spent\b/i, "already used"],
  [/\b(person|people)\b/i, "user"],
  [/\b(observe|manage) mode\b|\bagent observes\b/i, "management on / off"],
  [/\bwithheld\b/i, "hidden"],
  [/\bNot (saved|made|created|removed|added|read|done):/, "Couldn't …:"],
  [/\bdid not answer\b|\bdoes not answer\b/i, "Couldn't load …"],
  [/\bis said\b|\bsays so\b/i, "shown"],
];

const SHOWN = new Set(["title", "label", "placeholder", "aria-label", "facts", "empty", "text", "word", "header", "summary"]);

/** The texts of a source, each with its line. */
export function texts(name: string, source: string): { line: number; text: string }[] {
  const file = ts.createSourceFile(name, source, ts.ScriptTarget.Latest, true, name.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const out: { line: number; text: string }[] = [];
  const add = (n: ts.Node, text: string) => out.push({ line: file.getLineAndCharacterOfPosition(n.getStart(file)).line + 1, text: text.replace(/\s+/g, " ").trim() });
  const named = (n: ts.Node): string => {
    const p = n.parent;
    if (ts.isJsxExpression(p)) {
      return named(p);
    }
    return (ts.isJsxAttribute(p) || ts.isPropertyAssignment(p)) && p.name ? p.name.getText(file).replace(/"/g, "") : "";
  };
  const literal = (n: ts.Node, text: string) => {
    // What a text is compared with is no text of ours.
    if (ts.isCallExpression(n.parent) && /\.(startsWith|endsWith|includes)$/.test(n.parent.expression.getText(file))) {
      return;
    }
    // An address, a query key or a class list is no text; one word is one only where it is shown.
    if (/^[/#.]|:\/\/|=/.test(text) || named(n) === "className") {
      return;
    }
    if (/[a-z] [a-z]/i.test(text) || SHOWN.has(named(n))) {
      add(n, text);
    }
  };
  const visit = (n: ts.Node): void => {
    if (ts.isImportDeclaration(n) || ts.isTypeNode(n)) {
      return;
    }
    if (ts.isJsxText(n)) {
      add(n, n.text);
    } else if (ts.isTemplateExpression(n)) {
      literal(n, n.head.text + n.templateSpans.map((s) => `…${s.literal.text}`).join(""));
    } else if (ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n)) {
      literal(n, n.text);
    }
    ts.forEachChild(n, visit);
  };
  visit(file);
  return out.filter((t) => /[a-z]/i.test(t.text));
}

export function unusual(name: string, source: string): string[] {
  return texts(name, source).flatMap(({ line, text }) =>
    USUAL.filter(([word]) => word.test(text)).map(([word, instead]) => `${name}:${line}: "${text.slice(0, 140)}" has ${text.match(word)?.[0]}: say ${instead}`),
  );
}

function sources(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) {
      return e.name === "gen" ? [] : sources(p);
    }
    return /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name) ? [p] : [];
  });
}

describe("the console's words", () => {
  it("are the usual ones in every text", () => {
    const files = sources(SRC);
    expect(files.length).toBeGreaterThan(100);
    expect(files.flatMap((f) => unusual(relative(SRC, f), readFileSync(f, "utf8")))).toEqual([]);
  });

  it("are found wherever a person reads them, and nowhere else", () => {
    const bad = (s: string) => unusual("x.tsx", s).length;
    expect(bad(`const x = <p>The hub did it</p>;`)).toBe(1);
    expect(bad(`const x = <p title="Goodbye" />;`)).toBe(1);
    expect(bad("const x = `Saved by ${a} in the hub`;")).toBe(1);
    expect(bad(`const x = { title: "Layers" };`)).toBe(1);
    expect(bad(`// the hub said goodbye\nconst intent = f("/clusters/x/intent"); const k = "layer";`)).toBe(0);
    expect(bad(`const x = <p className="hub the hub">minosd</p>;`)).toBe(0);
  });
});
