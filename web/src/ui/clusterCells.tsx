// The cells of a cluster's row, shared by the clusters list and the fleet
// overview: one state as an icon and a word with what it rests on beneath,
// the agent's mode as a boxed word, ready of all machines with control
// planes and workers beneath, the labels as chips, and the tint of a row
// whose cluster has a problem. Styles in src/styles/fleet.css.

import type { Cluster } from "../api/gen/minosd.schemas";
import { healthTone, lastKnown, viewState } from "../lib/tone";
import { ago, count } from "../lib/format";
import { Known, KnownStatus } from "./bits";
import { StateBadge } from "./page";

const agentWords: Record<string, [string, string]> = {
  pending: ["off", "Waiting for an agent"],
  stale: ["warn", "Agent silent"],
  disconnected: ["crit", "Agent offline"],
  detached: ["off", "Detached"],
};

/** The one state of a cluster: its agent's when the agent is not connected, otherwise its health. */
export function clusterState(c: Cluster): { tone: string; word: string } {
  if (viewState(c.attachment) === "cannotRead") {
    return { tone: "crit", word: "Cannot read" };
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
  let note = null;
  const failure = viewState(c.attachment) === "cannotRead" ? c.attachment.readFailure : undefined;
  if (c.attachment.state === "pending") {
    note = <>added {ago(c.createdAt, now)} ago</>;
  } else if (failure) {
    note = (
      <>
        {c.attachment.state === "stale" ? "agent silent" : "agent connected"} · since {ago(failure.since, now)} ago{c.attachment.lastSeenAt && <> · last view {ago(c.attachment.lastSeenAt, now)} ago</>}
      </>
    );
  } else if (known && o) {
    // The health the agent last reported, grey, with "last known" shown: never a current state.
    note = <KnownStatus tone={healthTone(o.health)} word={o.health} known={known} full />;
  } else if (o && o.machines.total > o.machines.ready) {
    note = <>{count(o.machines.total - o.machines.ready)} not ready</>;
  } else if (o && o.talosVersions.length > 1) {
    note = <>mixed Talos versions</>;
  } else if (o && kubernetesVersions(o).length > 1) {
    note = <>mixed Kubernetes versions</>;
  }
  return (
    <span className="c2">
      <StateBadge tone={s.tone} word={s.word} />
      <small>{note}</small>
    </span>
  );
}

export function ModeBox({ c }: { c: Cluster }) {
  if (c.attachment.state === "pending") {
    return <span className="dim">—</span>;
  }
  const m = c.attachment.mode;
  return <span className={m === "manage" ? "mode m" : "mode"}>{m === "manage" ? "Manage" : "Observe"}</span>;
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

export function TalosCell({ c, now }: { c: Cluster; now: number }) {
  const v = c.observed?.talosVersions ?? [];
  if (!v.length) {
    return <span className="dim">—</span>;
  }
  const k = knownOf(c, now);
  return (
    <span className={k ? "mono dim" : "mono"} title={k ? `${v.join(", ")}, ${k}` : v.join(", ")} data-last-known={k ? "" : undefined}>
      {v.join(", ")}
    </span>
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
    <span className={k ? "mono dim" : "mono"} title={k ? `${v.join(", ")}, ${k}` : v.join(", ")} data-last-known={k ? "" : undefined}>
      {v.join(", ")}
    </span>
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
