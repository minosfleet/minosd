// What a cluster's intent screens share: every machine's report, read page
// by page, the block of one machine's report, and the line that says how
// one part of the intent (its text, or a layer) stands.

import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";

import { ApiError } from "../api/fetcher";
import {
  getGetClusterIntentQueryOptions,
  getGetMachineIntentReportQueryOptions,
  getListIntentPathsQueryKey,
  getListIntentLayersQueryKey,
  getListIntentLayersQueryOptions,
  getListIntentPathsQueryOptions,
  getListIntentReportsQueryKey,
  listIntentLayers,
  listIntentPaths,
  listIntentReports,
} from "../api/gen/minosd";
import type { ClusterIntent, IntentPathState, IntentReport } from "../api/gen/minosd.schemas";
import { ago, count } from "../lib/format";
import { states } from "../lib/intent";
import { type PartPath, type PartState, worse } from "../lib/layers";
import { useNow } from "../lib/useNow";
import { Status } from "./bits";

const PAGE = 200;
const MAX_PAGES = 5;

/** Every page of a list of the hub, at most MAX_PAGES of PAGE (1,000 items, the contract's bound of paths); partial when there are more. */
async function readAll<T>(page: (cursor: string | undefined) => Promise<{ items: T[]; nextCursor?: string }>): Promise<{ items: T[]; partial: boolean }> {
  const items: T[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < MAX_PAGES; i++) {
    const p = await page(cursor);
    items.push(...p.items);
    cursor = p.nextCursor;
    if (!cursor) {
      break;
    }
  }
  return { items, partial: Boolean(cursor) };
}

/** The reports of every machine of a cluster, at most 1,000; partial when there are more. */
export function useIntentReports(clusterId: string) {
  return useQuery({
    queryKey: [...getListIntentReportsQueryKey(clusterId, { pageSize: PAGE }), "all"],
    queryFn: ({ signal }) => readAll((cursor) => listIntentReports(clusterId, { pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal })),
  });
}

/** Every path of a cluster's intent (an intent names at most 1,000), with the hub's counts; with states, only the paths where a node is in one of them. */
export function useIntentPaths(clusterId: string, state?: IntentPathState[]) {
  const params = { pageSize: PAGE, ...(state ? { state } : {}) };
  return useQuery({
    queryKey: [...getListIntentPathsQueryKey(clusterId, params), "all"],
    queryFn: ({ signal }) => readAll((cursor) => listIntentPaths(clusterId, { ...params, ...(cursor ? { cursor } : {}) }, { signal })),
  });
}

/** Every targeted layer of a cluster's intent (a cluster has at most 100), in the order they take effect. */
export function useIntentLayers(clusterId: string) {
  return useQuery({
    queryKey: [...getListIntentLayersQueryKey(clusterId, { pageSize: PAGE }), "all"],
    queryFn: ({ signal }) => readAll((cursor) => listIntentLayers(clusterId, { pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal })),
  });
}

export type IntentRead =
  | { state: "loading" }
  | { state: "error"; message: string }
  | { state: "none" }
  | { state: "declared"; intent: ClusterIntent; stale: string };

/**
 * A cluster's intent. Its paths and its layers are read first: an intent
 * with a text names at least one path (a text with none is refused), one
 * without a text holds a layer, so two empty lists mean there is none, and
 * the intent itself is asked only then, so that a cluster without one is
 * not a 404 in every visit. A read of the layers that fails counts as none. One that goes between the two reads is a 404,
 * read as none. Once read, a later read that fails keeps what was read and
 * says so in stale.
 */
export function useIntent(clusterId: string): IntentRead {
  const paths = useQuery(getListIntentPathsQueryOptions(clusterId, { pageSize: 1 }));
  const layers = useQuery(getListIntentLayersQueryOptions(clusterId, { pageSize: 1 }));
  const some = Boolean(paths.data?.items.length) || Boolean(layers.data?.items.length);
  const known = Boolean(paths.data && (layers.data || layers.isError));
  const intent = useQuery({ ...getGetClusterIntentQueryOptions(clusterId), enabled: some });
  const gone = intent.error instanceof ApiError && intent.error.status === 404;
  if (intent.data && !gone && (some || !paths.data)) {
    const failed = intent.isError ? intent.error : paths.isError ? paths.error : null;
    return { state: "declared", intent: intent.data, stale: failed ? String(failed.message) : "" };
  }
  if (paths.isError && !paths.data) {
    return { state: "error", message: String(paths.error.message) };
  }
  if ((known && !some) || gone) {
    return { state: "none" };
  }
  if (intent.isError) {
    return { state: "error", message: String(intent.error.message) };
  }
  return { state: "loading" };
}

/**
 * One machine against its cluster's intent: a line per state with its
 * count and paths, an invalid path with the agent's validation message.
 * Nothing while the machine was never compared.
 */
export function MachineIntent({ machineId, clusterId }: { machineId: string; clusterId: string }) {
  const now = useNow();
  const q = useQuery(getGetMachineIntentReportQueryOptions(machineId));
  const r = q.data;
  if (!r || r.comparison === "none") {
    return null;
  }
  return (
    <>
      <h2 id="mi-h">
        Against the <Link to={`/clusters/${clusterId}/intent`}>intent</Link>
        <span className="sp" />
        <span className="dim">
          {r.comparison === "outdated" ? `older version ${r.intentVersion}` : `version ${r.intentVersion}`}
          {r.reportedAt ? `, ${ago(r.reportedAt, now)} ago` : ""}
        </span>
      </h2>
      <div className="body">
      <table className="dl" aria-labelledby="mi-h">
        <tbody>
          {[...states, ...unknownStates(r)].map((s) => {
            const paths = r.paths.filter((p) => p.state === s.state);
            return paths.length ? (
              <tr key={s.state}>
                <th scope="row">
                  <Status tone={s.tone} word={s.word} />
                </th>
                <td className="n">{paths.length}</td>
                <td>
                  {paths.map((p) => (
                    <span key={`${p.document} ${p.path}`} className="ip">
                      <span className="mono">{p.document === "v1alpha1" ? p.path : `${p.document}: ${p.path}`}</span>
                      {p.message && <span className="msg">{p.message}</span>}
                    </span>
                  ))}
                </td>
              </tr>
            ) : null;
          })}
        </tbody>
      </table>
      </div>
    </>
  );
}

/** States of a report this interface does not know (the contract's enums are open): shown by their own word. */
function unknownStates(r: IntentReport) {
  const known = new Set<string>(states.map((s) => s.state));
  return [...new Set(r.paths.map((p) => p.state as string))].filter((x) => !known.has(x)).map((x) => ({ state: x, tone: "off", word: x }));
}

/** The tone and word of a path state, also one this interface does not know. */
export const shown = (state: string) => states.find((s) => s.state === state) ?? { state, tone: "off", word: state };

/** Where a path is, as the machine's block says it. */
const where = (p: PartPath) => (p.document === "v1alpha1" ? p.path : `${p.document}: ${p.path}`);

/** The first path of a part that is not matched, in its own state. */
export function First({ p }: { p: PartPath | undefined }) {
  return p ? (
    <span>
      first {shown(p.state).word}: <span className="mono">{where(p)}</span>
    </span>
  ) : null;
}

/** One part of the intent on the cluster's machines: "matches on 3 · differs on 1 · 2 not compared", and the first path that is not matched. */
export function PartLine({ s }: { s: PartState | undefined }) {
  // Worst first; a state this interface does not know is the worst.
  const by = Object.entries(s?.nodes ?? {}).sort(([a], [b]) => (worse(a, b) === a ? -1 : 1));
  const words = by.map(([k, n]) => `${shown(k).word} on ${count(n)}`);
  if (s?.notCompared) {
    words.push(`${count(s.notCompared)} not compared`);
  }
  const [lead, ...rest] = words;
  return (
    <p className="lst">
      <Status tone={by[0] ? shown(by[0][0]).tone : "off"} word={lead ?? "not compared"} />
      {rest.map((w) => (
        <span key={w}>{w}</span>
      ))}
      <First p={s?.first} />
    </p>
  );
}
