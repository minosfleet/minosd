// Small pieces the screens share: a status mark, a value of the
// configuration, a list of facts, the "check without minosd" block, and the
// empty state of a filtered list (here, not in ui/filter.tsx, so that the
// clusters list, which has no filter field of that kind, does not load one).

import { useState, type ReactNode } from "react";

import type { ObservedValue } from "../api/gen/minosd.schemas";
import { hasControl } from "../lib/commands";
import { shownValue } from "../lib/value";
import { Icon } from "../shell/icons";

/** A status: a shape and a word, never colour alone. */
export function Status({ tone, word }: { tone: string; word: string }) {
  return <span className={`s ${tone}`}>{word}</span>;
}

/**
 * A status the agent reported. While its cluster is connected it has its
 * tone; otherwise (`known` is "last known, 4m ago", see lastKnown) it is
 * grey, never green, and says how old it is: in full where there is room,
 * as a title and to a screen reader in a narrow cell.
 */
export function KnownStatus({ tone, word, known, full = false }: { tone: string; word: string; known: string | undefined; full?: boolean }) {
  if (!known) {
    return <Status tone={tone} word={word} />;
  }
  return (
    <span className="s off" title={known} data-last-known>
      {word}
      {full ? <span className="lk">{known}</span> : <span className="vh">, {known}</span>}
    </span>
  );
}

/**
 * A value the agent reported, such as a version: as it is while its cluster
 * is connected, grey with how old it is as a title otherwise.
 */
export function Known({ known, className = "", children }: { known: string | undefined; className?: string; children: ReactNode }) {
  if (!known) {
    return className ? <span className={className}>{children}</span> : <>{children}</>;
  }
  return (
    <span className={`${className} dim`.trim()} title={known} data-last-known>
      {children}
    </span>
  );
}

/**
 * A value of a configuration field. It is shown only when the agent sent it
 * in clear; a keyed digest is shown as a mark with the given word ("differs",
 * "changed"), never as a value, not even in part.
 */
export function Value({ v, digestWord = "differs" }: { v: ObservedValue | undefined; digestWord?: string }) {
  const s = shownValue(v);
  switch (s.kind) {
    case "unset":
      return <span className="dim">not set</span>;
    case "clear":
      return (
        <span className="val" title={s.text}>
          {s.text}
        </span>
      );
    case "digest":
      return (
        <span className="tag dg" title="Known only by a keyed digest: the value stays in the cluster">
          <Icon name="eye-off" />
          {digestWord}
        </span>
      );
  }
}

/** Facts as a two-column list. */
export function Facts({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="kv">
      {items.map(([k, v]) => (
        <div key={k}>
          <dt>{k}</dt>
          <dd>{v ?? <span className="dim">—</span>}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Label and value, one row each: read at a glance, one short line per fact. */
export function Rows({ label, rows }: { label: string; rows: [ReactNode, ReactNode][] }) {
  return (
    <table className="dl" aria-label={label}>
      <tbody>
        {rows.map(([k, v], i) => (
          <tr key={i}>
            <th scope="row">{k}</th>
            <td>{v}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

/**
 * Where the documentation says more: a page of docs/ in the repository the
 * hub is built from, named as text. The interface links to no other origin.
 */
export function DocRef({ page, section }: { page: string; section: string }) {
  return (
    <span className="doc">
      <code>docs/{page}</code>, “{section}”
    </span>
  );
}

/**
 * The commands that check the same thing with the standard tools alone.
 * Each is one line of fixed text; text that an agent reported goes in only
 * through lib/commands, which admits an address or a host name and nothing
 * else. A command with a line break or a control character is not shown.
 */
export function CheckWithout({ commands, title = "Check without minosd, with your own talosconfig and kubeconfig" }: { commands: string[]; title?: string }) {
  return (
    <div className="check">
      <h3>
        <Icon name="terminal" />
        {title}
      </h3>
      {/* Commands are data, not words the console says (data-cmd, as Cmds marks them). */}
      <pre className="code" data-cmd>
        {commands
          .filter((c) => !hasControl(c))
          .map((c) => (
            <span key={c}>
              <span className="p">$ </span>
              {c}
              {"\n"}
            </span>
          ))}
      </pre>
    </div>
  );
}

/** The empty state of a filtered list: what was looked for, and a way back to the whole list. */
export function NoMatch(p: { things: string; filter: { q: string; setText(text: string): void; apply(text: string): void } }) {
  return (
    <>
      No {p.things} match "{p.filter.q}".{" "}
      <button
        type="button"
        className="lk"
        onClick={() => {
          p.filter.setText("");
          p.filter.apply("");
        }}
      >
        Clear
      </button>
    </>
  );
}

/** A small button that copies text, saying "Copied" for a moment after. */
export function CopyText({ text, label }: { text: string; label: string }) {
  const [done, setDone] = useState(false);
  return (
    <button
      type="button"
      className="btn sm ghost copy"
      aria-label={label}
      title={done ? "Copied" : label}
      onClick={(e) => {
        // The row opens nothing on a copy.
        e.stopPropagation();
        void navigator.clipboard?.writeText(text).then(
          () => {
            setDone(true);
            setTimeout(() => setDone(false), 1500);
          },
          () => undefined,
        );
      }}
    >
      <Icon name={done ? "check" : "copy"} />
    </button>
  );
}
