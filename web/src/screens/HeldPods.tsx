// The pods a disruption budget holds on the machines a paused upgrade waits
// on: one box each under its machine's row, so that the pause is read where
// the machine is, and one bar under the table that deletes the picked ones,
// of any of those machines, past their budgets when the machines are tried
// again (Continue alone is the page's).

import { useState } from "react";

import type { DrainHold, MachinePinnedPods, PinnedPod, PodPick } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { Dialog } from "../ui/Dialog";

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

/** The held pods of one machine; with picking, a box each. */
export function HeldPods(p: { machine: string; holds: DrainHold[]; picked?: ReadonlySet<string>; mayAct?: boolean; busy?: boolean; onFlip?(uid: string): void; showMachine?: boolean }) {
  const picking = p.picked !== undefined && p.onFlip !== undefined;
  return (
    <table className="t pick" aria-label={`Pods a disruption budget holds on ${p.machine}`}>
      <thead>
        <tr>
          {picking && (
            <th>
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
          return (
            <tr key={h.podUid} className={on ? "pk" : undefined}>
              {picking && (
                <td>
                  <input type="checkbox" aria-label={`Delete ${id}`} checked={on} disabled={!p.mayAct || p.busy} onChange={() => p.onFlip?.(h.podUid)} />
                </td>
              )}
              {p.showMachine && <td>{i === 0 ? <b>{p.machine}</b> : ""}</td>}
              <td className="mono">{id}</td>
              <td className="mono">{h.budgets.join(", ")}</td>
              <td>
                {a.n}
                {a.why && <span className="wy dim"> {a.why}</span>}
              </td>
              <td>{h.controllerKind && h.controllerName ? `${h.controllerKind} ${h.controllerName}` : "–"}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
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

/** A pod picked, with the machine it is held on. */
export type HeldPick = PodPick & { machine: string };

/** The bar that deletes the picked pods, of every held machine, and continues. */
export function HeldDelete(p: { picks: HeldPick[]; mayAct: boolean; busy: boolean; onDelete(picks: PodPick[]): void }) {
  const [asking, setAsking] = useState(false);
  const pods = plural(p.picks.length, "pod");
  const on = [...new Set(p.picks.map((x) => x.machine))];
  return (
    <div className="heldbar">
      <p className="fhint">Fix the cause (a second replica) and Continue, or delete picked pods past their budgets: what they serve may be down until made again.</p>
      {p.mayAct && (
        <div className="acts">
          {p.picks.length > 0 && (
            <span>
              <b>{pods} picked</b> on {on.join(", ")}
            </span>
          )}
          <button type="button" className="btn danger" disabled={p.busy || p.picks.length === 0} onClick={() => setAsking(true)}>
            {p.picks.length ? `Delete ${pods} and continue` : "Delete picked pods and continue"}
          </button>
        </div>
      )}
      {asking && (
        <Dialog title={`Delete ${pods} past ${p.picks.length === 1 ? "its budget" : "their budgets"}?`} role="alertdialog" onClose={() => setAsking(false)}>
          <p>When {on.length === 1 ? "its machine is" : "their machines are"} tried again:</p>
          <ul className="mono">
            {p.picks.map((x) => (
              <li key={x.podUid}>
                {x.namespace}/{x.pod} <span className="dim">on {x.machine}</span>
              </li>
            ))}
          </ul>
          <p className="dim">Only these, each only on its machine, only at this try; every other pod is evicted as before. The audit log records it under your name.</p>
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
              Delete {pods} and continue
            </button>
          </div>
        </Dialog>
      )}
    </div>
  );
}
