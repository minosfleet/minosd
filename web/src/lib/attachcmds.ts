// What both wizards' commands share: the agent's namespace, quoting for a
// POSIX shell, and the Talos line picked first. The add wizard's link and
// states are in attachlink.ts, the minosctl commands in minosctl.ts, the
// remove wizard's states in detachcmds.ts. Nothing here makes a request.

/** The agent's namespace: the inventory's (a test holds the two equal). */
export const NS = "minosd-system";

/** A text in single quotes for a POSIX shell. */
export function shellQuote(s: string): string {
  return `'${s.replaceAll("'", `'\\''`)}'`;
}

/** The Talos lines offered, oldest first, and the one picked first: 1.14 when it is there. */
export function defaultLine(lines: string[], reported: string[] = []): string {
  return reportedLine(lines, reported) || (lines.includes("1.14") ? "1.14" : (lines.at(-1) ?? ""));
}

/** The newest offered line among the versions a cluster reported, or "" when none is offered. */
export function reportedLine(lines: string[], reported: string[]): string {
  const seen = reported.map((v) => /^v?(\d+\.\d+)\./.exec(v)?.[1]).filter((l): l is string => Boolean(l && lines.includes(l)));
  return seen.sort(byLine).at(-1) ?? "";
}

function byLine(a: string, b: string): number {
  const [am = 0, an = 0] = a.split(".").map(Number);
  const [bm = 0, bn = 0] = b.split(".").map(Number);
  return am - bm || an - bn;
}
