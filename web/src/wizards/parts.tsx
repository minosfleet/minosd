// Pieces both wizards use: a command with its Copy button, the radio groups
// of the pickers, the steps that tick, the owner's files and contexts, and
// what Talos leaves (goes.tsx has the remove wizard's fold). A command is data: it is marked data-cmd, and the word budget
// does not count it.

import { useEffect, useId, useRef, useState, type ReactNode } from "react";

import type { Inventory } from "../lib/inventory";
import { PLACEHOLDERS, type Files } from "../lib/minosctl";
import { Icon } from "../shell/icons";

/** A Copy button for one text. */
export function Copy({ text, label, focus = false, stepFocus = false, disabled = false }: { text: string; label: string; focus?: boolean; stepFocus?: boolean; disabled?: boolean }) {
  // What was copied, and how it went: the mark is of that text, so a new text under the same button is not "Copied".
  const [copied, setCopied] = useState<{ text: string; how: "yes" | "no" } | null>(null);
  const done = copied?.text === text ? copied.how : "";
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied({ text, how: "yes" });
    } catch {
      setCopied({ text, how: "no" });
    }
    clearTimeout(timer.current);
    timer.current = setTimeout(() => setCopied(null), 1500);
  };
  return (
    <button
      type="button"
      className="btn sm"
      aria-label={`Copy ${label}`}
      title={done === "no" ? "Couldn't copy. Select the text and copy it manually." : undefined}
      data-focus={focus || undefined}
      data-step-focus={stepFocus || undefined}
      disabled={disabled}
      onClick={() => void copy()}
    >
      <Icon name={done === "yes" ? "check" : "copy"} />
      {done === "yes" ? "Copied" : "Copy"}
    </button>
  );
}

/** A command block: one or more lines, and a Copy button for all of them. */
/** stepFocus: the panel's step puts the focus on its Copy when the step appears. */
export function Command({ lines, label, used = false, focus = false, stepFocus = false }: { lines: string[]; label: string; used?: boolean; focus?: boolean; stepFocus?: boolean }) {
  const text = lines.join("\n");
  return (
    <div className={`row${used ? " used" : ""}`} role="group" aria-label={label}>
      {/* The lines wrap, so nothing scrolls: Tab goes from one Copy to the next. */}
      <pre className="code" data-cmd>
        {text}
      </pre>
      <Copy text={text} label={label} disabled={used || !text} focus={focus} stepFocus={stepFocus} />
    </div>
  );
}

/** A choice of a few values, as a radio group: Tab into it, arrows change it. */
export function Pick<T extends string | number>({ label, name, options, value, onChange }: { label: string; name: string; options: [T, string][]; value: T; onChange(v: T): void }) {
  return (
    <div className="f" role="radiogroup" aria-label={label}>
      <span className="dim">{label}</span>
      <span className="seg2">
        {options.map(([v, text]) => (
          <label key={String(v)}>
            <input type="radio" name={name} value={String(v)} checked={v === value} onChange={() => onChange(v)} />
            {text}
          </label>
        ))}
      </span>
    </div>
  );
}

/** Published text with its `code` marks as code. */
export function Ticks({ s }: { s: string }) {
  return <>{s.split("`").map((part, i) => (i % 2 ? <code key={i}>{part}</code> : part))}</>;
}

/** What Talos makes for attach and nothing removes, from the inventory. */
export function Remains({ inventory }: { inventory: Inventory }) {
  return (
    <ul className="ls">
      {inventory.remains.map((r) => (
        <li key={r.what}>
          <Ticks s={r.what} />
        </li>
      ))}
    </ul>
  );
}

/**
 * Steps that tick on what the hub sees: each is done or not on its own
 * (the hub may see a later one first), and the first not done is the
 * current one. A step without a body says when it ticks.
 */
export function Checklist({ items }: { items: { title: string; done: boolean; hint?: string; body?: ReactNode }[] }) {
  const current = items.findIndex((it) => !it.done);
  return (
    <ol className="vst">
      {items.map((it, i) => (
        <li key={it.title} aria-current={i === current ? "step" : undefined} className={it.done ? "done" : undefined}>
          <div className="sh">
            <span className="n" aria-hidden="true">
              {it.done ? <Icon name="tick" className="i mk" /> : <span className="nb">{i + 1}</span>}
            </span>
            {it.title}
            {it.done && <span className="vh">, done</span>}
          </div>
          {(it.body || (it.hint && !it.done)) && (
            <div className="sb wz">
              {it.hint && !it.done && <p className="fhint">{it.hint}</p>}
              {it.body}
            </div>
          )}
        </li>
      ))}
    </ol>
  );
}

const FIELDS: [keyof Files, string, string][] = [
  ["kubeconfig", "Kubeconfig", "~/my-cluster/kubeconfig"],
  ["kubeContext", "Kube context", "admin@my-cluster"],
  ["talosconfig", "Talosconfig", "~/my-cluster/talosconfig"],
  ["talosContext", "Talos context", "my-cluster"],
];

/** The owner's files of the cluster and the contexts in them, as the minosctl command names them. */
export function FilesFields({ value, onChange, focus = false }: { value: Files; onChange(f: Files): void; focus?: boolean }) {
  const id = useId();
  return (
    <div className="files">
      {FIELDS.map(([k, label, example], i) => (
        <div className="f" key={k}>
          <label htmlFor={`${id}-${k}`}>{label}</label>
          <input
            id={`${id}-${k}`}
            className="filter plain"
            value={value[k]}
            onChange={(e) => onChange({ ...value, [k]: e.target.value })}
            placeholder={example}
            aria-describedby={value[k].trim() ? undefined : `${id}-${k}-p`}
            autoComplete="off"
            spellCheck={false}
            data-step-focus={(focus && i === 0) || undefined}
          />
          {!value[k].trim() && (
            <span id={`${id}-${k}-p`} className="vh">
              Empty: the command uses {PLACEHOLDERS[k]}
            </span>
          )}
        </div>
      ))}
    </div>
  );
}
