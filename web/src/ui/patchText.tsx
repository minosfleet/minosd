// The text of patches or of a whole configuration in the editor, with the
// hub's validation shown in it: each problem as a wave under its line with
// its message, and its line's number marked by its worst severity. Only the
// two screens that edit a text import it, so the editor loads with them
// alone.

import { useMemo, type RefObject } from "react";

import { reasonWords } from "../lib/intent";
import { YamlEditor, type EditorHandle, type LineProblem } from "./editor";
import { newestLine } from "./fieldCompletion";
import { kindOf, type Validation } from "./validation";

export type { EditorHandle } from "./editor";

export function PatchText({
  area,
  value,
  onChange,
  onKeyDown,
  v,
  rows = 22,
  label = "Patches, YAML",
  focus = false,
  whole = false,
  talosVersions = [],
}: {
  area: RefObject<EditorHandle | null>;
  value: string;
  onChange(v: string): void;
  onKeyDown?(e: KeyboardEvent): void;
  v: Validation;
  rows?: number;
  label?: string;
  focus?: boolean;
  /** A text of the whole form: values the machine keeps are badges, and guarded. */
  whole?: boolean;
  /** The cluster's Talos versions: the fields of the newest line complete in the text. */
  talosVersions?: readonly string[];
}) {
  const problems = useMemo<LineProblem[]>(() => {
    if (v.state === "done") {
      return v.result.problems.flatMap((p) => (p.line ? [{ line: p.line, severity: p.severity === "error" ? "error" : "warning", message: `${kindOf(p.kind)}, Talos ${p.talos}: ${p.message}` }] : []));
    }
    if (v.state === "refused") {
      return v.parts.map((p) => ({ line: p.line, severity: "error", message: `refused: ${reasonWords(p.reason)}` }));
    }
    return [];
  }, [v]);
  const talos = useMemo(() => newestLine(talosVersions), [talosVersions]);
  return <YamlEditor area={area} value={value} onChange={onChange} onKeyDown={onKeyDown} problems={problems} rows={rows} label={label} focus={focus} kept={whole} talos={talos} />;
}
