// "Revert…" on an apply of the cluster's History tab: a right-side panel
// that asks the hub for a dry run of the revert and lists what the new
// version would restore or no longer set. "Make the new version" sends the
// same request; the new version is then applied on the Configuration page
// as any, never from here. A part of the History tab, loaded when first
// opened.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { getGetClusterIntentQueryOptions, getListClusterHistoryQueryKey, revertClusterIntent } from "../api/gen/minosd";
import type { Cluster, IntentRevert, IntentRevertAction, IntentRevertPath, IntentRevertProblem } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { plural } from "../lib/format";
import { Dialog } from "../ui/Dialog";

/** The groups of the panel, in the order shown. */
const groups: [IntentRevertAction, string, string][] = [
  ["restore", "Restored", ""],
  ["unset", "No longer set", "Another patch or the Talos default applies."],
];

const refusals: Record<string, string> = {
  targetChanged: "this version changed where a patch applies. Edit the patch instead",
  unreadable: "one of the versions is invalid. Edit the configuration instead",
  applyOpen: "the apply is still in progress",
  noEarlierVersion: "no earlier version to restore. Edit the configuration instead",
  textRefused: "the restored configuration is invalid",
  notConfirmed: "this apply changed no machines",
  notLatest: "a later version exists: revert it first",
  describedCluster: "the configuration is managed by files. Revert the files and push them",
  otherForm: "the previous version uses an old format. Edit the configuration instead",
  otherContract: "the previous version uses another Talos defaults version. Edit the configuration instead",
  otherMachines: "the previous version has different machines. Edit the configuration instead",
};

const keyOf = (p: { layerId?: string; document: string; path: string }) => `${p.layerId ?? ""}\u0000${p.document}\u0000${p.path}`;

/** What the machines end with once the new version is applied, a line per path. */
export function onMachines(paths: readonly IntentRevertPath[], earlier: number): string[] {
  return paths.map((x) => {
    const where = `${x.document} ${x.path}`;
    if (x.action === "unset") {
      return `${where}: another patch or the Talos default applies`;
    }
    return `${where}: restored from version ${earlier}${x.layerId ? ` (patch ${x.layerId})` : " on all machines"}`;
  });
}

/** A refused revert in plain words, with the path it is about. */
export function refusalText(e: unknown): string {
  if (!(e instanceof ApiError)) {
    return failure(e);
  }
  const p = e.problem as IntentRevertProblem | undefined;
  const why = p?.revertRefusal ? (refusals[p.revertRefusal] ?? p.revertRefusal) : failure(e);
  const where = p?.path ? ` at ${p.document ? `${p.document} ` : ""}${p.path}` : "";
  const layer = p?.layerId ? ` in patch ${p.layerId}` : "";
  return `${why}${where}${layer}`;
}

export default function RevertPanel(p: { c: Cluster; requestId: string; version?: number; onClose(): void }) {
  return (
    <Dialog title={`Revert version ${p.version ?? "…"}`} panel onClose={p.onClose}>
      <Body {...p} />
    </Dialog>
  );
}

function Body({ c, requestId, onClose }: { c: Cluster; requestId: string; onClose(): void }) {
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
  const make = async () => {
    if (!r || busy || etag === undefined) {
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await revertClusterIntent(c.id, { applyRequestId: requestId }, { headers: { "If-Match": `"${etag}"` } });
      await client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/intent`) });
      await client.invalidateQueries({ queryKey: getListClusterHistoryQueryKey(c.id) });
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
          {!r && !failed && <p className="dim">Loading preview…</p>}
          {r && (
            <p>
              Restores version {r.earlierVersion} as a new version. Apply it afterwards.{" "}
              {r.paths.length === 0 && "No changes."}
            </p>
          )}
          {r && onMachines(r.paths, r.earlierVersion).length > 0 && (
            <div className="wcmd">
              <h3>Changes on machines</h3>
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
                    {word} <span className="dim">{plural(ps.length, "field")}</span>
                  </h3>
                  {hint && <p className="fhint">{hint}</p>}
                  <ul className="how">
                    {ps.map((x) => (
                      <PathLine key={keyOf(x)} x={x} />
                    ))}
                  </ul>
                </div>
              ) : null;
            })}
          {failed &&
            (moved(failed) ? (
              <p className="ferr" role="alert">
                The configuration changed.{" "}
                <button type="button" className="lnk" onClick={() => void readAgain()}>
                  Reload
                </button>
              </p>
            ) : (
              <p className="ferr" role="alert">
                Couldn&apos;t revert: {refusalText(failed)}.
              </p>
            ))}
        </div>
      </div>
      <div className="df acts">
        <span className="sp" />
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <button type="button" className="btn primary" disabled={!r || busy} onClick={() => void make()}>
          {intent.data ? `Save as version ${intent.data.version + 1}` : "Save as new version"}
        </button>
      </div>
    </div>
  );
}

function PathLine({ x }: { x: IntentRevertPath }) {
  return (
    <li>
      <code data-row>{`${x.document} ${x.path}`}</code>
      {x.layerId && (
        <span className="dim">
          {" "}
          in patch <span data-row>{x.layerId}</span>
        </span>
      )}
    </li>
  );
}
