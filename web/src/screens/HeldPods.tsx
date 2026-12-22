// The pods a disruption budget holds on the machines a paused upgrade waits
// on: one box each under its machine's row, so that the pause is read where
// the machine is, and one bar under the table that deletes the picked ones,
// of any of those machines, past their budgets when the machines are tried
// again (Continue alone is the page's). While the request still waits for
// them the same boxes and bar delete them at once, without the pause.

import { useState } from "react";

import type { DrainHold, MachinePinnedPods, PinnedPod, PodPick, UpgradePodDeletion } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { Dialog } from "../ui/Dialog";
import { Who } from "../ui/who";

/** What a budget allows, in words: its count, and what it keeps. */
export function allowed(h: DrainHold): { n: string; why: string } {
  if (h.budgets.length > 1) {
    return { n: "–", why: `${h.budgets.length} budgets select it: never evicted` };
  }
  const n = h.disruptionsAllowed === undefined ? "–" : String(h.disruptionsAllowed);
  if (h.currentHealthy === undefined || h.desiredHealthy === undefined) {
    return { n, why: h.always ? "always" : "" };
  }
  return { n, why: `${h.currentHealthy} healthy of ${h.desiredHealthy} kept${h.always ? " · always" : ""}` };
}

/**
 * The held pods of one machine; with picking, a box each. deletions: the picks of this machine; one
 * the agent may still act on is said in its pod's row, one it deleted keeps a row of its own.
 */
export function HeldPods(p: { machine: string; holds: DrainHold[]; deletions?: UpgradePodDeletion[]; picked?: ReadonlySet<string>; mayAct?: boolean; busy?: boolean; onFlip?(uid: string): void; showMachine?: boolean }) {
  const picking = p.picked !== undefined && p.onFlip !== undefined;
  const held = new Set(p.holds.map((h) => h.podUid));
  const gone = (p.deletions ?? []).filter((d) => d.deletedAt && !held.has(d.podUid));
  return (
    <table className="t pick" aria-label={`Pods a disruption budget holds on ${p.machine}`}>
      <thead>
        <tr>
          {picking && (
            <th className="w-pk">
              <span className="vh">Pick</span>
            </th>
          )}
          {p.showMachine && <th>Machine</th>}
          <th>Pod held</th>
          <th>Budget</th>
          <th>Allowed</th>
          <th>Made by</th>
        </tr>
      </thead>
      <tbody>
        {p.holds.map((h, i) => {
          const a = allowed(h);
          const id = `${h.namespace}/${h.pod}`;
          const on = p.picked?.has(h.podUid) ?? false;
          const asked = p.deletions?.find((d) => d.podUid === h.podUid && (d.waits || d.deletedAt));
          return (
            <tr key={h.podUid} className={on ? "pk" : undefined}>
              {picking && (
                <td>
                  {!asked && <input type="checkbox" aria-label={`Delete ${id}`} checked={on} disabled={!p.mayAct || p.busy} onChange={() => p.onFlip?.(h.podUid)} />}
                </td>
              )}
              {p.showMachine && <td>{i === 0 ? <b>{p.machine}</b> : ""}</td>}
              <td className="mono">{id}</td>
              <td className="mono">{h.budgets.join(", ")}</td>
              <td>
                {asked ? (
                  <DeletedBy d={asked} />
                ) : (
                  <>
                    {a.n}
                    {a.why && <span className="wy dim"> {a.why}</span>}
                  </>
                )}
              </td>
              <td>{h.controllerKind && h.controllerName ? `${h.controllerKind} ${h.controllerName}` : "–"}</td>
            </tr>
          );
        })}
        {gone.map((d) => (
          <tr key={d.podUid}>
            {picking && <td />}
            {p.showMachine && <td />}
            <td className="mono">
              {d.namespace}/{d.pod}
            </td>
            <td colSpan={3}>
              <DeletedBy d={d} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/** Who picked a pod and when, and whether the agent deleted it. */
function DeletedBy({ d }: { d: UpgradePodDeletion }) {
  const at = new Date(d.deletedAt ?? d.at).toISOString().slice(11, 16);
  return (
    <span className="dim">
      {d.deletedAt ? `Deleted ${at} UTC, picked` : `Picked ${at} UTC`} by <Who a={d.by} compact />
      {!d.deletedAt && ": deleted at the agent's next try"}
    </span>
  );
}

/** "one pod", "3 pods": counts in words where the hint reads as a sentence. */
function pods(n: number): string {
  return n === 1 ? "one pod" : `${n} pods`;
}

/** Controllers of Kubernetes itself; a pod made by any other kind is an operator's. */
const BUILT_IN = new Set(["Deployment", "ReplicaSet", "StatefulSet", "DaemonSet", "Job", "ReplicationController", "Node"]);

/** The operator's object that made the pod, as "Cluster pg"; "" for a controller of Kubernetes itself or none named. */
export function operatorOf(h: DrainHold): string {
  return h.controllerKind && h.controllerName && !BUILT_IN.has(h.controllerKind) ? `${h.controllerKind} ${h.controllerName}` : "";
}

/**
 * What a machine's holds ask of the owner, from the counts the agent sent: one line per budget (or
 * set of budgets), never "a second replica" where replicas would change nothing. paused: the hint
 * is read at the pause, where the pods may be picked below; else during the wait before it, where
 * they may be when the agent takes picks then (below).
 */
export function holdHints(holds: DrainHold[], paused: boolean, below = paused): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const h of holds) {
    const key = h.budgets.join(",");
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    const b = h.budgets.join(", ");
    const pick = below ? `pick ${h.pod} below` : `pick ${h.pod} at the pause`;
    // An operator keeps its own budget and moves its own pods (a database's switchover): a changed budget is put back, a picked pod is deleted under it.
    const op = operatorOf(h);
    const opWay = op ? `${op} made ${h.pod}: move it the operator's way, as a switchover, ${paused ? "then Continue" : "and the drain goes on"}; or ${pick}.` : "";
    if (h.budgets.length > 1) {
      out.push(`${h.budgets.length === 2 ? "Two" : h.budgets.length} budgets select ${h.namespace}/${h.pod} (${b}): Kubernetes refuses its eviction while more than one does. ${opWay || `Change them, or ${pick}.`}`);
      continue;
    }
    const counts = h.currentHealthy !== undefined && h.desiredHealthy !== undefined && h.expectedPods !== undefined;
    if (h.always) {
      const why = counts ? ` while its ${pods(h.expectedPods ?? 0)} ${h.expectedPods === 1 ? "runs" : "run"} (${h.desiredHealthy} kept healthy of ${h.expectedPods})` : "";
      out.push(`${b} allows no disruption${why}: no replica count changes that. ${opWay || (paused ? `Change the budget and Continue, or ${pick}.` : `Change the budget, or ${pick}.`)}`);
      continue;
    }
    if (counts && (h.currentHealthy ?? 0) <= (h.desiredHealthy ?? 0)) {
      out.push(
        `${b} keeps ${h.desiredHealthy} healthy and has ${h.currentHealthy}: it lets a pod go once ${(h.desiredHealthy ?? 0) + 1} are healthy. ` +
          (paused ? "Once they are, Continue." : "If pods of it wait elsewhere, the drain goes on by itself."),
      );
      continue;
    }
    out.push(`${b} allows ${h.disruptionsAllowed ?? 0} disruptions now: ${paused ? (op ? opWay.replace(/\.$/, "") : `change it and Continue, or ${pick}`) : "the agent asks again"}.`);
  }
  return out;
}

/** The hints of a machine's holds, under its table. */
export function HoldHints(p: { holds: DrainHold[]; paused: boolean; below?: boolean }) {
  const hints = holdHints(p.holds, p.paused, p.below);
  return (
    <>
      {hints.map((h) => (
        <p key={h} className="fhint">
          {h}
        </p>
      ))}
    </>
  );
}

/** "7 min 12 s", "45 s", "1 h 3 min": the time left before an instant. */
export function timeLeft(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) {
    return `${s} s`;
  }
  const m = Math.floor(s / 60);
  if (m < 60) {
    return s % 60 ? `${m} min ${s % 60} s` : `${m} min`;
  }
  return m % 60 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${Math.floor(m / 60)} h`;
}

/**
 * The wait for a machine's holds, while the request runs: when the agent stops waiting, by its
 * clock. givesBack: the run cordoned the node (cordonedByRun) and uncordons it then; else the node
 * is untouched or its cordon is not the run's. A bound a minute past says nothing: the agent's next
 * report is late.
 */
export function HeldWait(p: { until: string; now: number; givesBack: boolean }) {
  const t = Date.parse(p.until);
  if (Number.isNaN(t) || t < p.now - 60_000) {
    return null;
  }
  const back = p.givesBack ? " gives the node back," : "";
  const at = new Date(t).toISOString().slice(11, 16);
  return (
    <p className="fhint">
      {t > p.now ? `The agent asks again until ${at} UTC by its clock (in ${timeLeft(t - p.now)}).` : "The agent's wait is over."} If a budget still holds then, it
      {back} stops this machine and the upgrade pauses on it, unless another machine of its batch failed.
    </p>
  );
}

/** The pods a drain cannot move, per machine: their volume only their node can mount. */
export function PinnedPods(p: { machines: MachinePinnedPods[]; names: ReadonlyMap<string, string> }) {
  return (
    <table className="t" aria-label="Pods whose volume only their node can mount">
      <thead>
        <tr>
          <th>Machine</th>
          <th>Pod</th>
          <th>Claim</th>
          <th>Made by</th>
        </tr>
      </thead>
      <tbody>
        {p.machines.flatMap((m) =>
          m.pods.map((x, i) => (
            <tr key={x.podUid}>
              <td>{i === 0 ? <b>{(m.machineId && p.names.get(m.machineId)) || m.machine}</b> : ""}</td>
              <td className="mono">
                {x.namespace}/{x.pod}
              </td>
              <td className="mono">{x.claim}</td>
              <td>{x.controllerKind && x.controllerName ? `${x.controllerKind} ${x.controllerName}` : "–"}</td>
            </tr>
          )),
        )}
      </tbody>
    </table>
  );
}

/**
 * The pods the held drain of a machine evicted whose volume only its node can mount: made again, they
 * wait for the node, and the budget may count them. Continue cordons the node again and repeats it.
 */
export function WaitingPods(p: { pods: PinnedPod[] }) {
  const names = p.pods.map((x) => x.pod);
  return (
    <>
      <table className="t" aria-label="Evicted by this drain, waiting for this node">
        <thead>
          <tr>
            <th>Evicted by this drain, waiting for this node</th>
            <th>Claim</th>
            <th>Made by</th>
          </tr>
        </thead>
        <tbody>
          {p.pods.map((x) => (
            <tr key={x.podUid}>
              <td className="mono">
                {x.namespace}/{x.pod}
              </td>
              <td className="mono">{x.claim}</td>
              <td>{x.controllerKind && x.controllerName ? `${x.controllerKind} ${x.controllerName}` : "–"}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="fhint">
        <b>Continue repeats this:</b> the node is cordoned again and {names.length === 1 ? `${names[0]} is` : `${plural(names.length, "pod")} are`} evicted
        again, with a volume only this node mounts. Pick the held pods to delete, or stop, then upgrade this machine without a drain.
      </p>
    </>
  );
}

/** A pod picked, with the machine it is held on; installs: the machine is installed first, which takes minutes. */
export type HeldPick = PodPick & { machine: string; installs?: boolean };

/**
 * The bar that deletes the picked pods, of every held machine: at the pause it continues the
 * request too; waits: the request waits for them now, and goes on by itself.
 */
export function HeldDelete(p: { waits?: boolean; picks: HeldPick[]; mayAct: boolean; busy: boolean; onDelete(picks: PodPick[]): void }) {
  const [asking, setAsking] = useState(false);
  const pods = plural(p.picks.length, "pod");
  const on = [...new Set(p.picks.map((x) => x.machine))];
  const then = p.waits ? "now" : "and continue";
  const later = [...new Set(p.picks.filter((x) => x.installs).map((x) => x.machine))];
  return (
    <div className="heldbar">
      <p className="fhint">Or delete picked pods past their budgets{p.waits ? " now" : ""}: what they serve may be down until made again.</p>
      {p.mayAct && (
        <div className="acts">
          {p.picks.length > 0 && (
            <span>
              <b>{pods} picked</b> on {on.join(", ")}
            </span>
          )}
          <button type="button" className="btn danger" disabled={p.busy || p.picks.length === 0} onClick={() => setAsking(true)}>
            {p.picks.length ? `Delete ${pods} ${then}` : `Delete picked pods ${then}`}
          </button>
        </div>
      )}
      {asking && (
        <Dialog title={`Delete ${pods} past ${p.picks.length === 1 ? "its budget" : "their budgets"}${p.waits ? " now" : ""}?`} role="alertdialog" onClose={() => setAsking(false)}>
          <p>{p.waits ? "At the agent's next try:" : `When ${on.length === 1 ? "its machine is" : "their machines are"} tried again:`}</p>
          <ul className="mono">
            {p.picks.map((x) => (
              <li key={x.podUid}>
                {x.namespace}/{x.pod} <span className="dim">on {x.machine}</span>
              </li>
            ))}
          </ul>
          {later.length > 0 && (
            <p>
              On {later.join(", ")} the new version is installed and the node cordoned first: some minutes.
            </p>
          )}
          <p className="dim">
            Only these, each only on its machine, only {p.waits ? "while this drain waits" : "at this try"}; every other pod is evicted as before. The audit log records it under your name.
          </p>
          <div className="acts">
            <button type="button" className="btn" data-focus onClick={() => setAsking(false)}>
              Back
            </button>
            <button
              type="button"
              className="btn danger"
              disabled={p.busy || p.picks.length === 0}
              onClick={() => {
                setAsking(false);
                p.onDelete(p.picks.map(({ namespace, pod, podUid }) => ({ namespace, pod, podUid })));
              }}
            >
              Delete {pods} {then}
            </button>
          </div>
        </Dialog>
      )}
    </div>
  );
}
