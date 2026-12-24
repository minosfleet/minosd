// A value the machine keeps (`!kept`): the hub has none, so a text names it
// with the token alone after its key. The editor and the read views find it
// the same way.

// A key (a list element's key too) and the token after it, then at most a
// comment: what the hub takes as a kept value. A bare list element is no
// field a machine keeps, and the hub refuses it.
const KEPT_LINE = /^([ \t]*)((?:-[ \t]+)?[^\s#][^#]*?:)[ \t]+!kept[ \t]*(?:#.*)?$/;

/** Where a line's kept value starts, or -1 when the line holds none. */
export function keptAt(line: string): number {
  if (!line.includes("!kept")) {
    return -1;
  }
  const m = KEPT_LINE.exec(line);
  return m ? line.indexOf("!kept", (m[1]?.length ?? 0) + (m[2]?.length ?? 0)) : -1;
}
