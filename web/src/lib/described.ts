// What a cluster's description asks for beside what its machines run.

import { versionOrder } from "./components";
import { count } from "./format";

/** "v1.14.7 on 3, v1.14.5 on 1": the versions the machines run, most first. */
export function running(versions: readonly (string | undefined)[]): string {
  const by = new Map<string, number>();
  for (const v of versions) {
    if (v) {
      by.set(v, (by.get(v) ?? 0) + 1);
    }
  }
  if (!by.size) {
    return "not reported";
  }
  return [...by]
    .sort((a, b) => b[1] - a[1] || b[0].localeCompare(a[0]))
    .map(([v, n]) => `${v} on ${count(n)}`)
    .join(", ");
}

/**
 * The upgrade a description asks for, when a machine runs older than its
 * version: a push starts none, so it waits for a person (the wizard at
 * its version step, that version picked).
 */
export function upgradeWaiting(declared: string, runs: readonly (string | undefined)[]): boolean {
  return runs.some((v) => v !== undefined && versionOrder(v, declared) < 0);
}
