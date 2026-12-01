// Parts of a cluster's and a machine's pages (ADR 0088). "Check it from a terminal": the commands that read the same
// thing with the owner's own talosconfig and kubeconfig, without minosd, one
// line each with its copy button. Each is fixed text; text an agent reported
// goes in only through lib/commands, which admits an address or a host name
// and nothing else, and a line with a control character is not shown. The
// lines are marked data-cmd: commands are data, not words the console says.

import { useState } from "react";
import { Link } from "react-router";

import type { Machine } from "../api/gen/minosd.schemas";

import { hasControl } from "../lib/commands";
import { Icon } from "../shell/icons";

/** The command lines, each with a copy button. */
export function Cmds({ commands, label = "Commands" }: { commands: string[]; label?: string }) {
  return (
    <ul className="cmds" aria-label={label}>
      {commands
        .filter((c) => !hasControl(c))
        .map((c) => (
          <li key={c} className="cmdrow">
            <pre className="code" data-cmd>
              <span className="p">$ </span>
              {c}
            </pre>
            <CopyLine text={c} />
          </li>
        ))}
    </ul>
  );
}

function CopyLine({ text }: { text: string }) {
  const [done, setDone] = useState(false);
  return (
    <button
      type="button"
      className="btn sm"
      aria-label="Copy the command"
      title={done ? "Copied" : "Copy"}
      onClick={() =>
        void navigator.clipboard.writeText(text).then(
          () => {
            setDone(true);
            setTimeout(() => setDone(false), 1500);
          },
          () => undefined,
        )
      }
    >
      <Icon name={done ? "check" : "copy"} />
    </button>
  );
}

/** The heading of a block of commands, as the reference words it. */
export const TERMINAL = "Check it from a terminal";
export const TERMINAL_SUB = "your own talosconfig and kubeconfig, without minosd";

/** A table row tinted for a problem: red for a failure, amber for attention. */
export function rowTone(tone: string): string | undefined {
  return tone === "crit" ? "bad" : tone === "warn" ? "att" : undefined;
}

/** A machine by its address, the link to it, with its other addresses under it. */
export function Host({ m }: { m: Pick<Machine, "id" | "hostname" | "addresses"> }) {
  const other = m.addresses.filter((a) => a !== m.hostname);
  return (
    <span className="host">
      <Link className="mono" to={`/machines/${m.id}`}>
        {m.hostname}
      </Link>
      {other.length > 0 && <small className="mono">{other.join(", ")}</small>}
    </span>
  );
}
