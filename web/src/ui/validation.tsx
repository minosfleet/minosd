// The hub's validation of a patch text (the intent's or a layer's), as the
// editors use it: asked while the person types, a moment after the last key,
// with the call before it called off; asked again before a save and before
// an apply. Nothing of the schema is in the browser: the hub answers per
// Talos line, and its answer is advice (each machine's Talos has the last
// word, in the agent's comparison). And the text field with its line numbers,
// where a line with a problem is marked.

import "../styles/config.css";

import { useMemo, useRef, type KeyboardEvent, type RefObject } from "react";

import { count, plural } from "../lib/format";
import { reasonWords } from "../lib/intent";
import { notAppliedWhy, warningPath } from "../lib/applyWarnings";
import { marksByLine } from "../lib/layers";
import { Status } from "./bits";
import type { Validation } from "./validate";

export { errorsOf, useValidation, VALIDATE_AFTER, ValidationLine, type Validation } from "./validate";

const kindWords: Record<string, string> = {
  unknownField: "unknown field",
  unknownDocument: "unknown document",
  invalidValue: "invalid value",
  conflict: "conflict",
  deprecated: "deprecated",
  moved: "moved",
};

/** What the hub said of the text, in one line always there, so that nothing moves when it answers. */
function VStat({ v }: { v: Validation }) {
  const lines = v.state === "done" ? [...v.result.validated] : [];
  const talos = lines.length ? `Talos ${lines.join(", ")}` : "";
  const notDone = v.state === "done" && v.result.notValidated.length ? ` Not checked for Talos ${v.result.notValidated.join(", ")}.` : "";
  // What an apply through minosd would carry: said before Save, acknowledged at Apply.
  const apply =
    v.state !== "done"
      ? ""
      : v.result.neverApplied && v.result.firstNeverApplied
        ? ` The manage mode never changes ${warningPath(v.result.firstNeverApplied)}: ${notAppliedWhy(v.result.firstNeverApplied)}${v.result.neverApplied > 1 ? ` It never changes ${plural(v.result.neverApplied - 1, "other path")} either, each for its own reason.` : ""}`
        : v.result.applyWarnings.length
          ? // Of the text, not of the machines: a machine that already holds its values is not changed, and warns nothing.
            ` Where it changes a machine, applying it warns: ${v.result.applyWarnings.join(", ")}.`
          : "";
  return (
      <p className="vstat" role="status">
        {v.state === "checking" ? (
          <span className="dim">Checking…</span>
        ) : v.state === "done" ? (
          v.result.problems.length ? (
            <span>
              {[v.result.errors ? plural(v.result.errors, "error") : "", v.result.warnings ? plural(v.result.warnings, "warning") : ""].filter(Boolean).join(", ")}
              {talos && ` for ${talos}`}. The hub&apos;s advice: each machine&apos;s Talos has the last word.{notDone}
              {apply}
            </span>
          ) : (
            <span>
              {talos ? `Valid for ${talos}.` : "Not checked: the hub knows none of the cluster's Talos lines."}
              {notDone}
              {apply}
            </span>
          )
        ) : v.state === "refused" ? (
          <span>
            A save would be refused at {plural(v.parts.length, "part")}.
          </span>
        ) : v.state === "failed" ? (
          <span className="dim">Not checked: {v.text}.</span>
        ) : (
          "\u00a0"
        )}
      </p>
  );
}

/** What the hub said of the text: one line always there (so nothing moves), then each problem at its line. */
export function Problems({ v, onLine }: { v: Validation; onLine(line: number): void }) {
  return (
    <>
      <VStat v={v} />
      {v.state === "done" && v.result.problems.length > 0 && (
        <ul className="probs" aria-label="Problems">
          {v.result.problems.map((p, i) => (
            <li key={i}>
              {p.line ? (
                <button type="button" className="lk mono" onClick={() => onLine(p.line ?? 1)} aria-label={`Go to line ${p.line}`}>
                  {p.line}
                </button>
              ) : (
                <span className="dim">—</span>
              )}
              <Status tone={p.severity === "error" ? "crit" : "warn"} word={p.severity} />
              <span>
                <span className="dim">
                  {kindWords[p.kind] ?? p.kind}
                  {p.path ? <> · <span className="mono">{p.document && p.document !== "v1alpha1" ? `${p.document}: ${p.path}` : p.path}</span></> : null} · Talos {p.talos}
                </span>{" "}
                <span className="msg">{p.message}</span>
                {p.hint && <span className="hint">{p.hint}</span>}
              </span>
            </li>
          ))}
        </ul>
      )}
      {v.state === "refused" && (
        <ul className="probs" aria-label="Problems">
          {v.parts.map((p, i) => (
            <li key={i}>
              <button type="button" className="lk mono" onClick={() => onLine(p.line)} aria-label={`Go to line ${p.line}`}>
                {p.line}
              </button>
              <Status tone="crit" word="refused" />
              <span>
                {p.path && <span className="mono">{p.path} </span>}
                {reasonWords(p.reason)}
              </span>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

/**
 * The hub's problems as a table, for the editor of the cluster's text: severity, line, path, the
 * message and its kind, and a button to the line. The line above it says what was checked.
 */
export function ProblemTable({ v, onLine }: { v: Validation; onLine(line: number): void }) {
  const rows =
    v.state === "done"
      ? v.result.problems.map((p) => ({ sev: p.severity, line: p.line, path: p.path ? (p.document && p.document !== "v1alpha1" ? `${p.document}: ${p.path}` : p.path) : "", msg: p.message, hint: p.hint, kind: `${kindWords[p.kind] ?? p.kind} · Talos ${p.talos}` }))
      : v.state === "refused"
        ? v.parts.map((p) => ({ sev: "refused", line: p.line, path: p.path ?? "", msg: reasonWords(p.reason), hint: undefined, kind: "refused" }))
        : [];
  return (
    <>
      <VStat v={v} />
      {rows.length > 0 && (
        <table className="t tall" aria-label="Problems">
          <thead>
            <tr>
              <th className="w-sev">Severity</th>
              <th className="w-ln">Line</th>
              <th>Path</th>
              <th>Problem</th>
              <th>Kind</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((p, i) => (
              <tr key={i} className={p.sev === "error" || p.sev === "refused" ? "bad" : "warnr"}>
                <td>
                  <Status tone={p.sev === "error" || p.sev === "refused" ? "crit" : "warn"} word={p.sev} />
                </td>
                <td>
                  {p.line ? (
                    <button type="button" className="lk mono" onClick={() => onLine(p.line ?? 1)} aria-label={`Go to line ${p.line}`}>
                      {p.line}
                    </button>
                  ) : (
                    <span className="dim">—</span>
                  )}
                </td>
                <td className="mono">{p.path || <span className="dim">—</span>}</td>
                <td>
                  <span className="msg">{p.msg}</span>
                  {p.hint && <span className="hint">{p.hint}</span>}
                </td>
                <td className="dim">{p.kind}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

/** Selects a line of a text field, counted from 1, and puts the focus there. */
export function selectLine(a: HTMLTextAreaElement | null, line: number) {
  if (!a) {
    return;
  }
  const lines = a.value.split("\n");
  const start = lines.slice(0, line - 1).reduce((n, l) => n + l.length + 1, 0);
  a.focus();
  a.setSelectionRange(start, start + (lines[line - 1]?.length ?? 0));
}

/** The text field of patches with its line numbers; a line with a problem has its number marked by its worst severity. */
export function PatchText({
  area,
  value,
  onChange,
  onKeyDown,
  v,
  rows = 22,
  label = "Patches, YAML",
  focus = false,
  kept,
}: {
  area: RefObject<HTMLTextAreaElement | null>;
  value: string;
  onChange(v: string): void;
  onKeyDown?(e: KeyboardEvent<HTMLTextAreaElement>): void;
  v: Validation;
  rows?: number;
  label?: string;
  focus?: boolean;
  /** Lines that hold a value the machine keeps (the whole form), marked in the gutter. */
  kept?: Set<number>;
}) {
  const gut = useRef<HTMLDivElement>(null);
  const marks = useMemo(() => {
    if (v.state === "done") {
      return marksByLine(v.result.problems);
    }
    if (v.state === "refused") {
      return new Map(v.parts.map((x) => [x.line, "error"]));
    }
    return new Map<number, string>();
  }, [v]);
  const n = value.split("\n").length;
  return (
    <div className="edw">
      {/* Data, as the text beside it: the line numbers are not words of the screen. */}
      <div className="gut" aria-hidden="true" data-row>
        <div ref={gut}>
          {Array.from({ length: n }, (_, i) => (
            <span key={i} className={marks.has(i + 1) ? (marks.get(i + 1) === "error" ? "m crit" : "m warn") : kept?.has(i + 1) ? "kept" : undefined}>
              {count(i + 1)}
            </span>
          ))}
        </div>
      </div>
      <textarea
        ref={area}
        className="ed"
        aria-label={label}
        spellCheck={false}
        autoCapitalize="off"
        autoComplete="off"
        wrap="off"
        rows={rows}
        value={value}
        data-row
        {...(focus ? { "data-focus": true } : {})}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={onKeyDown}
        onScroll={(e) => {
          if (gut.current) {
            gut.current.style.transform = `translateY(${-e.currentTarget.scrollTop}px)`;
          }
        }}
      />
    </div>
  );
}
