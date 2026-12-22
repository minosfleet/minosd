// The hub's validation of a text (the intent's or a layer's): asked a
// moment after the last key, with the call before it called off, and again
// before a save or an apply; and what it came to, in one line. The hub
// answers per Talos line, and its answer is advice: each machine's Talos has
// the last word, in the agent's comparison. The editors' parts are in
// ui/validation.tsx.

import { useCallback, useEffect, useRef, useState } from "react";

import { ApiError } from "../api/fetcher";
import { validateIntentText } from "../api/gen/minosd";
import type { IntentLayerTarget, IntentRefusedPart } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { checked, type Checked } from "../lib/layers";
import { StateBadge } from "./page";

export type Validation =
  | { state: "idle" }
  | { state: "checking" }
  | { state: "done"; result: Checked }
  | { state: "refused"; parts: IntentRefusedPart[] }
  | { state: "failed"; text: string };

/** The longest text the contract takes (maxLength of patches): a longer one is not sent. */
export const MAX_TEXT = 262144;

/** How long after the last key the text is validated. */
export const VALIDATE_AFTER = 500;

/**
 * The validation of text for a cluster, for the target it will be saved with
 * (none for the intent's own text), read in the form of the intent it is saved
 * to: settings when form says so, else patches. A new text calls off the call made for
 * the one before; check() validates at once and gives the outcome, for a
 * save or an apply to wait on.
 */
export function useValidation(clusterId: string, text: string, target?: IntentLayerTarget, form?: "settings", delay = VALIDATE_AFTER) {
  const [v, setV] = useState<Validation>({ state: "idle" });
  const ctl = useRef<AbortController | null>(null);
  const targetKey = JSON.stringify(target ?? null);
  const run = useCallback(
    async (t: string, tk: string): Promise<Validation> => {
      ctl.current?.abort();
      if (!t.trim()) {
        ctl.current = null;
        const idle: Validation = { state: "idle" };
        setV(idle);
        return idle;
      }
      if (t.length > MAX_TEXT) {
        // The hub would refuse it 400, and each refusal is an audit entry: say it here instead.
        ctl.current = null;
        const over: Validation = { state: "failed", text: `the text is longer than the hub takes (${MAX_TEXT.toLocaleString("en")} characters)` };
        setV(over);
        return over;
      }
      const a = new AbortController();
      ctl.current = a;
      setV({ state: "checking" });
      const tg = JSON.parse(tk) as IntentLayerTarget | null;
      let out: Validation;
      try {
        const res = await validateIntentText(clusterId, { patches: t, ...(tg ? { target: tg } : {}), ...(form ? { form } : {}) }, { signal: a.signal });
        out = { state: "done", result: checked(res) };
      } catch (e) {
        if (a.signal.aborted) {
          return { state: "checking" };
        }
        out = failedOf(e);
      }
      if (!a.signal.aborted) {
        setV(out);
      }
      return out;
    },
    [clusterId, form],
  );
  useEffect(() => {
    const timer = setTimeout(() => void run(text, targetKey), delay);
    return () => {
      clearTimeout(timer);
      // The answer for a text that is no longer there is not waited for.
      ctl.current?.abort();
    };
  }, [text, targetKey, run, delay]);
  const check = useCallback(() => run(text, targetKey), [run, text, targetKey]);
  return { v, check };
}

function failedOf(e: unknown): Validation {
  if (e instanceof ApiError) {
    const refused = (e.problem as { refused?: IntentRefusedPart[] } | undefined)?.refused;
    if (e.status === 422 && Array.isArray(refused) && refused.length) {
      return { state: "refused", parts: refused };
    }
    if (e.status === 503) {
      return { state: "failed", text: "it took longer than the hub allows" };
    }
    // A 422 without refused parts is not about the text's content: the hub cannot check yet, or the text is too long for it.
    if (e.status === 422) {
      return {
        state: "failed",
        text: e.problem?.detail?.includes("Talos line")
          ? "no machine has reported yet, so the hub does not know which Talos to check against; the text is checked once the agent reports"
          : "the text is longer than the hub's check takes",
      };
    }
    return { state: "failed", text: `the hub answered ${e.status}` };
  }
  return { state: "failed", text: "no answer" };
}

/** Errors the hub found, or 0 while it has not answered. */
export const errorsOf = (v: Validation) => (v.state === "done" ? v.result.errors : v.state === "refused" ? v.parts.length : 0);

/** The hub's validation in one line, for the foot of a text: "Checked by Talos 1.14 validators · no errors · no warnings". */
export function ValidationLine({ v }: { v: Validation }) {
  if (v.state === "checking") {
    return <span className="dim">Checking…</span>;
  }
  if (v.state === "refused") {
    return <StateBadge tone="crit" word={`A save would be refused at ${plural(v.parts.length, "part")}`} />;
  }
  if (v.state === "failed") {
    return <span className="dim">Not checked: {v.text}</span>;
  }
  if (v.state !== "done") {
    return <span className="dim">&nbsp;</span>;
  }
  const r = v.result;
  if (!r.validated.length) {
    return <span className="dim">Not checked: the hub knows none of the cluster&apos;s Talos lines</span>;
  }
  return <StateBadge tone={r.errors ? "crit" : r.warnings ? "warn" : "ok"} word={`Checked by Talos ${r.validated.join(", ")} validators · ${r.errors ? plural(r.errors, "error") : "no errors"} · ${r.warnings ? plural(r.warnings, "warning") : "no warnings"}`} />;
}
