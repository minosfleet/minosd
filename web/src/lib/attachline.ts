// The attach line of the add panel: one command with the link inside, and
// the six steps the run reports on the link. Nothing here makes a request.

import type { AgentsAttach, AttachLink, AttachProgress, Cluster, FetchTrust } from "../api/gen/minosd.schemas";
import { shellQuote } from "./attachcmds";
import { safeUrl } from "./attachlink";

const PIN = /^sha256\/\/[A-Za-z0-9+/]{43}=$/;
/** A version the project releases: its attach.sh is a file of that release. */
const RELEASE = /^v\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?$/;
/** Where the releases' files are: text of a command for a terminal, which the page never loads. */
// eslint-disable-next-line no-restricted-syntax -- an address the person's shell fetches, not the page
export const RELEASES = "https://github.com/minosfleet/minosd/releases/download";

/**
 * The line, as it is copied: [] when the link cannot be carried or the hub
 * can be reached only with a CA file (the script trusts this machine's
 * authorities or a pin). The script comes from the hub's release on GitHub;
 * a hub whose version is no release serves its own copy, which says that
 * it compares minosctl with the hub only.
 */
export function attachLine(p: { url: string; trust: FetchTrust; version?: string }): { lines: string[]; fromHub: boolean } {
  const pin = p.trust.pin && PIN.test(p.trust.pin) ? p.trust.pin : "";
  if (!safeUrl(p.url) || (!p.trust.publiclyTrusted && !pin)) {
    return { lines: [], fromHub: false };
  }
  const fromHub = !(p.version && RELEASE.test(p.version));
  const origin = new URL(p.url).origin;
  const fetch = fromHub ? `curl -fsSL${pin && !p.trust.publiclyTrusted ? ` --pinnedpubkey ${shellQuote(pin)} -k` : ""} ${origin}/attach.sh` : `curl -fsSL ${RELEASES}/${p.version}/attach.sh`;
  const lines = [`sh -c "$(${fetch})" \\`, `  attach ${shellQuote(p.url)}${pin && !p.trust.publiclyTrusted ? ` --pin ${shellQuote(pin)}` : ""}`];
  return { lines, fromHub };
}

const SUM = /^[0-9a-f]{64}$/;

/**
 * The line for a machine that reaches only the hub's agents' address: the
 * link on that address, trusted by the SHA-256 of the link CA it serves,
 * which the script compares before it fetches anything else. The script
 * comes from the hub's release; `offline` is the form for a machine that
 * reaches nothing else either: the line reads the link CA, compares its sum
 * and fetches the hub's own script trusting that CA alone. [] when the
 * link cannot be carried.
 */
export function agentsLine(p: { via: AgentsAttach; version?: string }): { lines: string[]; offline: string[]; fromHub: boolean } {
  if (!safeUrl(p.via.secretUrl) || !SUM.test(p.via.caSha256)) {
    return { lines: [], offline: [], fromHub: false };
  }
  const origin = new URL(p.via.secretUrl).origin;
  const sum = p.via.caSha256;
  const attach = `  attach ${shellQuote(p.via.secretUrl)} --ca-sha256 ${sum}`;
  const offline = [
    `ca=$(mktemp) && curl -fsSk -o "$ca" ${origin}/link-ca.pem && \\`,
    `  [ "$( (sha256sum "$ca" 2>/dev/null || shasum -a 256 "$ca") | cut -c1-64)" = ${sum} ] && \\`,
    `  sh -c "$(curl -fsSL --cacert "$ca" ${origin}/attach.sh)" \\`,
    attach,
  ];
  const fromHub = !(p.version && RELEASE.test(p.version));
  if (fromHub) {
    return { lines: offline, offline: [], fromHub };
  }
  return { lines: [`sh -c "$(curl -fsSL ${RELEASES}/${p.version}/attach.sh)" \\`, attach], offline, fromHub };
}

/** One of the six steps of the panel. */
export interface LineStep {
  title: string;
  done: boolean;
  at?: string;
}

function reported(link: Pick<AttachLink, "progress"> | undefined, step: AttachProgress["step"]): AttachProgress | undefined {
  return link?.progress?.find((p) => p.step === step);
}

/**
 * The six steps, from what the run reported on its link and what the hub
 * sees of the cluster. A link fetched without a claim (by flags) ticks what
 * the hub can see.
 */
export function lineSteps(p: { link: Pick<AttachLink, "state" | "claimedAt" | "claimedBy" | "progress" | "usedAt"> | undefined; cluster: Pick<Cluster, "attachment" | "observed"> | undefined }): LineStep[] {
  const l = p.link;
  const st = p.cluster?.attachment.state;
  const joined = st === "connected" || st === "stale";
  const used = l?.state === "used";
  const checked = reported(l, "clusterChecked");
  const asked = reported(l, "awaitingYes");
  const talos = reported(l, "talosAccessOn");
  const applied = reported(l, "manifestApplied");
  const mode = reported(l, "modeSet");
  const host = l?.claimedBy?.host;
  const machines = checked?.machines;
  return [
    { title: host ? `Link claimed by a run on ${host}` : "Link claimed by a run", done: Boolean(l?.claimedAt) || used || joined, at: l?.claimedAt },
    {
      title: checked ? `Cluster checked${machines ? `: ${machines} machine${machines === 1 ? "" : "s"}` : ""}${checked.talosVersion ? `, Talos ${checked.talosVersion.replace(/^v/, "")}` : ""}` : "Cluster checked",
      done: Boolean(checked) || used || joined,
      at: checked?.at,
    },
    { title: asked && !used ? "Waiting for your yes in the terminal" : "Your yes in the terminal", done: used || Boolean(talos) || joined, at: l?.usedAt },
    // Without the run's word, Talos access is seen once the agent reports what it read through it.
    { title: "Talos access switched on", done: Boolean(talos || applied) || (joined && (p.cluster?.observed?.talosVersions.length ?? 0) > 0), at: talos?.at },
    { title: "Agent connected", done: joined },
    { title: mode?.mode ? `Mode: ${mode.mode}` : "Mode, as chosen there", done: Boolean(mode) || (joined && !l?.claimedAt), at: mode?.at },
  ];
}

/** The run said it stopped before it attached. */
export function runStopped(link: Pick<AttachLink, "progress"> | undefined): boolean {
  return Boolean(reported(link, "stopped")) && !reported(link, "modeSet");
}
