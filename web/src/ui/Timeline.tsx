// A timeline of changes: what the agents observed changing, newest first by
// default, paged by the server. Its ends are said out loud (lib/timeline):
// where the agent did not watch, the timeline shows a marker instead of
// leaving an empty stretch that would read as "nothing changed".

import { useCallback, useMemo, type ReactNode } from "react";

import { getListChangesQueryKey, listChanges } from "../api/gen/minosd";
import { ChangeSort, type Change, type ListChangesParams } from "../api/gen/minosd.schemas";
import { ago, utc, utcShort } from "../lib/format";
import { membershipWords } from "../lib/membership";
import { shownValue } from "../lib/value";
import type { Marker } from "../lib/timeline";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { VirtualTable, type Column } from "../table/VirtualTable";
import { CopyText, Value } from "./bits";
import { ClusterLink, MachineLink } from "./names";
import { SHORT_AGO_WIDTH } from "../table/widths";

const PAGE = 100;

export const changeSorts: readonly string[] = Object.values(ChangeSort);

export function MarkerLine({ m }: { m: Marker }) {
  return (
    <div className={`gap ${m.tone}`} role="note">
      <Icon name={m.tone === "warn" ? "triangle-alert" : "clock"} />
      <b>{m.title}</b>
      <span>{m.text}</span>
    </div>
  );
}

export function Timeline(p: {
  label: string;
  params: Omit<ListChangesParams, "pageSize" | "cursor" | "sort">;
  sort: ChangeSort;
  onSort(sort: string): void;
  /** The marker where the timeline's newest end is, and where its oldest is. */
  newest?: Marker | undefined;
  oldest?: Marker | undefined;
  /** Show the cluster of each change (the fleet's timeline). */
  clusterNames?: Map<string, string> | undefined;
  showCluster?: boolean;
  /** Leave out the machine of each change (a machine's own timeline). */
  hideMachine?: boolean;
  hostnames?: Map<string, string>;
  height: string;
  enabled?: boolean;
  /** What the table says while it is not enabled. */
  disabledText?: ReactNode;
  empty: ReactNode;
  keyboard?: boolean;
  onLoaded?(n: number, more: boolean): void;
}) {
  const now = useNow();
  const { params, sort } = p;
  const key = JSON.stringify(params);
  const query = useMemo(() => ({ ...(JSON.parse(key) as typeof params), sort }), [key, sort]);
  const fetchPage = useCallback(
    (cursor: string | undefined, signal: AbortSignal) => listChanges({ ...query, pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal }),
    [query],
  );
  const { clusterNames, showCluster, hideMachine, hostnames } = p;
  const columns = useMemo<Column<Change>[]>(
    () => [
      {
        id: "when",
        header: "When",
        width: SHORT_AGO_WIDTH,
        sort: "observedAt",
        cell: (c) => (
          <>
            <span className="mono" title={utc(c.observedAt)}>
              {utcShort(c.observedAt)}
            </span>{" "}
            <span className="dim">· {ago(c.observedAt, now)}</span>
          </>
        ),
      },
      ...(showCluster ? [{ id: "cluster", header: "Cluster", width: "140px", cell: (c: Change) => <ClusterLink id={c.clusterId} names={clusterNames} /> }] : []),
      ...(hideMachine
        ? []
        : [
            {
              id: "machine",
              header: "Machine",
              width: "190px",
              cell: (c: Change) =>
                // A machine that left has no page: its name as it was then.
                c.membership?.event === "left" ? (
                  <span>{c.membership.hostname}</span>
                ) : c.machineId ? (
                  <MachineLink id={c.machineId} {...(hostnames ? { hostnames } : {})} />
                ) : (
                  <span className="dim">whole cluster</span>
                ),
            },
          ]),
      {
        id: "path",
        header: "Path",
        min: "220px",
        cell: (c) =>
          c.membership ? (
            <span>{membershipWords(c.membership)}</span>
          ) : (
            <span className="pathcell">
              <span className="mono cut" title={c.path} data-full={c.path.length > 24 ? c.path : undefined}>
                {c.path}
              </span>
              <CopyText text={c.path} label="Copy the path" />
            </span>
          ),
      },
      { id: "kind", header: "Change", width: "88px", cell: (c) => c.kind },
      { id: "values", header: "Before → After", width: "240px", cell: (c) => <Values c={c} /> },
    ],
    [now, showCluster, hideMachine, clusterNames, hostnames],
  );
  const newestFirst = sort === "-observedAt";
  const top = newestFirst ? p.newest : p.oldest;
  const bottom = newestFirst ? p.oldest : p.newest;
  return (
    <>
      {/* Always one line tall, so that nothing moves when a marker arrives. */}
      <div className="gaps">
        {top ? (
          <MarkerLine m={top} />
        ) : (
          <div className="gap plain">
            <Icon name="history" />
            <span>
              {newestFirst ? "Newest first." : "Oldest first."} Old and new values are shown only for allow-listed paths; every other value stays in the
              cluster.
            </span>
          </div>
        )}
      </div>
      <VirtualTable
        label={p.label}
        queryKey={[...getListChangesQueryKey(query)]}
        fetchPage={fetchPage}
        enabled={p.enabled ?? true}
        disabledText={p.disabledText}
        columns={columns}
        rowKey={(c) => c.id}
        sort={sort}
        onSort={p.onSort}
        height={p.height}
        empty={p.empty}
        endRow={bottom ? <MarkerLine m={bottom} /> : undefined}
        keyboard={p.keyboard ?? true}
        {...(p.onLoaded ? { onLoaded: p.onLoaded } : {})}
      />
    </>
  );
}

/**
 * A change's old and new value in one cell. Values known only by a keyed
 * digest stay in the cluster: two of them say so once.
 */
function Values({ c }: { c: Change }) {
  if (c.membership) {
    return <span className="dim">—</span>;
  }
  const hasBefore = c.kind !== "added";
  const hasAfter = c.kind !== "removed";
  const hidden = (v: Change["before"]) => shownValue(v).kind === "digest";
  if ((!hasBefore || hidden(c.before)) && (!hasAfter || hidden(c.after))) {
    return <Value v={hasAfter ? c.after : c.before} digestWord="stays in cluster" />;
  }
  return (
    <span className="vals">
      {hasBefore ? <Value v={c.before} digestWord="stays in cluster" /> : <span className="dim">—</span>}
      <span className="dim"> → </span>
      {hasAfter ? <Value v={c.after} digestWord="stays in cluster" /> : <span className="dim">—</span>}
    </span>
  );
}
