// A cluster's Activity: one table, newest first, of the saved versions of
// its intent, its apply and upgrade requests and the changes its agent
// observed (an upgrade's own changes inside its entry), read
// from the hub's history list. Each row says what happened in a line; its
// details open below it: what changed in words where the line's schema names
// the field, a value only where the intent sets it, the machines of an
// apply. Text and "Diff with N" open the kept versions; the diff is made
// here from two reads. "Revert…" on an ended apply opens its panel
// (screens/RevertPanel.tsx).

import { useQuery } from "@tanstack/react-query";
import { Fragment, lazy, Suspense, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router";

import { getGetClusterIntentVersionQueryOptions, getListClusterHistoryQueryKey, listClusterHistory } from "../api/gen/minosd";
import type {
  Actor,
  Cluster,
  ClusterIntentVersion,
  HistoryApplyEntry,
  HistoryChangeEntry,
  HistoryEntry,
  HistoryKind,
  HistoryPath,
  HistoryUpgradeEntry,
  HistoryVersionEntry,
} from "../api/gen/minosd.schemas";
import { useServerPages } from "../api/paged";
import { isOpen, machineWord, requestWord, took } from "../lib/apply";
import { canOperate } from "../lib/applyStart";
import { ago, count, plural } from "../lib/format";
import { membershipLine, membershipWords } from "../lib/membership";
import { kindName, requestMark, upgradeProgress } from "../lib/upgrade";
import { useNow } from "../lib/useNow";
import { Icon, type IconName } from "../shell/icons";
import { meQuery } from "../shell/session";
import { lineDiff } from "../lib/linediff";
import { useListKeys } from "../shell/keys";
import { opensRow } from "../table/rowClick";
import { Status } from "../ui/bits";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useClusterMachines } from "../ui/clusterMachines";
import { StateBadge } from "../ui/page";
import { targetLine } from "../lib/layers";
import "../styles/activity.css";

const RevertPanel = lazy(() => import("./RevertPanel"));

export default function ClusterHistory() {
  return <ClusterFrame>{(c) => <History c={c} />}</ClusterFrame>;
}

// Each choice, its word, and the kinds it asks the hub for (none: all). Requests are applies and
// upgrades; Changes lists every observed change, an upgrade's own included.
const KINDS: [string, string, HistoryKind[]][] = [
  ["", "All", []],
  ["version", "Versions", ["version"]],
  ["requests", "Applies and upgrades", ["apply", "upgrade"]],
  ["change", "Changes", ["change"]],
];

const PAGE = 50;

function History({ c }: { c: Cluster }) {
  const [search, setSearch] = useSearchParams();
  const asked = search.get("kind") ?? "";
  const choice = KINDS.find(([k]) => k !== "" && k === asked);
  const kind = choice?.[0];
  const params = choice ? { kind: choice[2] } : {};
  // "Revert…" on an ended apply opens its panel here (?revert=<request id>).
  const reverting = search.get("revert");
  const onRevert = (id: string | null) =>
    setSearch(
      (cur) => {
        const n = new URLSearchParams(cur);
        if (id) {
          n.set("revert", id);
        } else {
          n.delete("revert");
        }
        return n;
      },
      { replace: true },
    );
  const pages = useServerPages(getListClusterHistoryQueryKey(c.id, params), (cursor, signal) =>
    listClusterHistory(c.id, { ...params, pageSize: PAGE, ...(cursor ? { cursor } : {}) }, { signal }),
  );
  const all = useClusterMachines(c.id, Boolean(c.observed));
  const hostnames = all.hostnames;
  // An apply names a machine by its address, with its id when the agent sent one: by either, its hostname.
  const byAddress = useMemo(() => new Map(all.machines.flatMap((m) => m.addresses.map((a): [string, string] => [a, m.hostname]))), [all.machines]);
  const now = useNow();
  const body = useRef<HTMLTableSectionElement>(null);
  const [at, setAt] = useState(0);
  const [open, setOpen] = useState<Set<string>>(() => new Set());
  const toggle = (id: string) =>
    setOpen((cur) => {
      const n = new Set(cur);
      if (!n.delete(id)) {
        n.add(id);
      }
      return n;
    });
  const entries = () => [...(body.current?.querySelectorAll<HTMLElement>(":scope > tr.ev") ?? [])];
  useListKeys({
    move(d) {
      const all = entries();
      if (all.length === 0) {
        return;
      }
      const next = Math.min(all.length - 1, Math.max(0, at + d));
      setAt(next);
      all[next]?.focus();
    },
    open() {
      entries()[at]?.querySelector<HTMLElement>("button.xp")?.click();
    },
  });

  return (
    <section className="panel act" aria-label="Activity">
      <div className="toolbar">
        <div className="seg" role="group" aria-label="Show">
          {KINDS.map(([k, word]) => (
            <button
              key={k || "all"}
              type="button"
              className="chip"
              aria-pressed={(kind ?? "") === k}
              onClick={() =>
                setSearch((cur) => {
                  const n = new URLSearchParams(cur);
                  if (k) {
                    n.set("kind", k);
                  } else {
                    n.delete("kind");
                  }
                  return n;
                })
              }
            >
              {word}
            </button>
          ))}
        </div>
      </div>
      {pages.isError && <p className="note">Couldn&apos;t load activity: {pages.error.message}.</p>}
      <div className="hx">
        <table className="t act-t" aria-label={`Activity of ${c.name}`}>
          <colgroup>
            <col className="w-when" />
            <col />
            <col className="w-ver" />
            <col className="w-mc" />
            <col className="w-by" />
            <col className="w-res" />
            <col className="w-xp" />
          </colgroup>
          <thead>
            <tr>
              <th scope="col">Time (UTC)</th>
              <th scope="col">Event</th>
              <th scope="col">Version</th>
              <th scope="col">Machines</th>
              <th scope="col">Actor</th>
              <th scope="col">Result</th>
              <th scope="col">
                <span className="vh">Details</span>
              </th>
            </tr>
          </thead>
          <tbody ref={body}>
            {pages.isSuccess && pages.rows.length === 0 && (
              <tr>
                <td colSpan={7} className="empty">
                  {kind ? "No matching events" : "No activity yet"}
                </td>
              </tr>
            )}
            {pages.rows.map((e, i) => {
              const id = idOf(e);
              const shown = open.has(id);
              return (
                <Fragment key={id}>
                  <tr className={`ev${shown ? " on" : ""}${e.kind === "change" && !e.throughMinosd && !e.membership ? " hl" : ""}`} tabIndex={i === at ? 0 : -1} onFocus={() => setAt(i)} onClick={(ev) => opensRow(ev) && toggle(id)}>
                    <Row e={e} hostnames={hostnames} now={now} shown={shown} onToggle={() => toggle(id)} />
                  </tr>
                  {shown && (
                    <tr className="xrow">
                      <td colSpan={7}>
                        <Detail c={c} e={e} hostnames={hostnames} byAddress={byAddress} onRevert={onRevert} />
                      </td>
                    </tr>
                  )}
                </Fragment>
              );
            })}
            {pages.hasNextPage && (
              <tr className="more">
                <td colSpan={7}>
                  <button type="button" className="btn sm" disabled={pages.isFetchingNextPage} onClick={() => void pages.fetchNextPage()}>
                    Show older
                  </button>
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
      {reverting && (
        <Suspense fallback={null}>
          <RevertPanel c={c} requestId={reverting} version={revertedVersion(pages.rows, reverting)} onClose={() => onRevert(null)} />
        </Suspense>
      )}
    </section>
  );
}

/** The version an apply of the feed applied, when the feed holds it. */
function revertedVersion(rows: HistoryEntry[], id: string): number | undefined {
  const a = rows.find((e) => e.kind === "apply" && e.id === id);
  return a?.kind === "apply" ? a.request.intentVersion : undefined;
}

function idOf(e: HistoryEntry): string {
  return `${e.kind}/${e.id}`;
}

/** An instant to the second, in UTC, without the zone: the column says it. */
function seconds(iso: string): string {
  return `${iso.slice(0, 10)} ${iso.slice(11, 19)}`;
}

/** Who did something: the name the hub gives, else the kind and id. */
function Who({ a }: { a: Actor }) {
  const id = a.kind === "system" ? "minosd" : a.id ? `${a.kind} ${a.id}` : a.kind;
  return (
    <span data-row title={id}>
      {a.name ?? id}
    </span>
  );
}

/** An entry of a newer hub: its kind in the hub's word, and nothing said of what it holds. */
const NOT_KNOWN = "Unsupported event type";
const unknownKind = (e: { kind: string }) => e.kind;

const none = <span className="dim">—</span>;

/** One entry as a row: when, what in a line, the version, the machines, who, and how it ended. */
function Row({ e, hostnames, now, shown, onToggle }: { e: HistoryEntry; hostnames: Map<string, string>; now: number; shown: boolean; onToggle(): void }) {
  let icon: IconName = "file-text";
  let tone = "";
  let title: ReactNode;
  let line: ReactNode;
  let version: number | undefined;
  let machines: ReactNode = none;
  let by: ReactNode = none;
  let result: ReactNode;
  if (e.kind === "version") {
    title = `Version ${e.version} saved`;
    line =
      e.pathsNotShown === "refused"
        ? "Invalid version, changes not shown"
        : e.pathsNotShown === "previousNotKept"
          ? "Previous version no longer stored"
          : e.pathsNotShown === "previousRefused"
            ? "Previous version is invalid, changes not shown"
            : e.paths.length + e.pathsLeftOut > 0
            ? `${plural(e.paths.length + e.pathsLeftOut, "field")} changed`
            : "";
    version = e.version;
    by = <Who a={e.savedBy} />;
    result = <span className="dim">—</span>;
  } else if (e.kind === "apply") {
    const r = e.request;
    const [t, w] = requestWord(r.state);
    const reached = r.machines.filter((m) => m.state !== "notChosen");
    const kept = reached.filter((m) => machineWord(m.state, m.reason)[0] === "ok").length;
    const spent = took(r.startedAt, r.endedAt);
    icon = "play";
    tone = t === "crit" ? "err" : t === "warn" ? "warn" : "";
    title = `Apply version ${r.intentVersion}`;
    line = spent ? `Duration: ${spent}` : "";
    version = r.intentVersion;
    machines = reached.length ? `${count(kept)} of ${count(reached.length)}` : none;
    by = <Who a={r.requestedBy} />;
    result = <StateBadge tone={t} word={w} />;
  } else if (e.kind === "upgrade") {
    const r = e.request;
    const [t, w] = requestMark(r.state);
    const p = upgradeProgress(r.machines);
    const spent = took(r.startedAt, r.endedAt);
    const own = e.changes.length + e.changesLeftOut;
    icon = "circle-arrow-up";
    tone = t === "crit" ? "err" : t === "warn" ? "warn" : "";
    title = `${kindName(r.kind)} upgrade to ${r.toVersion}`;
    line = (
      <>
        {[spent ? `Duration: ${spent}` : "", own || e.notItsOwn ? plural(own, "change") : ""].filter(Boolean).join(" · ")}
        {e.notItsOwn > 0 && <span className="warn">{` · ${plural(e.notItsOwn, "unrelated change")}`}</span>}
      </>
    );
    machines = p.n ? `${count(p.done)} of ${count(p.n)}` : none;
    by = <Who a={r.requestedBy} />;
    result = <StateBadge tone={t} word={w} />;
  } else if (e.kind !== "change") {
    title = unknownKind(e);
    line = NOT_KNOWN;
    result = none;
  } else if (e.membership) {
    const m = e.membership;
    icon = m.event === "left" ? "log-out" : "server";
    tone = m.olderTalos ? "warn" : "";
    title = membershipWords(m);
    line = membershipLine(m);
    machines = <span data-row>{m.hostname}</span>;
    result = m.olderTalos ? <StateBadge tone="warn" word="Older Talos" /> : <StateBadge tone="" word={m.event === "left" ? "Left" : "Joined"} />;
  } else {
    const machine = e.machineId ? (hostnames.get(e.machineId) ?? e.machineId) : undefined;
    // An apply explains a change by its time alone (from a minute before the machine's step to five after it);
    // an upgrade, by the paths it writes.
    const near = e.throughMinosd && Boolean(e.applyRequestId);
    icon = e.throughMinosd ? "activity" : "triangle-alert";
    tone = e.throughMinosd ? "" : "warn";
    title = "Change detected";
    // The machine is in its own column: its name arrives after the row, and here it would move the words after it.
    line = `${plural(e.paths.length + e.pathsLeftOut, "field")} changed`;
    machines = machine ? <span data-row>{machine}</span> : <span className="dim">whole cluster</span>;
    result = near ? <span title="An apply ran around this time. The change may come from it or from outside minosd."><StateBadge tone="" word="Source unclear" /></span> : e.throughMinosd ? <StateBadge tone="ok" word="Through minosd" /> : <StateBadge tone="warn" word="Outside minosd" />;
  }
  return (
    <>
      <td className="when">
        <time dateTime={e.at} className="mono" data-row>
          {seconds(e.at)}
        </time>
        <small data-row>{ago(e.at, now)} ago</small>
      </td>
      <td>
        <div className="what">
          <span className={`evi ${tone}`.trim()} aria-hidden="true">
            <Icon name={icon} />
          </span>
          <span className="evt">
            <b>{title}</b>
            {line && <small>{line}</small>}
          </span>
        </div>
      </td>
      <td>{version !== undefined ? <span className="mono" data-row>v{version}</span> : none}</td>
      <td>{machines}</td>
      <td>{by}</td>
      <td>{result}</td>
      <td className="r">
        <button type="button" className="xp" aria-expanded={shown} aria-label={`Details of ${typeof title === "string" ? title : "the entry"}, ${seconds(e.at)}`} onClick={onToggle}>
          <Icon name={shown ? "chevron-down" : "chevron-right"} />
        </button>
      </td>
    </>
  );
}

/** What an entry holds below its row: the paths, the machines, the kept text. */
function Detail({ c, e, hostnames, byAddress, onRevert }: { c: Cluster; e: HistoryEntry; hostnames: Map<string, string>; byAddress: Map<string, string>; onRevert(id: string): void }) {
  return e.kind === "version" ? (
    <VersionEntry c={c} v={e} />
  ) : e.kind === "apply" ? (
    <ApplyEntry c={c} a={e} hostnames={hostnames} byAddress={byAddress} onRevert={onRevert} />
  ) : e.kind === "upgrade" ? (
    <UpgradeEntry c={c} u={e} hostnames={hostnames} />
  ) : e.kind === "change" ? (
    <ChangeEntry c={c} ch={e} />
  ) : (
    <p className="note">{NOT_KNOWN}</p>
  );
}

const changeWords: Record<string, string> = { added: "added", removed: "removed", changed: "changed" };

function Paths({ paths, left }: { paths: HistoryPath[]; left: number }) {
  if (paths.length === 0) {
    return null;
  }
  return (
    <ul className="chg">
      {paths.map((p, i) => (
        <li key={i}>
          {p.name ? (
            <span data-row title={p.path}>
              {p.name}
            </span>
          ) : (
            <code data-row>{p.path}</code>
          )}{" "}
          <b className={p.change === "removed" ? "crit" : p.change === "added" ? "ok" : undefined}>{changeWords[p.change] ?? p.change}</b>
          {p.value !== undefined && (
            <>
              {" = "}
              <code data-row>{p.value}</code>
            </>
          )}
          {p.layerId && (
            <span className="dim">
              {" "}
              in patch <span data-row>{p.layerId}</span>
            </span>
          )}
        </li>
      ))}
      {left > 0 && <li className="dim">and {plural(left, "more field")}</li>}
    </ul>
  );
}

type Open = "text" | "diff" | null;

function VersionEntry({ c, v }: { c: Cluster; v: HistoryVersionEntry }) {
  const [open, setOpen] = useState<Open>(null);
  const toggle = (o: Open) => setOpen((cur) => (cur === o ? null : o));
  return (
    <div className="xin">
      <Paths paths={v.paths} left={v.pathsLeftOut} />
      <p className="xacts">
        <button type="button" className="btn sm" aria-expanded={open === "text"} onClick={() => toggle("text")}>
          View version
        </button>
        {v.comparedWith !== undefined && (
          <button type="button" className="btn sm" aria-expanded={open === "diff"} onClick={() => toggle("diff")}>
            Diff with version {v.comparedWith}
          </button>
        )}
      </p>
      {open && <VersionView c={c} version={v.version} against={open === "diff" ? v.comparedWith : undefined} />}
    </div>
  );
}

function ApplyEntry({ c, a, hostnames, byAddress, onRevert }: { c: Cluster; a: HistoryApplyEntry; hostnames: Map<string, string>; byAddress: Map<string, string>; onRevert(id: string): void }) {
  const [open, setOpen] = useState(false);
  const r = a.request;
  const reached = r.machines.filter((m) => m.state !== "notChosen");
  return (
    <div className="xin">
      {reached.length > 0 && (
        <ul className="chg">
          {reached.map((m) => {
            const [t, w] = machineWord(m.state, m.reason);
            // By hostname, the address beside it, from the machines the page already reads; the address alone for a machine no longer reported.
            const host = (m.machineId && hostnames.get(m.machineId)) || byAddress.get(m.machine);
            return (
              <li key={m.machine}>
                <span data-row>{host ?? <span className="mono">{m.machine}</span>}</span>
                {host && host !== m.machine && (
                  <>
                    {" "}
                    <span className="mono dim" data-row>
                      {m.machine}
                    </span>
                  </>
                )}{" "}
                <Status tone={t} word={w} />
              </li>
            );
          })}
        </ul>
      )}
      <p className="xacts">
        <Link className="btn sm" to={`/clusters/${encodeURIComponent(c.id)}/intent/requests/${encodeURIComponent(r.id)}`}>
          Details
        </Link>
        <button type="button" className="btn sm" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
          View version
        </button>
        {/* An ended apply of a version that has one before it; the hub says the rest. */}
        {!isOpen(r) && r.intentVersion > 1 && (
          <button type="button" className="btn sm" onClick={() => onRevert(r.id)}>
            Revert…
          </button>
        )}
      </p>
      {open && <VersionView c={c} version={r.intentVersion} />}
    </div>
  );
}

function ChangeEntry({ c, ch }: { c: Cluster; ch: HistoryChangeEntry }) {
  return (
    <div className="xin">
      <Paths paths={ch.paths} left={ch.pathsLeftOut} />
      {(ch.applyRequestId || ch.upgradeRequestId) && (
        <p className="xacts">
          {ch.applyRequestId && (
            <Link className="btn sm" to={`/clusters/${encodeURIComponent(c.id)}/intent/requests/${encodeURIComponent(ch.applyRequestId)}`}>
              Apply
            </Link>
          )}
          {ch.upgradeRequestId && (
            <Link className="btn sm" to={`/clusters/${encodeURIComponent(c.id)}/upgrades/${encodeURIComponent(ch.upgradeRequestId)}`}>
              Upgrade
            </Link>
          )}
        </p>
      )}
    </div>
  );
}

/** An upgrade's own changes, by machine in the order observed, and the request's page. */
function UpgradeEntry({ c, u, hostnames }: { c: Cluster; u: HistoryUpgradeEntry; hostnames: Map<string, string> }) {
  const by = new Map<string, string[]>();
  for (const ch of u.changes) {
    by.set(ch.machineId, [...(by.get(ch.machineId) ?? []), ch.name ?? ch.path]);
  }
  return (
    <div className="xin">
      {by.size > 0 ? (
        <ul className="chg">
          {[...by].map(([m, paths]) => (
            <li key={m}>
              <span data-row>{hostnames.get(m) ?? m}</span> <span className="dim">changed</span> <span data-row>{paths.join(", ")}</span>
            </li>
          ))}
          {u.changesLeftOut > 0 && <li className="dim">and {plural(u.changesLeftOut, "change")} more</li>}
        </ul>
      ) : (
        <p className="note dim">No changes yet</p>
      )}
      {u.notItsOwn > 0 && <p className="note">{`${plural(u.notItsOwn, "unrelated change")} listed separately`}</p>}
      <p className="xacts">
        <Link className="btn sm" to={`/clusters/${encodeURIComponent(c.id)}/upgrades/${encodeURIComponent(u.id)}`}>
          Details
        </Link>
      </p>
    </div>
  );
}

/** A kept version as one text: the intent's own, then each layer under a comment naming it. Null when this hub refuses a part. */
export function versionText(v: ClusterIntentVersion): string | null {
  if (v.refused || v.layers?.some((l) => l.refused)) {
    return null;
  }
  let out = v.patches ?? "";
  for (const l of v.layers ?? []) {
    const target = targetLine(l.target);
    out += `${out && !out.endsWith("\n") ? "\n" : ""}# patch ${l.id}, ${target}\n${l.patches ?? ""}`;
  }
  return out;
}

function VersionView({ c, version, against }: { c: Cluster; version: number; against?: number }) {
  const cur = useQuery(getGetClusterIntentVersionQueryOptions(c.id, version));
  const prev = useQuery({ ...getGetClusterIntentVersionQueryOptions(c.id, against ?? 0), enabled: against !== undefined });
  // The hub gives the text only to operators and admins of the cluster.
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  if (!operator) {
    return <p className="note">Requires the operator role</p>;
  }
  const failed = cur.error ?? (against !== undefined ? prev.error : null);
  if (failed) {
    return <p className="note">Couldn't load the version.</p>;
  }
  if (!cur.data || (against !== undefined && !prev.data)) {
    return <p className="note dim">Loading…</p>;
  }
  const text = versionText(cur.data);
  const before = prev.data ? versionText(prev.data) : "";
  if (text === null || before === null) {
    return <p className="note">This version is invalid and can't be shown.</p>;
  }
  if (against === undefined) {
    return (
      <pre className="code" aria-label={`Version ${version}`} data-row>
        {text}
      </pre>
    );
  }
  const diff = lineDiff(before, text);
  if (diff === null) {
    return <p className="note">These versions are too long to compare.</p>;
  }
  const changed = diff.filter((l) => l.op !== " ").length;
  return (
    <pre className="code diff" aria-label={`Version ${against} to ${version}, ${count(changed)} lines changed`} data-row>
      {diff.map((l, i) => (
        <span key={i} className={l.op === "+" ? "add" : l.op === "-" ? "del" : undefined}>
          {`${l.op} ${l.text}\n`}
        </span>
      ))}
    </pre>
  );
}
