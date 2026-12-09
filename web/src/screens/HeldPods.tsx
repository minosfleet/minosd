// The pods a disruption budget holds on the machine a paused upgrade waits
// before: one box each, and the way to delete the picked ones past their
// budgets when the machine is tried again. Under the machine's row, so that
// the pause is read where the machine is.

import { useState } from "react";

import type { DrainHold, PodPick } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { Dialog } from "../ui/Dialog";

/** What a budget allows, in words: its count, and what it keeps. */
function allowed(h: DrainHold): { n: string; why: string } {
  if (h.budgets.length > 1) {
    return { n: "–", why: `${h.budgets.length} budgets select it: never evicted` };
  }
  const n = h.disruptionsAllowed === undefined ? "–" : String(h.disruptionsAllowed);
  if (h.currentHealthy === undefined || h.desiredHealthy === undefined) {
    return { n, why: "" };
  }
  return { n, why: `${h.currentHealthy} healthy of ${h.desiredHealthy} kept` };
}

export function HeldPods(p: { machine: string; holds: DrainHold[]; mayAct: boolean; busy: boolean; onContinue(picks: PodPick[]): void }) {
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [asking, setAsking] = useState(false);
  // A pod no longer held (the agent read again) is no longer picked.
  const picks = p.holds.filter((h) => picked.has(h.podUid)).map((h) => ({ namespace: h.namespace, pod: h.pod, podUid: h.podUid }));
  const flip = (uid: string) =>
    setPicked((s) => {
      const n = new Set(s);
      if (!n.delete(uid)) {
        n.add(uid);
      }
      return n;
    });
  const pods = plural(picks.length, "pod");
  return (
    <div className="held">
      <table className="t pick" aria-label={`Pods a disruption budget holds on ${p.machine}`}>
        <thead>
          <tr>
            <th>
              <span className="vh">Pick</span>
            </th>
            <th>Pod held</th>
            <th>Budget</th>
            <th>Allowed</th>
            <th>Made by</th>
          </tr>
        </thead>
        <tbody>
          {p.holds.map((h) => {
            const a = allowed(h);
            const id = `${h.namespace}/${h.pod}`;
            return (
              <tr key={h.podUid} className={picked.has(h.podUid) ? "pk" : undefined}>
                <td>
                  <input type="checkbox" aria-label={`Delete ${id}`} checked={picked.has(h.podUid)} disabled={!p.mayAct || p.busy} onChange={() => flip(h.podUid)} />
                </td>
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
      <p className="fhint">Fix the cause (a second replica) and Continue, or delete picked pods past their budgets: what they serve may be down until made again.</p>
      {p.mayAct && (
        <div className="acts">
          <button type="button" className={picks.length ? "btn" : "btn primary"} disabled={p.busy} onClick={() => p.onContinue([])}>
            Continue: try this machine again
          </button>
          <button type="button" className="btn danger" disabled={p.busy || picks.length === 0} onClick={() => setAsking(true)}>
            {picks.length ? `Delete ${pods} and continue` : "Delete picked pods and continue"}
          </button>
        </div>
      )}
      {asking && (
        <Dialog title={`Delete ${pods} past ${picks.length === 1 ? "its budget" : "their budgets"}?`} role="alertdialog" onClose={() => setAsking(false)}>
          <p>On {p.machine}, when its drain runs again:</p>
          <ul className="mono">
            {picks.map((x) => (
              <li key={x.podUid}>
                {x.namespace}/{x.pod}
              </li>
            ))}
          </ul>
          <p className="dim">Only these, only on this machine, only in this request; every other pod is evicted as before. The audit log records it under your name.</p>
          <div className="acts">
            <button type="button" className="btn" data-focus onClick={() => setAsking(false)}>
              Back
            </button>
            <button
              type="button"
              className="btn danger"
              disabled={p.busy}
              onClick={() => {
                setAsking(false);
                p.onContinue(picks);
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
