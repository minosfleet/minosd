// A value the machine keeps (`!kept`): the hub has none, so a text of the
// whole form names it with the token alone after its key. The editor and the
// read views find it the same way.

// A key (a list element's key too) and the token after it, then at most a
// comment: what the hub takes as a kept value. A bare list element is no
// field a machine keeps, and the hub refuses it.
const KEPT_LINE = /^([ \t]*)((?:-[ \t]+)?[^\s#][^#]*?:)[ \t]+!kept[ \t]*(?:#.*)?$/;

/** Where a line's text starts after its indent, and where its kept value is; null when it holds none. */
export function keptMatch(line: string): { start: number; at: number } | null {
  if (!line.includes("!kept")) {
    return null;
  }
  const m = KEPT_LINE.exec(line);
  if (!m) {
    return null;
  }
  const start = m[1]?.length ?? 0;
  return { start, at: line.indexOf("!kept", start + (m[2]?.length ?? 0)) };
}

/** Where a line's kept value starts, or -1 when the line holds none. */
export function keptAt(line: string): number {
  return keptMatch(line)?.at ?? -1;
}
