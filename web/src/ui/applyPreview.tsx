// What an apply of the whole form changes on each machine, inside the
// Apply confirmation: the machines in the order the agent takes them, and
// the chosen machine's diff, read from the newest ready config import of
// the cluster (getConfigImportPreview). Without one, the owner reads the
// machines from here (createConfigImport). The diff holds the owner's
// text, so only operators see it, as the hub rules.
//
// The request names the import shown (configImportId): the agent checks
// each machine against that read right before it changes it, and refuses
// one that is no longer as shown.

import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState, type ReactNode } from "react";

import { ApiError } from "../api/fetcher";
import { createConfigImport, getGetConfigImportPreviewQueryOptions, getListConfigImportsQueryKey, getListConfigImportsQueryOptions } from "../api/gen/minosd";
import type { ApplyPreviewed, Cluster, ConfigImport, ConfigImportConflict, ConfigImportPreview, ConfigImportProblem, Machine } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { warningPath } from "../lib/applyWarnings";
import { failureWords } from "../lib/configImport";
import { ago, plural } from "../lib/format";
import { unifiedRows } from "../lib/unified";
import { useNow } from "../lib/useNow";

import { diffPieces, YamlLine } from "./yaml";

/** How often an import being read is read again. */
const POLL_MS = 2000;

/** The most machines whose previews are read at once; past it, a machine's preview is read when it is chosen. */
const EAGER = 32;

const conflictWords: Partial<Record<ConfigImportConflict, string>> = {
  notReady: "The read is not ready.",
  notAvailable: "The read is gone. Read the machines again.",
  notWhole: "The intent is not of the whole form.",
  notCompared: "The agent has not compared this version on the machine in full yet.",
  machineNotRead: "The read did not reach this machine.",
  machineChanged: "The machine changed since the read, or was compared before it. Read the machines again.",
  lineNotManaged: "The machine runs a Talos line the manage mode does not change: the apply leaves it.",
};

/** The words of a preview that was refused. */
export function previewRefused(e: unknown): string {
  if (e instanceof ApiError && e.status === 409) {
    const p = e.problem as ConfigImportProblem | undefined;
    const w = p?.conflict && conflictWords[p.conflict];
    if (w) {
      return w;
    }
  }
  return failure(e);
}

/** The newest import of a cluster that is worth showing: one being read, or a ready one not yet dropped. */
export function currentImport(items: readonly ConfigImport[] | undefined, now: number): ConfigImport | undefined {
  const newest = items?.[0];
  if (!newest) {
    return undefined;
  }
  if (newest.state === "ready" && newest.expiresAt && Date.parse(newest.expiresAt) <= now) {
    return undefined;
  }
  return newest;
}

/** The block: the read, then the machines and the chosen one's diff. */
export function WholeChanges({
  c,
  version,
  machines,
  onRead,
  onPreviewed,
}: {
  c: Cluster;
  version: number;
  machines: readonly Machine[];
  onRead(id: string | undefined): void;
  onPreviewed(p: ApplyPreviewed[]): void;
}) {
  const client = useQueryClient();
  const now = useNow();
  const key = useRef("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const list = useQuery({
    ...getListConfigImportsQueryOptions(c.id, { sort: "-createdAt", pageSize: 5 }),
    refetchInterval: (q) => (q.state.data?.items[0] && (q.state.data.items[0].state === "pending" || q.state.data.items[0].state === "reading") ? POLL_MS : false),
  });
  const imp = currentImport(list.data?.items, now);
  // The read the request is bound to: the one shown, once it is ready.
  const bound = imp?.state === "ready" ? imp.id : undefined;
  useEffect(() => onRead(bound), [bound, onRead]);
  const read = async () => {
    if (busy) {
      return;
    }
    setBusy(true);
    setError("");
    key.current ||= crypto.randomUUID();
    try {
      await createConfigImport(c.id, {}, { headers: { "Idempotency-Key": key.current } });
      key.current = "";
      await client.invalidateQueries({ queryKey: getListConfigImportsQueryKey(c.id) });
    } catch (e) {
      setError(failure(e));
    } finally {
      setBusy(false);
    }
  };
  const allowed = c.attachment.configImport === "allowed";
  const readButton = (label: string) => (
    <button type="button" className="btn sm" disabled={busy || !allowed} onClick={() => void read()}>
      {label}
    </button>
  );

  let body;
  if (list.isPending) {
    body = <p className="note dim">Loading…</p>;
  } else if (list.isError) {
    body = <p className="note stale">The reads were not listed: {failure(list.error)}.</p>;
  } else if (imp && (imp.state === "pending" || imp.state === "reading")) {
    body = <p className="note dim">The agent is reading the machines…</p>;
  } else if (imp?.state === "ready") {
    body = <Machines c={c} imp={imp} version={version} machines={machines} again={readButton("Read again")} now={now} onPreviewed={onPreviewed} />;
  } else {
    body = (
      <div className="pv-none">
        <p>To see what changes on each machine, the agent reads the machines. Talos&apos;s secrets stay on them; the hub drops the read within an hour.</p>
        {imp?.state === "failed" && <p className="note stale">The last read ended: {(imp.failure && failureWords[imp.failure]) || imp.failure}</p>}
        {!allowed && <p className="note stale">{c.attachment.configImport === "forbidden" ? failureWords.importForbidden : failureWords.agentTooOld}</p>}
        <p>{readButton("Read the machines")}</p>
      </div>
    );
  }
  return (
    <section className="pv" aria-label="What changes on each machine">
      <h3>What changes on each machine</h3>
      {error && (
        <p className="note stale" role="alert">
          {error}
        </p>
      )}
      {body}
    </section>
  );
}

function Machines({
  c,
  imp,
  version,
  machines,
  again,
  now,
  onPreviewed,
}: {
  c: Cluster;
  imp: ConfigImport;
  version: number;
  machines: readonly Machine[];
  again: ReactNode;
  now: number;
  onPreviewed(p: ApplyPreviewed[]): void;
}) {
  const readIds = new Set(imp.machines.filter((m) => m.read).map((m) => m.machineId));
  const [chosen, setChosen] = useState<string | undefined>(undefined);
  const sel = chosen && machines.some((m) => m.id === chosen) ? chosen : machines.find((m) => readIds.has(m.id))?.id;
  const eager = machines.length <= EAGER;
  const previews = useQueries({
    queries: machines.map((m) => ({
      ...getGetConfigImportPreviewQueryOptions(c.id, imp.id, m.id),
      enabled: readIds.has(m.id) && (eager || m.id === sel),
      retry: false,
    })),
  });
  // The previews shown, as the request echoes them: the hub refuses it when
  // a machine is no longer compared as its preview was given on. The data
  // on screen counts whatever the last refetch did: a failed one keeps the
  // old preview shown, and its digest goes, to be refused. As a string, so
  // that a refetch giving the same previews changes nothing.
  const seenKey = previews
    .flatMap((q) => (q.data && q.data.importId === imp.id && q.data.intentVersion === version ? [`${q.data.machineId}=${q.data.previewDigest}`] : []))
    .join(",");
  useEffect(
    () =>
      onPreviewed(
        seenKey
          ? seenKey.split(",").map((x) => {
              const [machineId = "", previewDigest = ""] = x.split("=");
              return { machineId, previewDigest };
            })
          : [],
      ),
    [seenKey, onPreviewed],
  );
  useEffect(() => () => onPreviewed([]), [onPreviewed]);
  const at = machines.findIndex((m) => m.id === sel);
  const shown = at >= 0 ? previews[at] : undefined;
  return (
    <>
      <p className="fhint">
        Read {ago(imp.readAt, now)}. A machine changed since this read is not changed: read again to see it. {again}
      </p>
      <div className="pv-cols">
        <div className="pv-side" role="listbox" aria-label="Machines, in order">
          {machines.map((m, i) => {
            const q = previews[i];
            const notRead = !readIds.has(m.id);
            return (
              <button key={m.id} type="button" role="option" aria-selected={m.id === sel} className={m.id === sel ? "on" : ""} disabled={notRead} onClick={() => setChosen(m.id)}>
                <span title={m.hostname}>
                  {i + 1} · {m.hostname}
                </span>
                <span className="dim small">{notRead ? "not read" : q?.data ? summary(q.data) : q?.isError ? "no diff" : ""}</span>
              </button>
            );
          })}
        </div>
        <div className="pv-main">
          {!shown || shown.isPending ? (
            <p className="note dim">{sel ? "Loading…" : "No machine was read."}</p>
          ) : shown.isError ? (
            <p className="note stale">{previewRefused(shown.error)}</p>
          ) : (
            <Diff p={shown.data} version={version} />
          )}
        </div>
      </div>
    </>
  );
}

function summary(p: ConfigImportPreview): string {
  if (!p.diff) {
    return "no change";
  }
  return `+${p.added} −${p.removed}${p.warnings.length ? ` · ${p.warnings.length} ⚠` : ""}`;
}

function Diff({ p, version }: { p: ConfigImportPreview; version: number }) {
  if (p.intentVersion !== version) {
    return <p className="note stale">This read is of version {p.intentVersion}, not {version}. Close and open the apply again.</p>;
  }
  if (!p.diff) {
    return <p className="note dim">Nothing changes on this machine: it is passed over.</p>;
  }
  const rows = unifiedRows(p.diff);
  const pieces = diffPieces(rows);
  return (
    <>
      <p className="fhint">
        {plural(p.removed, "line")} removed, {plural(p.added, "line")} added. Talos&apos;s secrets are not shown.
      </p>
      {p.warnings.length > 0 && (
        <ul className="pv-warn" aria-label="The warnings of this machine">
          {p.warnings.map((w) => {
            const at = p.paths.filter((x) => x.warnings.includes(w)).map(warningPath);
            return (
              <li key={w}>
                ⚠ <code>{w}</code>
                {at.length > 0 && (
                  <span className="mono dim">
                    {" "}
                    {at.slice(0, 3).join(", ")}
                    {at.length > 3 && ` and ${at.length - 3} more`}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
      <div className="src" role="group" aria-label="The machine's configuration against the result" tabIndex={0} data-row>
        {rows.map((r, i) =>
          r.op === "@" ? (
            <div key={i} className="hunk">
              <span className="no" />
              <span className="mk" />
              <span>{r.text}</span>
            </div>
          ) : (
            <div key={i} className={r.op === "-" ? "del" : r.op === "+" ? "add" : undefined}>
              <span className="no">{r.no}</span>
              <span className="mk">{r.op === "-" ? "−" : r.op === "+" ? "+" : ""}</span>
              <span>
                <YamlLine pieces={pieces[i] ?? []} />
              </span>
            </div>
          ),
        )}
      </div>
    </>
  );
}
