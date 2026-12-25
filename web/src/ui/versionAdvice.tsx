// The hub's validation of every part of an intent version (its text and
// its layers), for the Apply dialog: what the editor said of each part when
// it was saved, said again where the apply is decided, so that warnings
// that came after a quick save are not missed. Advice: each machine's Talos
// has the last word.

import { useQuery } from "@tanstack/react-query";

import { listIntentLayers, validateIntentText } from "../api/gen/minosd";
import type { ClusterIntent, IntentLayerTarget } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { checked, targetWords, type LineProblem } from "../lib/layers";
import { Alert } from "./parts";

/** The most parts validated for one dialog: a set with more says only that. */
export const ADVICE_PARTS = 20;

interface PartAdvice {
  part: string;
  problems: LineProblem[];
}

export type Advice = { state: "checking" } | { state: "failed" } | { state: "tooMany" } | { state: "done"; errors: number; warnings: number; parts: PartAdvice[] };

/** The hub's validation of the parts of the intent's current version. */
export function useVersionAdvice(clusterId: string, intent: ClusterIntent): Advice {
  const q = useQuery({
    queryKey: ["version-advice", clusterId, intent.version, intent.digest ?? ""],
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const layers = await listIntentLayers(clusterId, undefined, { signal });
      const parts: { part: string; patches: string; target?: IntentLayerTarget; layerId?: string }[] = [];
      if (intent.patches?.trim()) {
        parts.push({ part: "All machines", patches: intent.patches });
      }
      for (const l of layers.items) {
        if (l.patches?.trim()) {
          parts.push({ part: targetWords(l.target), patches: l.patches, target: l.target, layerId: l.id });
        }
      }
      if (parts.length > ADVICE_PARTS || layers.nextCursor) {
        return null;
      }
      const answers = await Promise.all(parts.map((p) => validateIntentText(clusterId, { patches: p.patches, ...(p.target ? { target: p.target, layerId: p.layerId } : {}) }, { signal })));
      return parts.map((p, i) => ({ part: p.part, problems: checked(answers[i]!).problems }));
    },
  });
  if (q.isPending) {
    return { state: "checking" };
  }
  if (q.isError) {
    return { state: "failed" };
  }
  if (q.data === null) {
    return { state: "tooMany" };
  }
  const all = q.data.flatMap((p) => p.problems);
  return { state: "done", errors: all.filter((p) => p.severity === "error").length, warnings: all.filter((p) => p.severity !== "error").length, parts: q.data };
}

/** The advice in the dialog: errors stop the apply, as in the editor; warnings are said. */
export function VersionAdvice({ advice, version }: { advice: Advice; version: number }) {
  if (advice.state === "checking") {
    return <p className="fhint dim">Validating version {version}…</p>;
  }
  if (advice.state === "failed") {
    return <p className="fhint stale">Couldn&apos;t validate version {version}. Talos still validates it on each machine.</p>;
  }
  if (advice.state === "tooMany") {
    return null;
  }
  if (advice.errors === 0 && advice.warnings === 0) {
    return null;
  }
  const shown = advice.parts.flatMap((p) => p.problems.map((x) => ({ part: p.part, x }))).sort((a, b) => (a.x.severity === "error" ? 0 : 1) - (b.x.severity === "error" ? 0 : 1));
  const counts = [advice.errors ? plural(advice.errors, "error") : "", advice.warnings ? plural(advice.warnings, "warning") : ""].filter(Boolean).join(", ");
  return (
    <Alert tone={advice.errors ? "err" : "warn"} title={`${counts} in version ${version}`}>
      <ul className="plan">
        {shown.slice(0, 3).map(({ part, x }, i) => (
          <li key={i}>
            <span className="dim">{part}, Talos {x.talos}:</span> {x.path && <code>{x.path}</code>} {x.message}
            {x.hint && <span className="dim"> {x.hint}.</span>}
          </li>
        ))}
        {shown.length > 3 && <li className="dim">and {shown.length - 3} more</li>}
      </ul>
      {advice.errors > 0 && <p>Fix the errors to apply this version.</p>}
    </Alert>
  );
}
