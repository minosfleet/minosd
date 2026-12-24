// The cells of a cluster's row, shared by the clusters list and the fleet
// overview: one state as an icon and a word with what it rests on beneath,
// the agent's mode as a boxed word, ready of all machines with control
// planes and workers beneath, the labels as chips, and the tint of a row
// whose cluster has a problem. Styles in src/styles/fleet.css.

import { useQuery } from "@tanstack/react-query";
import { useCallback, type ReactNode } from "react";
import { Link } from "react-router";

import { getGetAgentImagesQueryOptions, getGetHubQueryOptions } from "../api/gen/minosd";
import type { Cluster, RequestedUpgrade } from "../api/gen/minosd.schemas";
import { agentBehind } from "../lib/agentupdate";
import { healthTone, healthWord, lastKnown, modeWord, viewState } from "../lib/tone";
import { ago, count } from "../lib/format";
import { fromWhere, requestedOf, syncOf, upgradeName } from "../lib/sync";
import { Known, KnownStatus } from "./bits";
import { StateBadge } from "./page";

const agentWords: Record<string, [string, string]> = {
  pending: ["off", "Waiting for agent"],
  stale: ["warn", "Agent not responding"],
  disconnected: ["crit", "Agent disconnected"],
  detached: ["off", "Detached"],
};

/** The one state of a cluster: its agent's when the agent is not connected, otherwise its health. */
export function clusterState(c: Cluster): { tone: string; word: string } {
  if (viewState(c.attachment) === "cannotRead") {
    return { tone: "crit", word: "Agent error" };
  }
  const a = agentWords[c.attachment.state];
  if (a) {
    return { tone: a[0], word: a[1] };
  }
  const h = c.observed?.health ?? "unknown";
  return { tone: healthTone(h), word: h[0]?.toUpperCase() + h.slice(1) };
}

/** The tint of a row: red for a failure, amber for what needs attention. */
export function clusterTint(c: Cluster): string | undefined {
  const t = clusterState(c).tone;
  return t === "crit" ? "hl-err" : t === "warn" ? "hl" : undefined;
}

/** How old what the agent of c reported is, when c is not connected and something was reported. */
export function knownOf(c: Cluster, now: number): string | undefined {
  return c.observed ? lastKnown(viewState(c.attachment), c.attachment.lastSeenAt, now) : undefined;
}

export function StateCell({ c, now }: { c: Cluster; now: number }) {
  const s = clusterState(c);
  const o = c.observed;
  const known = knownOf(c, now);
  let note: ReactNode;
  const failure = viewState(c.attachment) === "cannotRead" ? c.attachment.readFailure : undefined;
  if (c.attachment.state === "pending") {
    note = <>created {ago(c.createdAt, now)} ago</>;
  } else if (failure) {
    note = (
      <>
        {c.attachment.state === "stale" ? "not responding · " : ""}for {ago(failure.since, now)}{c.attachment.lastSeenAt && <> · last updated {ago(c.attachment.lastSeenAt, now)} ago</>}
      </>
    );
  } else if (known && o) {
    // The health the agent last reported, grey, with "last known" shown: never a current state.
    note = <KnownStatus tone={healthTone(o.health)} word={healthWord(o.health)} known={known} full />;
  } else if (o && o.machines.total > o.machines.ready) {
    note = <>{count(o.machines.total - o.machines.ready)} not ready</>;
  } else if (o && o.talosVersions.length > 1) {
    note = <>mixed Talos versions</>;
  } else if (o && kubernetesVersions(o).length > 1) {
    note = <>mixed Kubernetes versions</>;
  } else {
    // Beneath the state, as a cluster can be healthy and out of sync.
    const sync = syncOf(c);
    note = sync && (
      <Link className={sync.kind === "changed" ? "wl" : undefined} to={sync.to} title={sync.words}>
        {sync.words}
      </Link>
    );
  }
  return (
    <span className="c2">
      <StateBadge tone={s.tone} word={s.word} />
      <small>{note}</small>
    </span>
  );
}

/** What a list says of a cluster's agent the hub has a newer release for: "" where none, and until the hub's own is read. */
export function useAgentBehind(): (c: Cluster) => string {
  const images = useQuery(getGetAgentImagesQueryOptions()).data;
  const version = useQuery({ ...getGetHubQueryOptions(), staleTime: Infinity, retry: false }).data?.version;
  return useCallback((c: Cluster) => agentBehind(c.attachment, images, version), [images, version]);
}

/** The agent's mode; behind: beneath it the way to the agent's update, with the two versions as its hint. */
export function ModeBox({ c, behind }: { c: Cluster; behind: string }) {
  if (c.attachment.state === "pending") {
    return <span className="dim">—</span>;
  }
  const m = c.attachment.mode;
  const box = <span className={m === "manage" ? "mode m" : "mode"}>{modeWord(m)}</span>;
  return behind ? (
    <span className="c2 upd">
      {box}
      <Link to={`/clusters/${c.id}/attachment`} title={behind} aria-label={`update agent of ${c.name}`}>
        Update agent
      </Link>
    </span>
  ) : (
    box
  );
}

export function ReadyCell({ c, now }: { c: Cluster; now: number }) {
  const o = c.observed;
  if (!o) {
    return <span className="dim">—</span>;
  }
  const known = knownOf(c, now);
  const short = !known && o.machines.ready < o.machines.total;
  return (
    <Known known={known} className="c2">
      <span className={short ? "bad" : undefined}>
        {count(o.machines.ready)} / {count(o.machines.total)}
      </span>
      <small>
        {o.machines.controlPlane} + {o.machines.worker}
      </small>
    </Known>
  );
}

/** A version of the list, with the one the description asks for beneath. */
function Requested({ c, kind, children }: { c: Cluster; kind: RequestedUpgrade["kind"]; children: ReactNode }) {
  const u = requestedOf(c, kind);
  return u && viewState(c.attachment) === "connected" ? (
    <span className="c2">
      {children}
      <small>
        <Link to={`/clusters/${c.id}/upgrades`} title={`${upgradeName(kind)} ${u.toVersion} requested${fromWhere(c)}`}>
          {u.toVersion} requested
        </Link>
      </small>
    </span>
  ) : (
    children
  );
}

export function TalosCell({ c, now }: { c: Cluster; now: number }) {
  const v = c.observed?.talosVersions ?? [];
  if (!v.length) {
    return <span className="dim">—</span>;
  }
  const k = knownOf(c, now);
  return (
    <Requested c={c} kind="talos">
      <span className={k ? "mono dim" : "mono"} title={k ? `${v.join(", ")}, ${k}` : v.join(", ")} data-last-known={k ? "" : undefined}>
        {v.join(", ")}
      </span>
    </Requested>
  );
}

// kubernetesVersions are every API server's and kubelet's version, or the
// one version a hub that does not list them reports.
export function kubernetesVersions(o: NonNullable<Cluster["observed"]>): string[] {
  if (o.kubernetesVersions?.length) {
    return o.kubernetesVersions;
  }
  return o.kubernetesVersion ? [o.kubernetesVersion] : [];
}

export function KubernetesCell({ c, now }: { c: Cluster; now: number }) {
  const v = c.observed ? kubernetesVersions(c.observed) : [];
  if (!v.length) {
    return <span className="dim">—</span>;
  }
  const k = knownOf(c, now);
  return (
    <Requested c={c} kind="kubernetes">
      <span className={k ? "mono dim" : "mono"} title={k ? `${v.join(", ")}, ${k}` : v.join(", ")} data-last-known={k ? "" : undefined}>
        {v.join(", ")}
      </span>
    </Requested>
  );
}

export function Reported({ c, now }: { c: Cluster; now: number }) {
  const at = c.attachment.lastSeenAt;
  if (!at) {
    return <span className="dim">never</span>;
  }
  const late = c.attachment.state === "stale" || c.attachment.state === "disconnected";
  return <span className={late ? "late" : undefined}>{ago(at, now)} ago</span>;
}

export function LabelChips({ labels }: { labels: Record<string, string> | undefined }) {
  const all = Object.entries(labels ?? {}).map(([k, v]) => `${k}=${v}`);
  return (
    <span className="lchips" title={all.join(" ") || undefined}>
      {all.map((l) => (
        <span key={l} className="lchip">
          {l}
        </span>
      ))}
    </span>
  );
}
