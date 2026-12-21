import type { ReactNode } from "react";

import type { IntentLayer, IntentLayerMatch, Machine } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { keysText, labelsText, matchedWords } from "../lib/layers";

/** What a target reaches, for the Target column: all machines, a role, labels or one machine, and how many of the listed machines. */
export function targetCell(l: IntentLayer | undefined, machines: readonly Machine[], name: (id: string) => string): [ReactNode, string] {
  if (!l) {
    return ["All machines", plural(machines.length, "machine")];
  }
  const t = l.target as { kind: string; role?: string; labels?: Record<string, string>; machineId?: string };
  switch (t.kind) {
    case "role":
      return [<span className="tg">role={t.role}</span>, plural(machines.filter((m) => m.role === t.role).length, "machine")];
    case "labels":
      return [<span className="tg">{labelsText(t.labels ?? {})}</span>, "by node labels"];
    case "machine":
      return [<span className="tg">{name(t.machineId ?? "")}</span>, "1 machine"];
    case "match":
      return [<span className="tg">{keysText((l.target as { match: IntentLayerMatch }).match)}</span>, matchedWords(l.matched, name, (l.target as { role?: string }).role, (l.target as { match: IntentLayerMatch }).match)];
  }
  return [t.kind, ""];
}
