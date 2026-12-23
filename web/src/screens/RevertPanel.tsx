// "Revert…" on an apply of the cluster's History tab: a right-side panel
// that asks the hub for a dry run of the revert, lists what the new version
// would remove, restore, stop naming or leave on the machines, and asks the
// owner to choose for every path whose earlier value the hub does not know.
// "Make the new version" sends the same request with the choices; the new
// version is then applied on the Intent tab as any, never from here. A part
// of the History tab, loaded when first opened.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { getGetClusterIntentQueryOptions, getListClusterHistoryQueryKey, revertClusterIntent } from "../api/gen/minosd";
import type { Cluster, IntentRevert, IntentRevertAction, IntentRevertChoice, IntentRevertChoiceAction, IntentRevertPath, IntentRevertProblem } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { plural } from "../lib/format";
import { Dialog } from "../ui/Dialog";

/** The groups of the panel, in the order shown. */
const groups: [IntentRevertAction, string, string][] = [
  ["remove", "Removed", "The reverted version added it; no machine had it before."],
  ["restore", "Restored", "The earlier version's value comes back."],
  ["unset", "No longer set", "Goes back to what another part sets there, or to Talos's default."],
  ["unnamed", "Not named any more", "Nothing is removed."],
  ["documentAdded", "Kept on machines", "A document the reverted version added stays: remove it with talosctl."],
  ["unknown", "Unknown", "Its value before is not known: choose."],
];

const refusals: Record<string, string> = {
  targetChanged: "the reverted version changed a patch's target: revert it by hand",
  choiceNotAsked: "a choice names a path that is not unknown",
  choiceMissing: "a path has no choice",
  valueNotWritable: "the value cannot stand at its path",
  unreadable: "this hub refuses a kept text of these versions",
  applyOpen: "the apply has not ended",
  noEarlierVersion: "the hub knows of no other version the machines held before this apply, applied or imported. Change the values in the configuration, then apply it",
  textRefused: "the hub refuses the new text",
  notConfirmed: "no machine was changed by this apply",
  notLatest: "a later version exists: revert it first",
  notRemovable: "a map or a list cannot be removed: leave it or write a value",
  describedCluster: "the cluster has a description: revert in the description's files and push them",
  otherForm: "the version before was not saved as settings: edit the text or a layer, or save a new import",
  otherContract: "the version before stands on another Talos base: going back would change its values too. Edit the text or a layer instead",
  otherMachines: "the version before did not cover every machine this one does, or named them another way, so what each held is not known: edit the text or a layer instead",
};

type Choice = { action: IntentRevertChoiceAction; value: string };

const keyOf = (p: { layerId?: string; document: string; path: string }) => `${p.layerId ?? ""}\u0000${p.document}\u0000${p.path}`;

/**
 * What the machines end with, a line per path, the layers joined: a path the
 * base restores is back where a layer stops naming it too, and a path only
 * a layer named stays on that layer's machines, since nothing removes it.
 * The groups above list the paths per text; this says the sum of them.
 */
export function onMachines(paths: readonly IntentRevertPath[], earlier: number): string[] {
  const where = (x: IntentRevertPath) => `${x.document} ${x.path}`;
  const same = (a: IntentRevertPath, b: IntentRevertPath) => a.document === b.document && a.path === b.path;
  const out: string[] = [];
  for (const x of paths) {
    const layersUnnamed = paths.filter((y) => y.layerId && y.action === "unnamed" && same(x, y)).map((y) => y.layerId as string);
    if (!x.layerId && x.action === "restore") {
      out.push(`${where(x)}: back to version ${earlier}'s value on every machine${layersUnnamed.length ? `, the machines of layer ${layersUnnamed.join(", ")} too` : ""}.`);
    } else if (x.action === "remove") {
      out.push(`${where(x)}: removed from the machines${x.layerId ? ` of layer ${x.layerId}` : ""}.`);
    } else if (x.layerId && x.action === "restore") {
      out.push(`${where(x)}: back to version ${earlier}'s value on the machines of layer ${x.layerId}.`);
    } else if (x.action === "unnamed") {
      const base = paths.find((y) => !y.layerId && same(x, y) && (y.action === "restore" || y.action === "remove"));
      if (x.layerId && base) {
        continue; // said with the base's line
      }
      out.push(`${where(x)}: stays as it is on ${x.layerId ? `the machines of layer ${x.layerId}` : "every machine"}; nothing removes it.`);
    } else if (x.action === "unset") {
      out.push(`${where(x)}: no longer set${x.layerId ? ` by layer ${x.layerId}` : ""}: back to what another part sets, or to Talos's default.`);
    } else if (x.action === "documentAdded") {
      out.push(`${x.document}: stays on the machines.`);
    }
  }
  return out;
}

/** A refused revert in plain words, with the path it is about. */
export function refusalText(e: unknown): string {
  if (!(e instanceof ApiError)) {
    return failure(e);
  }
  const p = e.problem as IntentRevertProblem | undefined;
  const why = p?.revertRefusal ? (refusals[p.revertRefusal] ?? p.revertRefusal) : failure(e);
  const where = p?.path ? ` at ${p.document ? `${p.document} ` : ""}${p.path}` : "";
  const layer = p?.layerId ? ` in layer ${p.layerId}` : "";
  const parts = p?.refused?.length ? ` (${p.refused.map((r) => `line ${r.line}${r.path ? ` ${r.path}` : ""}: ${r.reason}`).join("; ")})` : "";
  return `${why}${where}${layer}${parts}`;
}

export default function RevertPanel(p: { c: Cluster; requestId: string; version?: number; onClose(): void }) {
  const [choices, setChoices] = useState<Record<string, Choice>>({});
  const title = `Revert the apply of version ${p.version ?? "…"}`;
  return (
    <Dialog title={title} panel onClose={p.onClose} keep={Object.keys(choices).length ? "Your choices are not used yet. Close with ✕ to drop them." : undefined}>
      <Body {...p} choices={choices} onChoices={setChoices} />
    </Dialog>
  );
}

function Body({ c, requestId, onClose, choices, onChoices }: { c: Cluster; requestId: string; onClose(): void; choices: Record<string, Choice>; onChoices(f: (cur: Record<string, Choice>) => Record<string, Choice>): void }) {
  const client = useQueryClient();
  const navigate = useNavigate();
  const intent = useQuery({ ...getGetClusterIntentQueryOptions(c.id), staleTime: 0, retry: false });
  const etag = intent.data?.etag;
  const dry = useQuery({
    queryKey: ["revert", c.id, requestId, etag],
    queryFn: ({ signal }) => revertClusterIntent(c.id, { applyRequestId: requestId, dryRun: true }, { headers: { "If-Match": `"${etag}"` }, signal }),
    enabled: etag !== undefined,
    retry: false,
    staleTime: Infinity,
    gcTime: 0,
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const moved = (e: unknown) => e instanceof ApiError && e.status === 412;
  const readAgain = async () => {
    setError(null);
    await intent.refetch();
    await client.invalidateQueries({ queryKey: ["revert", c.id, requestId] });
  };

  const r: IntentRevert | undefined = dry.data;
  const unknown = r?.paths.filter((x) => x.action === "unknown") ?? [];
  const missing = unknown.filter((x) => {
    const ch = choices[keyOf(x)];
    return !ch || (ch.action === "value" && !ch.value.trim());
  }).length;

  const make = async () => {
    if (!r || busy || missing || etag === undefined) {
      return;
    }
    setBusy(true);
    setError(null);
    // Only the paths this dry run calls unknown get a choice: any other is refused.
    const sent: IntentRevertChoice[] = unknown.map((x) => {
      const ch = choices[keyOf(x)] as Choice;
      return { ...(x.layerId ? { layerId: x.layerId } : {}), document: x.document, path: x.path, action: ch.action, ...(ch.action === "value" ? { value: ch.value } : {}) };
    });
    try {
      await revertClusterIntent(c.id, { applyRequestId: requestId, choices: sent }, { headers: { "If-Match": `"${etag}"` } });
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
      await client.invalidateQueries({ queryKey: getListClusterHistoryQueryKey(c.id) });
      onChoices(() => ({}));
      onClose();
      navigate(`/clusters/${encodeURIComponent(c.id)}/intent`);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };

  const failed = error ?? intent.error ?? dry.error;
  return (
    <div className="pw">
      <div className="pb">
        <div className="sb wz solo">
          {!r && !failed && <p className="dim">Reading what the revert would do…</p>}
          {r && (
            <p>
              Makes the new version from version {r.earlierVersion}, the last one the machines held before, then you apply it as usual.{" "}
              {r.paths.length === 0 && "Nothing else differs."}
            </p>
          )}
          {r && onMachines(r.paths, r.earlierVersion).length > 0 && (
            <div className="wcmd">
              <h3>On the machines</h3>
              <ul className="how">
                {onMachines(r.paths, r.earlierVersion).map((line) => (
                  <li key={line}>{line}</li>
                ))}
              </ul>
            </div>
          )}
          {r &&
            groups.map(([action, word, hint]) => {
              const ps = r.paths.filter((x) => x.action === action);
              return ps.length ? (
                <div className="wcmd" key={action}>
                  <h3>
                    {word} <span className="dim">{plural(ps.length, "path")}</span>
                  </h3>
                  <p className="fhint">{hint}</p>
                  <ul className="how">
                    {ps.map((x) => (
                      <PathLine key={keyOf(x)} x={x} choice={action === "unknown" ? choices[keyOf(x)] : undefined} onChoice={action === "unknown" ? (ch) => onChoices((cur) => ({ ...cur, [keyOf(x)]: ch })) : undefined} />
                    ))}
                  </ul>
                </div>
              ) : null;
            })}
          {failed ? (
            moved(failed) ? (
              <p className="ferr" role="alert">
                The intent changed meanwhile.{" "}
                <button type="button" className="lnk" onClick={() => void readAgain()}>
                  Read it again
                </button>
              </p>
            ) : (
              <p className="ferr" role="alert">
                Not made: {refusalText(failed)}.
              </p>
            )
          ) : (
            r && missing > 0 && <p className="fhint">Choose for {plural(missing, "unknown path")}.</p>
          )}
        </div>
      </div>
      <div className="df acts">
        <span className="sp" />
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <button type="button" className="btn primary" disabled={!r || busy || missing > 0} onClick={() => void make()}>
          Make the new version
        </button>
      </div>
    </div>
  );
}

function PathLine({ x, choice, onChoice }: { x: IntentRevertPath; choice?: Choice; onChoice?(c: Choice): void }) {
  const group = useId();
  const where = `${x.document} ${x.path}`;
  return (
    <li>
      <div>
        <code data-row>{where}</code>
        {x.layerId && (
          <span className="dim">
            {" "}
            in layer <span data-row>{x.layerId}</span>
          </span>
        )}
        {onChoice && (
          <div className="f">
            <div className="seg2" role="radiogroup" aria-label={`For ${where}`}>
              {(
                [
                  ["leave", "Leave as it is"],
                  ["remove", "Remove"],
                  ["value", "Write a value"],
                ] as [IntentRevertChoiceAction, string][]
              ).map(([a, w]) => (
                <label key={a}>
                  <input type="radio" name={group} checked={choice?.action === a} onChange={() => onChoice({ action: a, value: choice?.value ?? "" })} />
                  {w}
                </label>
              ))}
            </div>
            {choice?.action === "value" && (
              <input
                className="filter plain mono"
                aria-label={`Value at ${where}`}
                placeholder="YAML"
                value={choice.value}
                onChange={(e) => onChoice({ action: "value", value: e.target.value })}
                autoComplete="off"
                spellCheck={false}
              />
            )}
          </div>
        )}
      </div>
    </li>
  );
}
