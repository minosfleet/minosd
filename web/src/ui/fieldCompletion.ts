// Completion of Talos fields in the editor: the keys of the mapping the
// cursor writes into, and the values of the key it follows, from the fields
// of the cluster's Talos line that the hub reads from its own schemas. The
// fields of a line are read once per page, at its first completion, not
// when the editor opens.

import type { Completion, CompletionContext, CompletionResult, CompletionSource } from "@codemirror/autocomplete";

import { getTalosLineFields } from "../api/gen/minosd";
import type { TalosDocumentFields } from "../api/gen/minosd.schemas";
import { cursorAt, offers } from "../lib/yamlPath";

const read = new Map<string, Promise<TalosDocumentFields[]>>();

/** The fields of a line, read once; a line the hub has no schema for, or a failed read, offers nothing. */
export function fieldsOf(line: string): Promise<TalosDocumentFields[]> {
  let f = read.get(line);
  if (!f) {
    f = getTalosLineFields(line).then(
      (r) => r.documents,
      () => [],
    );
    read.set(line, f);
  }
  return f;
}

/** "v1.14.7" and others as the newest of their minor lines, "1.14"; null when none is a version. */
export function newestLine(versions: readonly string[]): string | null {
  let best: [number, number] | null = null;
  for (const v of versions) {
    const m = /^v?(\d+)\.(\d+)(?:\.|$)/.exec(v);
    if (!m) {
      continue;
    }
    const at: [number, number] = [Number(m[1]), Number(m[2])];
    if (!best || at[0] > best[0] || (at[0] === best[0] && at[1] > best[1])) {
      best = at;
    }
  }
  return best && `${best[0]}.${best[1]}`;
}

/**
 * The completion source: line gives the Talos line of the moment (null for
 * none), fields reads its fields. Nothing is offered unasked at an empty
 * place, so that a new line does not open a list.
 */
export function fieldSource(line: () => string | null | undefined, fields: (line: string) => Promise<TalosDocumentFields[]> = fieldsOf): CompletionSource {
  return async (ctx: CompletionContext): Promise<CompletionResult | null> => {
    const l = line();
    if (!l) {
      return null;
    }
    const at = cursorAt(ctx.state.sliceDoc(), ctx.pos);
    if (!at || (!ctx.explicit && at.prefix === "")) {
      return null;
    }
    const docs = await fields(l);
    const options = offers(at, docs).map(
      (o): Completion => ({
        label: o.label,
        type: at.mode === "key" ? "property" : "enum",
        ...(o.type ? { detail: o.type } : {}),
        ...(o.info ? { info: o.info } : {}),
        // A key's colon comes with it, and a scalar's space.
        ...(at.mode === "key" ? { apply: o.type === "object" || o.type === "array" ? `${o.label}:` : `${o.label}: ` } : {}),
      }),
    );
    return options.length ? { from: at.from, options, validFor: /^[\w.-]*$/ } : null;
  };
}
