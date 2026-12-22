// The hub's validation of every part of an intent version (its text and
// its layers), for the Apply dialog: what the editor said of each part when
// it was saved, said again where the apply is decided, so that warnings
// that came after a quick save are not missed. Advice: each machine's Talos
// has the last word.

import { useQuery } from "@tanstack/react-query";

import { listIntentLayers, validateIntentText } from "../api/gen/minosd";
import type { ClusterIntent, IntentLayerTarget } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { textChecked } from "../lib/intent";
import { checked, targetWords, type LineProblem } from "../lib/layers";
import { Alert } from "./parts";

/** The most parts validated for one dialog: a set with more says only that. */
export const ADVICE_PARTS = 20;

interface PartAdvice {
  part: string;
  problems: LineProblem[];
}

/** atSave: the form of a version with a part that this check does not read. */
export type Advice = { state: "checking" } | { state: "failed" } | { state: "tooMany" } | { state: "done"; errors: number; warnings: number; parts: PartAdvice[]; atSave: string | undefined };

/** The hub's validation of the parts of the intent's current version. */
export function useVersionAdvice(clusterId: string, intent: ClusterIntent): Advice {
  // The hub's validation reads patches: no part of the whole form is sent to it, and of settings
  // each part it can read.
  const asked = intent.form !== "whole";
  const q = useQuery({
    queryKey: ["version-advice", clusterId, intent.version, intent.digest ?? ""],
    enabled: asked,
    staleTime: 0,
    retry: false,
    queryFn: async ({ signal }) => {
      const layers = await listIntentLayers(clusterId, undefined, { signal });
      const parts: { part: string; patches: string; target?: IntentLayerTarget }[] = [];
      if (intent.patches?.trim()) {
        parts.push({ part: "the base", patches: intent.patches });
      }
      for (const l of layers.items) {
        if (l.patches?.trim()) {
          parts.push({ part: `the patch for ${targetWords(l.target).toLowerCase()}`, patches: l.patches, target: l.target });
        }
      }
      const read = parts.filter((p) => textChecked(intent, p.patches));
      if (read.length > ADVICE_PARTS || layers.nextCursor) {
        return null;
      }
      const answers = await Promise.all(read.map((p) => validateIntentText(clusterId, { patches: p.patches, ...(p.target ? { target: p.target } : {}) }, { signal })));
      return { all: read.length === parts.length, parts: read.map((p, i) => ({ part: p.part, problems: checked(answers[i]!).problems })) };
    },
  });
  if (!asked) {
    return { state: "done", errors: 0, warnings: 0, parts: [], atSave: intent.form };
  }
  if (q.isPending) {
    return { state: "checking" };
  }
  if (q.isError) {
    return { state: "failed" };
  }
  if (q.data === null) {
    return { state: "tooMany" };
  }
  const all = q.data.parts.flatMap((p) => p.problems);
  return { state: "done", errors: all.filter((p) => p.severity === "error").length, warnings: all.filter((p) => p.severity !== "error").length, parts: q.data.parts, atSave: q.data.all ? undefined : intent.form };
}

/** The advice in the dialog: errors stop the apply, as in the editor; warnings are said. */
export function VersionAdvice({ advice, version }: { advice: Advice; version: number }) {
  if (advice.state === "checking") {
    return <p className="fhint dim">The hub is checking version {version}…</p>;
  }
  if (advice.state === "failed") {
    return <p className="fhint stale">The hub&apos;s check of version {version} did not answer; each machine&apos;s Talos still judges it.</p>;
  }
  if (advice.state === "tooMany") {
    return null;
  }
  const atSave = advice.atSave && (
    <p className="fhint dim">
      Version {version} is of the {advice.atSave} form: the hub checked its text when it was saved, and each machine&apos;s Talos judges what it gets.
    </p>
  );
  if (advice.errors === 0 && advice.warnings === 0) {
    return atSave;
  }
  const shown = advice.parts.flatMap((p) => p.problems.map((x) => ({ part: p.part, x }))).sort((a, b) => (a.x.severity === "error" ? 0 : 1) - (b.x.severity === "error" ? 0 : 1));
  const counts = [advice.errors ? plural(advice.errors, "error") : "", advice.warnings ? plural(advice.warnings, "warning") : ""].filter(Boolean).join(", ");
  return (
    <>
    {atSave}
    <Alert tone={advice.errors ? "err" : "warn"} title={`The hub finds ${counts} in version ${version}`}>
      <ul className="plan">
        {shown.slice(0, 3).map(({ part, x }, i) => (
          <li key={i}>
            <span className="dim">{part}, Talos {x.talos}:</span> {x.path && <code>{x.path}</code>} {x.message}
            {x.hint && <span className="dim"> {x.hint}.</span>}
          </li>
        ))}
        {shown.length > 3 && <li className="dim">and {shown.length - 3} more, under each part&apos;s editor</li>}
      </ul>
      <p>{advice.errors ? "Fix them to apply: the editor of each part shows them at their lines." : "Each machine's Talos has the last word."}</p>
    </Alert>
    </>
  );
}
