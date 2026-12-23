/**
 * The configuration page's Differences view, loaded on demand (ADR 0215): what reaches each
 * machine, and the version against the machines, path by path, with the nodes behind each count.
 */
import { useMemo, useRef, useState } from "react";
import { Link } from "react-router";

import type { Cluster, ClusterIntent, IntentPathSummary, IntentReport, Machine } from "../api/gen/minosd.schemas";
import { cannotCompare } from "../lib/cannotCompare";
import { ago, count, plural } from "../lib/format";
import { isOff, movedFor, movedText, offOf, pathKey, reasonWords, states, worstOf } from "../lib/intent";
import { declaredFor, partKey, roleWords, type Part } from "../lib/layers";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { useListKeys } from "../shell/keys";
import { Status } from "../ui/bits";
import { shown as stateOf } from "../ui/intent";
import { StateBadge } from "../ui/page";
import { Card } from "../ui/parts";

export default function Differences(p: {
  c: Cluster;
  intent: ClusterIntent;
  parts: Part[];
  items: IntentPathSummary[];
  /** The hub listed only the first paths. */
  partial: boolean;
  /** The paths were read. */
  pathsRead: boolean;
  machines: { items: Machine[]; nextCursor?: string } | undefined;
  reports: IntentReport[] | undefined;
  notCovered(id: string): boolean;
  operator: boolean;
  offCount: number;
  onlyOnMachines: number;
  total: number;
  live: boolean;
  allPaths: boolean;
  showAll(on: boolean): void;
}) {
  const { c, intent, parts, items, partial, pathsRead, machines, reports, notCovered, operator, offCount, onlyOnMachines, total, live, allPaths, showAll } = p;
  return (
    <>
          <Reach parts={parts} items={items} machines={machines} reports={reports} version={intent.version} notCovered={notCovered} importTo={operator && intent.descriptionVersion === undefined && c.attachment.configImport === "allowed" ? (id) => `/clusters/${c.id}/intent/config-import?add=${encodeURIComponent(id)}` : undefined} />
          <section className="panel" aria-labelledby="ip-h">
            <div className="ph">
              <h2 id="ip-h">
                Version {intent.version} against the machines<span className="pill">{pathsRead ? `${count(items.length)}${partial ? "+" : ""}` : " "}</span>
              </h2>
              <div className="r seg" role="group" aria-label="Which paths">
                <button type="button" className="chip" aria-pressed={!allPaths} onClick={() => showAll(false)}>
                  Differences <span data-row>({count(offCount)})</span>
                </button>
                <button type="button" className="chip" aria-pressed={allPaths} onClick={() => showAll(true)}>
                  All
                </button>
              </div>
            </div>
            {onlyOnMachines > 0 && (
              <p className="body fhint" role="note">
                This table lists the declared paths. {plural(onlyOnMachines, "field")} only on machines {onlyOnMachines === 1 ? "is" : "are"} not in it
                {intent.form !== "whole" ? (
                  ": each machine's page names them."
                ) : operator && c.attachment.configImport === "allowed" ? (
                  <>
                    : <Link to={`/clusters/${c.id}/intent/config-import`}>Compare with the cluster</Link> shows {onlyOnMachines === 1 ? "it" : "them"}.
                  </>
                ) : (
                  "; an operator compares them with the cluster."
                )}
              </p>
            )}
            <div className="paths">
              <div className="hdr" aria-hidden="true">
                <span>Path</span>
                <span>Part</span>
                <span>State</span>
              </div>
              {!pathsRead || !reports ? (
                <p className="load">The hub did not answer.</p>
              ) : (
                <PathRows items={items} reports={reports} patches={intent.patches ?? ""} total={total} partName={(k) => parts.find((p) => p.key === k)?.name ?? k} live={live} all={allPaths} onAll={() => showAll(true)} />
              )}
            </div>
          </section>
    </>
  );
}

/** What reaches each machine: the parts in the order they apply, how many paths, and how the machine stands against the version. */
function Reach({
  parts,
  items,
  machines,
  reports,
  version,
  notCovered,
  importTo,
}: {
  parts: Part[];
  items: IntentPathSummary[];
  /** Undefined: the hub did not answer. */
  machines: { items: Machine[]; nextCursor?: string } | undefined;
  reports: IntentReport[] | undefined;
  version: number;
  notCovered(id: string): boolean;
  importTo?: (id: string) => string;
}) {
  const by = useMemo(() => new Map((reports ?? []).map((r) => [r.machineId, r])), [reports]);
  const ms = machines?.items ?? [];
  const now = useNow();
  return (
    <Card title="What reaches each machine" actions={
        <span className="dim" data-row>
          {machines ? plural(ms.length, "machine") : " "}
        </span>
      }>
      <table className="t tall reach" aria-label="What reaches each machine">
        <thead>
          <tr>
            <th>Machine</th>
            <th className="w-role">Role</th>
            <th>Parts, in the order they apply</th>
            <th className="w-n">Paths</th>
            <th>Against version {version}</th>
          </tr>
        </thead>
        <tbody data-row>
          {!machines && (
            <tr key="unread">
              <td colSpan={5} className="empty">
                The hub did not answer.
              </td>
            </tr>
          )}
          {ms.map((m) => {
            const r = by.get(m.id);
            const { on, paths, nothing } = declaredFor(parts, items, m, r);
            const w = r ? worstOf(r) : "notCompared";
            const off = offOf(r);
            const never = cannotCompare(r, now);
            const tone = notCovered(m.id) || never ? "warn" : w === "notCompared" ? "off" : stateOf(w).tone;
            return (
              <tr key={m.id} className={tone === "crit" ? "bad" : tone === "warn" ? "warnr" : undefined}>
                <td>
                  <Link to={`/machines/${m.id}`} data-row>
                    {m.hostname}
                  </Link>
                  {m.addresses[0] && m.addresses[0] !== m.hostname && (
                    <span className="mono dim sub" data-row>
                      {m.addresses[0]}
                    </span>
                  )}
                </td>
                <td>{roleWords(m.role)}</td>
                <td>
                  <span className="chain" data-row>
                    {on.map((p, i) => (
                      <span key={p.key || "base"}>
                        {i > 0 && <Icon name="chevron-right" />}
                        {p.name}
                      </span>
                    ))}
                  </span>
                </td>
                <td className="num">
                  <span data-row>{count(paths)}</span>
                </td>
                <td>
                  {notCovered(m.id) ? (
                    <>
                      <Status tone="warn" word="not in the configuration" />{" "}
                      {importTo && (
                        <Link className="btn sm" to={importTo(m.id)} data-row>
                          Import {m.hostname}…
                        </Link>
                      )}
                    </>
                  ) : !reports ? (
                    <Status tone="off" word="not read" />
                  ) : nothing && w === "notCompared" ? (
                    <Status tone="off" word="nothing declared for it" />
                  ) : never ? (
                    <Status tone="warn" word="cannot be compared" />
                  ) : !r || r.comparison === "none" ? (
                    <Status tone="off" word="not compared" />
                  ) : r.comparison === "outdated" ? (
                    <Status tone="off" word={`compared with version ${r.intentVersion ?? "?"}`} />
                  ) : off.n ? (
                    <>
                      <Status tone={tone} word={`${count(off.n)} ${stateOf(w).word}`} />{" "}
                      <span className="mono dim" data-row>
                        {off.named[0]?.path}
                      </span>
                    </>
                  ) : (
                    <Status tone="ok" word="matches" />
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {machines?.nextCursor && <p className="body fhint">The first 200 machines.</p>}
    </Card>
  );
}

/** How many node names a fold shows before it says how many more. */
const SHOWN = 12;

/** A path's state on the machines: the worst that some node is in, with its count, and every count for a screen reader. */
function PathState({ p, total, live }: { p: IntentPathSummary; total: number; live: boolean }) {
  // Grey while the agent is away: these are the last comparison's counts.
  const tone = (t: "crit" | "warn" | "off" | "ok") => (live ? t : "off");
  const worst = p.invalid ? (["crit", "Invalid", p.invalid] as const) : p.differs ? (["warn", "Differs", p.differs] as const) : p.absent ? (["off", "Absent", p.absent] as const) : null;
  return (
    <span className="pst">
      {worst ? (
        <StateBadge tone={tone(worst[0])} word={`${worst[1]} on ${count(worst[2])} of ${count(total)}`} />
      ) : p.matches ? (
        <StateBadge tone={tone("ok")} word={`Matches on ${count(p.matches)}`} />
      ) : (
        <StateBadge tone="off" word="Not compared" />
      )}
      <span className="vh">
        , {count(p.matches)} match, {count(p.differs)} differ, {count(p.absent)} absent, {count(p.invalid)} invalid, {count(p.notCompared)} not compared
      </span>
    </span>
  );
}

/**
 * The paths grouped by document, in the order they come. By default only those that do not match:
 * the rest fold into one line with "Show all" (all). A document with a path that does not match is
 * open; with one document there is no group.
 */
function PathRows(p: { items: IntentPathSummary[]; reports: IntentReport[]; patches: string; total: number; partName(key: string): string; live: boolean; all: boolean; onAll(): void }) {
  const { items, reports, patches, total, partName, live, all } = p;
  // Rows with a node that differs or cannot take the path are open from the start, so that the
  // agent's message shows under the path; the person opens and closes the rest.
  const [open, setOpen] = useState<Set<number>>(() => new Set(items.filter((x) => x.differs > 0 || x.invalid > 0).map((x) => x.position)));
  const [docOpen, setDocOpen] = useState<Map<string, boolean>>(() => new Map());
  const box = useRef<HTMLDivElement>(null);
  const summaries = () => [...(box.current?.querySelectorAll<HTMLElement>("summary") ?? [])];
  useListKeys({
    move(d) {
      const list = summaries();
      const at = list.indexOf(document.activeElement as HTMLElement);
      list[Math.min(list.length - 1, Math.max(0, at < 0 ? 0 : at + d))]?.focus();
    },
    open() {
      const s = summaries().find((x) => x === document.activeElement);
      s?.click();
    },
  });
  const docs = useMemo(() => {
    const by = new Map<string, IntentPathSummary[]>();
    for (const x of items) {
      by.set(x.document, [...(by.get(x.document) ?? []), x]);
    }
    return [...by];
  }, [items]);
  if (!items.length) {
    return <p className="empty">The configuration names no path.</p>;
  }
  const toggle = (pos: number, on: boolean) =>
    setOpen((cur) => {
      const n = new Set(cur);
      if (on) {
        n.add(pos);
      } else {
        n.delete(pos);
      }
      return n;
    });
  const grouped = docs.length > 1;
  const row = (x: IntentPathSummary) => (
    <details key={x.position} open={open.has(x.position)} onToggle={(e) => toggle(x.position, e.currentTarget.open)} className={`pr${x.refused || x.invalid ? " bad" : x.differs ? " warnr" : ""}`}>
      <summary>
        <span className="mono pth" title={x.path}>
          {!grouped && x.document !== "v1alpha1" && <span className="dim doc">{x.document} </span>}
          {x.path || "—"}
        </span>
        <span className="part">{partName(partKey(x))}</span>
        {x.refused ? <span className="wy">{reasonWords(x.refused)}</span> : <PathState p={x} total={total} live={live} />}
      </summary>
      <Nodes p={x} reports={reports} patches={patches} />
    </details>
  );
  const hidden = all ? [] : items.filter((x) => !isOff(x));
  const hiddenDocs = new Set(hidden.map((x) => x.document)).size;
  const matching = hidden.filter((x) => !x.notCompared && x.matches > 0).length;
  return (
    <div ref={box} data-row>
      {docs.map(([doc, ps]) => {
        const off = ps.filter(isOff);
        const shown = all ? ps : off;
        if (!shown.length) {
          return null;
        }
        if (!grouped) {
          return shown.map(row);
        }
        const isOpen = docOpen.get(doc) ?? off.length > 0;
        return (
          <details
            key={doc}
            className="docg"
            open={isOpen}
            onToggle={(e) => {
              const on = e.currentTarget.open;
              setDocOpen((cur) => new Map(cur).set(doc, on));
            }}
          >
            <summary>
              <span className="mono">{doc}</span>
              <span className="dim">{plural(ps.length, "path")}</span>
              <span className={off.length ? "wy" : "dim"}>{off.length ? `${count(off.length)} not matching` : "no difference"}</span>
            </summary>
            {shown.map(row)}
          </details>
        );
      })}
      {hidden.length > 0 && (
        <p className="more">
          {grouped ? `${plural(hiddenDocs, "document")}, ` : ""}
          {plural(hidden.length, "path")}: {matching === hidden.length ? "they match on every machine they reach" : `${count(matching)} match, ${count(hidden.length - matching)} not compared yet`}.{" "}
          <button type="button" className="lk" onClick={p.onAll}>
            Show all
          </button>
        </p>
      )}
    </div>
  );
}

/** Why a node differs on a path, when the comparison says: a change made on the machine (talosctl, a person), not a save. */
function whyOf(e: IntentReport["paths"][number], now: number): string {
  return e.changedOnMachine ? `changed outside minosd${e.since ? `, ${ago(e.since, now)} ago` : ""}` : "";
}

/** The nodes behind a row's counts, by state, with their Talos versions, why each differs and the agent's messages. */
function Nodes({ p, reports, patches }: { p: IntentPathSummary; reports: IntentReport[]; patches: string }) {
  const now = useNow();
  const key = pathKey(p);
  const by = new Map<string, { hosts: { id: string; name: string; why: string }[]; versions: Set<string>; messages: Map<string, Set<string>> }>();
  for (const r of reports) {
    if (r.comparison !== "current") {
      continue;
    }
    const e = r.paths.find((x) => pathKey(x) === key);
    if (!e || e.state === "matches") {
      continue;
    }
    const g = by.get(e.state) ?? { hosts: [], versions: new Set<string>(), messages: new Map<string, Set<string>>() };
    g.hosts.push({ id: r.machineId, name: r.hostname, why: whyOf(e, now) });
    if (r.talosVersion) {
      g.versions.add(r.talosVersion);
    }
    if (e.message) {
      // The message with the Talos versions of the nodes that gave it, for the hint of its line.
      g.messages.set(e.message, (g.messages.get(e.message) ?? new Set()).add(r.talosVersion ?? ""));
    }
    by.set(e.state, g);
  }
  const known = states.map((s) => s.state as string);
  const order = [...known, ...[...by.keys()].filter((k) => !known.includes(k))];
  const lines = order.flatMap((state) => {
    const g = by.get(state);
    const s = states.find((x) => x.state === state);
    return g ? [{ state, tone: s?.tone ?? "off", word: s?.word ?? state, ...g }] : [];
  });
  if (!lines.length) {
    return <div className="in dim">{p.refused ? "Replace the configuration: this hub refuses this part." : "No node differs here."}</div>;
  }
  return (
    <div className="in">
      {lines.map((l) => (
        <div key={l.state}>
          <Status tone={l.tone} word={l.word} />
          <span className="hosts">
            {l.hosts.slice(0, SHOWN).map((h, i) => (
              <span key={h.id}>
                {i > 0 && ", "}
                <Link to={`/machines/${h.id}`}>{h.name}</Link>
                {h.why && <span className="dim"> ({h.why})</span>}
              </span>
            ))}
            {l.hosts.length > SHOWN && ` and ${count(l.hosts.length - SHOWN)} more`}
          </span>
          {l.versions.size > 0 && <span className="dim mono">Talos {[...l.versions].sort().join(", ")}</span>}
          {[...l.messages].map(([m, versions]) => (
            <span key={m} className="moved">
              <span className="msg">{m}</span>
              {l.state === "invalid" && <Moved message={m} versions={versions} patches={patches} />}
            </span>
          ))}
        </div>
      ))}
    </div>
  );
}

/** Where Talos moved the field an invalid path's message names, on the nodes' line, with the owner's own block written there. */
function Moved({ message, versions, patches }: { message: string; versions: Set<string>; patches: string }) {
  const mv = [...versions].map((v) => movedFor(message, v)).find(Boolean);
  if (!mv) {
    return null;
  }
  const text = movedText(patches, mv.field);
  return (
    <span className="dim">
      On Talos {mv.line} {mv.field.what} are in the <code>{mv.field.kind}</code> document{text ? ":" : `, under ${mv.field.to}.`}
      {text && (
        <pre className="code" data-cmd>
          {text}
        </pre>
      )}
    </span>
  );
}
