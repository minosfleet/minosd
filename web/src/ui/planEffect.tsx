// The plan of an apply grouped by effect (3A), inside the Apply
// confirmation of the patches form: which machines restart a service,
// which keep a change that acts later, which change in place, and which
// are passed over, from the agent's comparisons of the version and the
// hub's warnings of each path on the machine's Talos line.

import type { ApplyWarningsLine, IntentReport } from "../api/gen/minosd.schemas";
import { EFFECT_WORDS, EFFECTS, effectDetail, planByEffect, type Effect, type MachinePlan } from "../lib/planEffect";
import { plural } from "../lib/format";

/** The most changed paths named beside a machine. */
const NAMED = 3;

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
  const plans = planByEffect(
    reports.filter((r) => !only || only.includes(r.machineId)),
    lines,
    version,
  );
  if (!plans.length) {
    return null;
  }
  return (
    <section className="pv" aria-label="What the apply does, by effect">
      <h3>What the apply does</h3>
      <p className="fhint">{summary(plans)}. From the agent&apos;s comparison of version {version} on each machine; minosd never reboots a machine.</p>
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
