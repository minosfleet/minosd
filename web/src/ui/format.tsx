// Format and Rewrite of a patch text, as the editors use them. The hub
// formats the text, or rewrites it for the cluster's Talos line, and answers
// a new text; this shows the difference and the changes in words, and the
// editor's text is replaced only on "Replace the text". Nothing is saved or
// applied here. Rewrite is offered when the hub's validation says a field
// moved.

import { useState, type KeyboardEvent } from "react";

import { ApiError } from "../api/fetcher";
import { formatIntentText } from "../api/gen/minosd";
import type { IntentFormat, IntentFormatAction, IntentLayerTarget } from "../api/gen/minosd.schemas";
import { plural } from "../lib/format";
import { checked } from "../lib/layers";
import { lineDiff } from "../lib/linediff";
import { DiffLines } from "./code";
import { Dialog } from "./Dialog";
import type { Validation } from "./validation";

/** Whether this browser names the option key Option. */
const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

type Answer = { state: "asking" } | { state: "done"; f: IntentFormat } | { state: "failed"; text: string };

function failedOf(e: unknown): string {
  if (e instanceof ApiError) {
    if (e.status === 422) {
      return "the hub refuses this text as a save would; fix the refused parts first";
    }
    if (e.status === 503) {
      return "it took longer than the hub allows";
    }
    return `the hub answered ${e.status}`;
  }
  return "no answer";
}

/**
 * Format and Rewrite for an editor's text: the buttons, the dialog that shows
 * the hub's answer, and the editor's key (Alt Shift F) for onKey to take.
 */
export function useFormat(p: { clusterId: string; text: string; target?: IntentLayerTarget | undefined; v: Validation; onReplace(text: string): void }) {
  const [open, setOpen] = useState<{ action: IntentFormatAction; answer: Answer } | null>(null);
  // Rewrite is offered for the line the hub says a field moved on.
  const line = p.v.state === "done" ? p.v.result.problems.find((x) => x.kind === "moved")?.talos : undefined;

  const ask = async (action: IntentFormatAction) => {
    setOpen({ action, answer: { state: "asking" } });
    let answer: Answer;
    try {
      answer = { state: "done", f: await formatIntentText(p.clusterId, { patches: p.text, action, ...(p.target ? { target: p.target } : {}) }) };
    } catch (e) {
      answer = { state: "failed", text: failedOf(e) };
    }
    // An answer for an action asked before the last is not shown.
    setOpen((cur) => (cur && cur.action === action ? { action, answer } : cur));
  };
  const format = () => {
    if (p.text.trim()) {
      void ask("layout");
    }
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.altKey && e.shiftKey && !e.ctrlKey && !e.metaKey && e.code === "KeyF") {
      e.preventDefault();
      format();
      return true;
    }
    return false;
  };

  const buttons = (
    <>
      <button type="button" className="btn" disabled={!p.text.trim()} onClick={format} aria-keyshortcuts="Alt+Shift+F">
        Format <kbd aria-hidden="true">{mac ? "⌥ ⇧ F" : "Alt Shift F"}</kbd>
      </button>
      {line && (
        <button type="button" className="btn" onClick={() => void ask("rewrite")}>
          Rewrite for Talos {line}
        </button>
      )}
    </>
  );

  const dialog = open && (
    <Proposal
      text={p.text}
      action={open.action}
      line={line}
      answer={open.answer}
      onAction={(a) => void ask(a)}
      onClose={() => setOpen(null)}
      onReplace={(t) => {
        setOpen(null);
        p.onReplace(t);
      }}
    />
  );
  return { buttons, dialog, onKey };
}

const at = (line?: number) => (line ? `Line ${line}: ` : "");

function Proposal(p: {
  text: string;
  action: IntentFormatAction;
  line: string | undefined;
  answer: Answer;
  onAction(a: IntentFormatAction): void;
  onClose(): void;
  onReplace(text: string): void;
}) {
  const a = p.answer;
  const f = a.state === "done" ? a.f : undefined;
  const changed = f?.patches !== undefined && f.patches !== p.text;
  const diff = changed && f.patches !== undefined ? lineDiff(p.text, f.patches) : null;
  const valid = f?.validation ? checked(f.validation) : undefined;
  const title = p.action === "rewrite" ? `Rewrite for Talos ${f?.talosLine ?? p.line ?? ""}` : "Format";
  return (
    <Dialog title={title} onClose={p.onClose} wide>
      <div className="fmt">
      {p.action !== "rewrite" && (
        <label className="fopt">
          <input type="checkbox" checked={p.action === "schemaOrder"} onChange={(e) => p.onAction(e.target.checked ? "schemaOrder" : "layout")} />
          Order fields as Talos does (a comment moves with its field)
        </label>
      )}
      {a.state === "asking" ? (
        <p className="dim" role="status">
          Asking the hub…
        </p>
      ) : a.state === "failed" ? (
        <p className="no" role="alert">
          Not changed: {a.text}.
        </p>
      ) : f && f.refusals.length > 0 ? (
        <div role="alert">
          <p className="no">The text is left as it is:</p>
          <ul className="fchg">
            {f.refusals.map((r, i) => (
              <li key={i}>
                {at(r.line)}
                {r.message}
              </li>
            ))}
          </ul>
        </div>
      ) : !changed ? (
        <p role="status">Nothing to change.</p>
      ) : (
        <>
          <p role="status">
            {plural(f?.changes.length ?? 0, "change")}
            {valid ? `; ${valid.errors || valid.warnings ? `${plural(valid.errors, "error")}, ${plural(valid.warnings, "warning")}` : "valid"} for Talos ${f?.talosLine ?? ""}` : ""}.
          </p>
          <ul className="fchg">
            {f?.changes.map((c, i) => (
              <li key={i}>
                {at(c.line)}
                {c.message}
              </li>
            ))}
          </ul>
          {diff ? (
            <div className="dbox">
              <DiffLines diff={diff} label="The difference" />
            </div>
          ) : (
            <p className="dim">The texts are too long to compare here.</p>
          )}
        </>
      )}
      </div>
      <div className="acts">
        <button type="button" className="btn" onClick={p.onClose}>
          Cancel
        </button>
        <button type="button" className="btn primary" data-focus disabled={!changed || !f?.patches} onClick={() => f?.patches !== undefined && p.onReplace(f.patches)}>
          Replace the text
        </button>
      </div>
    </Dialog>
  );
}
