// The cluster's management, as one slider: the agent's mode (which only
// the owner sets, in the cluster) and the hub's setting `apply` together.
// Management on is the agent in the manage mode and `apply` at onRequest;
// off is the agent observing. The hub cannot move the agent: the slider
// opens a panel with the owner's minosctl command, and follows the mode the
// agent reports.

import type { AgentMode, ApplySetting } from "../api/gen/minosd.schemas";
import { shellQuote } from "./attachcmds";

/** Where the slider stands: off, on, on with applying paused, or half way while a switch is waited for. */
export type Slider = "off" | "on" | "paused" | "switching";

/**
 * The slider from what the cluster says. `towards` is the mode a switch
 * opened in the panel is waiting for; once the agent reports it, and on the
 * way on once `apply` is onRequest, the switch is over. An agent that
 * observes is off whatever `apply` says: the hub gives it nothing.
 */
export function slider(mode: AgentMode, apply: ApplySetting | undefined, towards?: AgentMode): Slider {
  const on = mode === "manage";
  const applying = (apply ?? "report") === "onRequest";
  if (towards === "manage" && !(on && applying)) {
    return "switching";
  }
  if (towards === "observe" && on) {
    return "switching";
  }
  if (!on) {
    return "off";
  }
  return applying ? "on" : "paused";
}

/** The slider in words. */
export function sliderWords(s: Slider): string {
  switch (s) {
    case "on":
      return "on · applies on request";
    case "paused":
      return "on · applying paused";
    case "switching":
      return "switching…";
    default:
      return "off · observe";
  }
}

/** What the owner's command needs: the cluster's kubeconfig file and its context, typed in the panel. */
export interface Where {
  kubeconfig: string;
  context: string;
}

const PLAIN = /^[A-Za-z0-9@._:/+=-]+$/;
export const CONTEXT = /^[A-Za-z0-9@._:/-]{1,253}$/;
/** An image the hub names goes into the command only in the shape of a pinned one: nothing a shell would read. */
const IMAGE = /^[a-z0-9][a-z0-9._:/-]*@sha256:[a-f0-9]{64}$/;

/** A kubeconfig path for the shell: as typed when plain, quoted otherwise; a leading ~/ is kept outside the quotes. */
export function pathArg(p: string): string {
  const s = p.trim();
  if (!s) {
    return "KUBECONFIG_FILE";
  }
  if (s.startsWith("~/")) {
    const rest = s.slice(2);
    return rest === "" || PLAIN.test(rest) ? s : `~/${shellQuote(rest)}`;
  }
  return PLAIN.test(s) ? s : shellQuote(s);
}

/**
 * The owner's command that switches the agent: the one place its text is
 * written. minosctl changes the cluster with the owner's own kubeconfig, on
 * the context named; the hub is not asked. The agent's image of the new
 * mode is the one the hub was given (GET /agent-images); a hub given none
 * leaves a placeholder that minosctl refuses until a pinned image is
 * written there.
 */
export function manageCommand(on: boolean, clusterId: string, w: Where, image?: string, offImage?: string): string {
  const ctx = w.context.trim();
  const img = image && IMAGE.test(image) ? image : "IMAGE@sha256:DIGEST";
  // On, the observe image too: minosctl then writes manage-off.yaml, the way back with kubectl alone.
  const off = on && offImage && IMAGE.test(offImage) ? ` --agent-image ${offImage}` : "";
  return `minosctl manage ${on ? "on" : "off"} --cluster-id ${clusterId} --kubeconfig ${pathArg(w.kubeconfig)} --kube-context ${CONTEXT.test(ctx) ? ctx : "KUBE_CONTEXT"} ${imageFlag(on)} ${img}${off}`;
}

/** The flag of minosctl manage that names the agent's image of the new mode. */
export function imageFlag(on: boolean): string {
  return on ? "--agent-manage-image" : "--agent-image";
}

// The kube context and the kubeconfig file are kept under the keys the other commands of a cluster use too.
const contextKey = (clusterId: string) => `minosd.kubeContext.${clusterId}`;
const fileKey = (clusterId: string) => `minosd.kubeconfig.${clusterId}`;

function read(key: string): string {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

function write(key: string, v: string): void {
  try {
    localStorage.setItem(key, v);
  } catch {
    // Storage may be blocked; the fields then last while the panel is open.
  }
}

/** The kubeconfig and context last typed for a cluster in this browser; the context defaults to admin@<name>. */
export function loadWhere(clusterId: string, clusterName: string): Where {
  return { kubeconfig: read(fileKey(clusterId)), context: read(contextKey(clusterId)) || `admin@${clusterName}` };
}

export function saveWhere(clusterId: string, w: Where): void {
  write(fileKey(clusterId), w.kubeconfig);
  write(contextKey(clusterId), w.context);
}

/** Whether the caller may switch the cluster's management: an operator or an admin of it. The hub decides; this only shapes the screen. */
export function operates(me: { grants?: { role: string; scope: string; clusterIds: string[] }[] } | undefined, clusterId: string): boolean {
  return Boolean(me?.grants?.some((g) => (g.role === "operator" || g.role === "admin") && (g.scope === "fleet" || g.clusterIds.includes(clusterId))));
}
