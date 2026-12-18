// Who leads a cluster's configuration, in the console's words, and the CI
// steps the move to Git gives. Pure functions: the screens hold the reads.

import type { ClusterLead } from "../api/gen/minosd.schemas";

/** How the lead is named in a line: "this hub", or the writer's source and where the move stands. */
export function leadLine(l: ClusterLead | undefined): string {
  if (!l || l.by === "hub") {
    return "this hub";
  }
  const src = l.source ?? "an external writer";
  if (l.state === "pending") {
    return `this hub, moving to ${src}`;
  }
  return l.writerLive === false ? `${src} · its token is gone` : src;
}

/** Whether a writer outside the hub leads now: the console's edits of the description are closed. */
export function ledElsewhere(l: ClusterLead | undefined): boolean {
  return l?.by === "external" && l.state === "active";
}

/**
 * The two CI steps: a plan on a pull request (exit 2 when there is a change)
 * and a push on a merge. The token is a file the CI writes from its secret;
 * the push replaces the hub's version whatever it is (--force) and replaces
 * an intent written apart at the first push (--replace-intent): the writer
 * leads, and until it does the hub compares what it sends.
 */
export function ciSteps(clusterId: string, hubUrl: string, dir: string): { plan: string[]; push: string[] } {
  const d = dir.replace(/\/+$/, "") || ".";
  const common = `--cluster-id ${clusterId} --hub-url ${hubUrl} --token-file "$MINOSD_TOKEN_FILE"`;
  return {
    plan: ["# on a pull request (exit 2: a change to make):", `minosctl describe plan -f ${d}/cluster.yaml ${common} --detailed-exitcode`],
    push: ["# on a merge to the main branch:", `minosctl describe push -f ${d}/cluster.yaml ${common} --force --replace-intent`],
  };
}
