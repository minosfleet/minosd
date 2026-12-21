// The plan of an apply grouped by effect (3A), inside the Apply
// confirmation of the patches form: which machines restart a service,
// which keep a change that acts later, which change in place, and which
// are passed over, from the agent's comparisons of the version and the
// hub's warnings of each path on the machine's Talos line. Of the
// settings form, also the paths that go back to Talos's default: what a
// deleted line means (ADR 0212).

import type { ApplyWarningsLine, IntentReport } from "../api/gen/minosd.schemas";
import { EFFECT_WORDS, EFFECTS, effectDetail, planByEffect, type Effect, type MachinePlan } from "../lib/planEffect";
import { plural } from "../lib/format";

/** The most changed paths named beside a machine. */
const NAMED = 3;

/** A path that only the machine holds and no setting names, with a Talos default: the apply puts that default back. */
interface BackToDefault {
  document: string;
  path: string;
  machines: number;
}

/** The paths that go back to Talos's default, from the comparisons of the version, the most machines first. */
export function backToDefault(reports: readonly IntentReport[], version: number): BackToDefault[] {
  const by = new Map<string, BackToDefault>();
  for (const r of reports) {
    if (r.comparison !== "current" || r.intentVersion !== version) {
      continue;
    }
    for (const p of r.paths) {
      if (p.state !== "extra" || !p.talosDefault) {
        continue;
      }
      const k = `${p.document}\u0000${p.path}`;
      const was = by.get(k);
      by.set(k, { document: p.document, path: p.path, machines: (was?.machines ?? 0) + 1 });
    }
  }
  return [...by.values()].sort((a, b) => b.machines - a.machines || a.path.localeCompare(b.path));
}

function summary(plans: readonly MachinePlan[]): string {
  const n = (e: Effect) => plans.filter((p) => p.effect === e).length;
  const change = n("restarts") + n("later") + n("inPlace");
  return [
    `${plural(change, "machine")} ${change === 1 ? "changes" : "change"}`,
    n("restarts") ? `${n("restarts")} ${n("restarts") === 1 ? "restarts a service" : "restart a service"}` : "",
    n("none") ? `${n("none")} passed over` : "",
    n("notCompared") ? `${n("notCompared")} not compared` : "",
    n("invalid") ? `${n("invalid")} cannot take it` : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

export function PlanByEffect({ reports, lines, version, only }: { reports: readonly IntentReport[] | undefined; lines: readonly ApplyWarningsLine[] | undefined; version: number; only?: readonly string[] }) {
  if (!reports) {
    return null;
  }
  const mine = reports.filter((r) => !only || only.includes(r.machineId));
  const plans = planByEffect(mine, lines, version);
  if (!plans.length) {
    return null;
  }
  const back = backToDefault(mine, version);
  return (
    <section className="pv" aria-label="What the apply does, by effect">
      <h3>What the apply does</h3>
      <p className="fhint">{summary(plans)}. From the agent&apos;s comparison of version {version} on each machine; minosd never reboots a machine.</p>
      {back.length > 0 && (
        <p className="note" aria-label="Back to Talos's default">
          Goes back to Talos&apos;s default:{" "}
          <span className="mono">
            {back
              .slice(0, NAMED)
              .map((b) => `${b.document === "v1alpha1" ? "" : `${b.document}: `}${b.path} on ${plural(b.machines, "machine")}`)
              .join(", ")}
          </span>
          {back.length > NAMED && ` and ${plural(back.length - NAMED, "more path")}`}. No setting names {back.length === 1 ? "it" : "them"} any more: this is what deleting a line means.
        </p>
      )}
      {EFFECTS.map((e) => {
        const of = plans.filter((p) => p.effect === e);
        if (!of.length) {
          return null;
        }
        return (
          <div key={e} className="pv-group" role="group" aria-label={EFFECT_WORDS[e]}>
            <h4>
              {EFFECT_WORDS[e]} <span className="dim">{plural(of.length, "machine")}</span>
            </h4>
            <ul className="plan">
              {of.map((p) => {
                const detail = effectDetail(p);
                const other = p.warnings.filter((w) => !/^(restarts|next)/.test(w));
                return (
                  <li key={p.machineId}>
                    <b>{p.hostname}</b>
                    {detail && <span> · {detail}</span>}
                    {p.changes.length > 0 && (
                      <span className="mono dim">
                        {" "}
                        {p.changes.slice(0, NAMED).join(", ")}
                        {p.changes.length > NAMED && ` and ${p.changes.length - NAMED} more`}
                      </span>
                    )}
                    {other.map((w) => (
                      <code key={w}> {w}</code>
                    ))}
                  </li>
                );
              })}
            </ul>
          </div>
        );
      })}
    </section>
  );
}
