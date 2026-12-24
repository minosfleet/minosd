// Who leads a cluster's configuration, in the console's words, and the CI
// steps the move to Git gives. Pure functions: the screens hold the reads.

import type { ClusterLead } from "../api/gen/minosd.schemas";

/** The first minosctl whose configuration commands are under `config`. */
export const CONFIG_SINCE = "minosctl 0.2.0-alpha.23 or later";

/** How the lead is named in a line: "minosd", or the writer's source and where the move stands. */
export function leadLine(l: ClusterLead | undefined): string {
  if (!l || l.by === "hub") {
    return "minosd";
  }
  const src = l.source ?? "Git";
  if (l.state === "pending") {
    return `minosd, switching to ${src}`;
  }
  return l.writerLive === false ? `${src} · token expired or deleted` : src;
}

/** Whether a writer outside the hub leads now: the console's edits of the description are closed. */
export function ledElsewhere(l: ClusterLead | undefined): boolean {
  return l?.by === "external" && l.state === "active";
}

/**
 * The two CI steps: a plan on a pull request (exit 2 when there is a change)
 * and a push on a merge. The token is a file the CI writes from its secret;
 * the push replaces the hub's version whatever it is (--force) and replaces
 * an intent written apart at the first push (--replace-config): the writer
 * leads, and until it does the hub compares what it sends.
 */
export function ciSteps(clusterId: string, hubUrl: string, dir: string): { plan: string[]; push: string[] } {
  const d = dir.replace(/\/+$/, "") || ".";
  const common = `--cluster-id ${clusterId} --hub-url ${hubUrl} --token-file "$MINOSD_TOKEN_FILE"`;
  return {
    plan: [`# on a pull request, with ${CONFIG_SINCE} (exit 2: a change to make):`, `minosctl config plan -f ${d}/cluster.yaml ${common} --detailed-exitcode`],
    push: ["# on a merge to the main branch:", `minosctl config push -f ${d}/cluster.yaml ${common} --force --replace-config`],
  };
}
