// The plan of an apply grouped by effect (3A), inside the Apply
// confirmation: which machines restart a service,
// which keep a change that acts later, which change in place, and which
// are passed over, from the agent's comparisons of the version and the
// hub's warnings of each path on the machine's Talos line. Of the
// settings form, also the paths that go back to Talos's default: what a
// deleted line means (ADR 0212).

import type { ApplyWarningsLine, IntentReport } from "../api/gen/minosd.schemas";
import { WARNING_NAMES } from "../lib/applyWarnings";
import { EFFECT_WORDS, EFFECTS, effectDetail, planByEffect } from "../lib/planEffect";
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
      <h3>Impact</h3>
      {back.length > 0 && (
        <p className="note" aria-label="Returns to Talos default">
          Returns to Talos default:{" "}
          <span className="mono">
            {back
              .slice(0, NAMED)
              .map((b) => `${b.document === "v1alpha1" ? "" : `${b.document}: `}${b.path} on ${plural(b.machines, "machine")}`)
              .join(", ")}
          </span>
          {back.length > NAMED && ` and ${plural(back.length - NAMED, "more field")}`}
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
                      <span key={w} className="warn"> · {WARNING_NAMES[w] ?? w}</span>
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
