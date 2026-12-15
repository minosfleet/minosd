// Where the cursor stands in a YAML text of Talos documents, for completion
// from a line's fields (getTalosLineFields): the document's kind, the path
// of the mapping the cursor writes a key into, or the path of the key whose
// value it writes. Read from the indentation of the lines above, as YAML is
// written in block style; flow collections ({ }, [ ]) are not followed.

import type { TalosDocumentFields, TalosField } from "../api/gen/minosd.schemas";

export type At =
  | { mode: "key"; kind: string | null; parent: string; prefix: string; from: number }
  | { mode: "value"; kind: string | null; path: string; prefix: string; from: number };

// A line's indent, a list item's dash, and a key with its colon.
const LINE = /^([ \t]*)(-[ \t]+)?(?:([^\s#:'"][^#:'"]*?)[ \t]*:(?=[ \t]|$))?/;

interface Parsed {
  ws: number;
  dash: number;
  key: string | undefined;
  rest: string;
}

function parse(l: string): Parsed {
  const m = LINE.exec(l);
  return { ws: m?.[1]?.length ?? 0, dash: m?.[2]?.length ?? 0, key: m?.[3], rest: l.slice(m?.[0]?.length ?? 0) };
}

/** The kind a document names, "v1alpha1" for the machine configuration, null when it says neither. */
function kindOf(lines: readonly string[]): string | null {
  for (const l of lines) {
    const m = /^kind:[ \t]*([^\s#]+)/.exec(l);
    if (m) {
      return m[1] ?? null;
    }
  }
  return lines.some((l) => /^(machine|cluster|version|debug|persist):/.test(l)) ? "v1alpha1" : null;
}

/**
 * Where the cursor is: text is the whole text, pos the cursor's offset.
 * Null where nothing is offered: in a comment or a quoted string, or on a
 * line that neither starts a key nor follows one with its value.
 */
export function cursorAt(text: string, pos: number): At | null {
  const start = text.lastIndexOf("\n", pos - 1) + 1;
  const line = text.slice(start, pos);
  if (/[#'"{}[\]]/.test(line)) {
    return null;
  }
  // The document of the cursor: between the "---" lines around it.
  const above = start > 0 ? text.slice(0, start - 1).split("\n") : [];
  let first = 0;
  for (let i = above.length - 1; i >= 0; i--) {
    if ((above[i] ?? "").startsWith("---")) {
      first = i + 1;
      break;
    }
  }
  const after = text.slice(pos).split("\n");
  const tail = after.slice(1);
  const next = tail.findIndex((l) => l.startsWith("---"));
  const doc = [...above.slice(first), line + (after[0] ?? ""), ...(next >= 0 ? tail.slice(0, next) : tail)];
  const kind = kindOf(doc);

  const here = parse(line);
  let mode: "key" | "value";
  let prefix: string;
  if (here.key !== undefined) {
    prefix = here.rest.trimStart();
    if (/\s/.test(prefix)) {
      return null;
    }
    mode = "value";
  } else {
    prefix = here.rest;
    if (!/^[\w.-]*$/.test(prefix)) {
      return null;
    }
    mode = "key";
  }

  // Up the lines above: each mapping that holds the cursor's key. col is
  // the column a parent's key must be left of; inItem, that the key is in
  // a list item, which its parent holds as "[]".
  let col = here.ws + here.dash;
  let inItem = here.dash > 0;
  if (inItem) {
    col = here.ws;
  }
  const keys: string[] = [];
  for (let i = above.length - 1; i >= first && col > 0; i--) {
    const l = above[i] ?? "";
    if (!l.trim() || /^\s*#/.test(l)) {
      continue;
    }
    const p = parse(l);
    const keyCol = p.ws + p.dash;
    if (!inItem && p.dash > 0 && keyCol === col) {
      // The first key of the list item this key is in.
      col = p.ws;
      inItem = true;
      continue;
    }
    // A list may stand at its key's own indent ("key:" then "- item").
    const holds = keyCol < col || (inItem && p.dash === 0 && keyCol === col && p.rest.trim() === "");
    if (!holds) {
      continue;
    }
    if (p.key === undefined || p.rest.trim() !== "") {
      // A line left of the cursor's that is no "key:" alone: not block YAML we follow.
      return null;
    }
    keys.unshift(inItem ? `${p.key}[]` : p.key);
    col = p.dash > 0 ? p.ws : keyCol;
    inItem = p.dash > 0;
  }
  if (inItem && keys.length === 0) {
    return null;
  }
  const parent = keys.join(".");
  const from = pos - prefix.length;
  if (mode === "value") {
    const path = parent ? `${parent}.${here.key}` : (here.key as string);
    return { mode, kind, path, prefix, from };
  }
  return { mode, kind, parent, prefix, from };
}

/** The path a field sits under: "" at a document's root. */
function parentOf(path: string): string {
  const i = path.lastIndexOf(".");
  return i < 0 ? "" : path.slice(0, i);
}

/** An offer: what is put in the text, its type and the schema's sentence. */
export interface Offer {
  label: string;
  type?: string;
  info?: string;
}

/** What completes at a place: the keys of its mapping, or the values of its key. */
export function offers(at: At, docs: readonly TalosDocumentFields[]): Offer[] {
  if (at.mode === "value") {
    if (at.path === "kind") {
      return docs.filter((d) => d.kind !== "v1alpha1" && d.kind.startsWith(at.prefix)).map((d) => ({ label: d.kind, type: "kind", info: d.apiVersion && `apiVersion: ${d.apiVersion}` }));
    }
    const f = docs.find((d) => d.kind === (at.kind ?? "v1alpha1"))?.fields.find((x) => x.path === at.path);
    return (f?.values ?? []).filter((x) => x.startsWith(at.prefix)).map((x) => ({ label: x, type: f?.type }));
  }
  const keys = (d: TalosDocumentFields) => d.fields.filter((f: TalosField) => parentOf(f.path) === at.parent && f.path.slice(at.parent ? at.parent.length + 1 : 0).startsWith(at.prefix));
  const offer = (f: TalosField): Offer => ({ label: at.parent ? f.path.slice(at.parent.length + 1) : f.path, type: f.type, info: f.description });
  if (at.kind === null && at.parent === "") {
    // A document that names no kind yet: the machine configuration's keys, or a kind.
    const mc = docs.find((d) => d.kind === "v1alpha1");
    return [...(mc ? keys(mc).map(offer) : []), ...["apiVersion", "kind"].filter((k) => k.startsWith(at.prefix)).map((k) => ({ label: k }))];
  }
  const doc = docs.find((d) => d.kind === (at.kind ?? "v1alpha1"));
  return doc ? keys(doc).map(offer) : [];
}
