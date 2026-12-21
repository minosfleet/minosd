// A cluster's configuration, the base and its layers (the item
// "Configuration" of its tree): a band that says how the declared version
// stands on the machines, and on a manage cluster how its last apply went;
// the parts of the version in the order they take effect, one chosen with its
// text, its line numbers and the hub's validation; every path the version
// names with the machines that match, differ, lack it or cannot take it (a
// row opens the nodes behind its counts, with the agent's message for an
// invalid path and where Talos moved that field on the node's line); and what
// reaches each machine. Beside them: the version's facts and its buttons,
// the chosen layer's details, which part wins, and the commands that check
// the same from a terminal. On a manage cluster Apply opens the confirmation
// (ui/applyConfirm.tsx); the request is followed on its own page under Apply
// requests (screens/ClusterApply.tsx). A layer opens in its edit mode
// (/clusters/<id>/intent/layers/<layer>, or .../layers/new to add one).

import "../styles/config.css";

import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";

import { getListApplyRequestsQueryOptions, getListMachinesQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, IntentLayer, IntentLayerMatch, IntentPathSummary, IntentReport, Machine } from "../api/gen/minosd.schemas";
import { canOperate, blocked, isOpen, metadataOnly, stoppedOn } from "../lib/applyStart";
import { ROLE_WHY } from "../lib/roles";
import { Gated } from "../ui/gated";
import { ago, count, plural, utc } from "../lib/format";
import { streamLostAt } from "../lib/stream";
import { isLive, viewState } from "../lib/tone";
import { readFailureWords } from "../lib/readfailure";
import { useNow } from "../lib/useNow";
import { loadFiles, withFiles } from "../lib/minosctl";
import { movedFor, movedText, pathKey, reasonWords, states, worstOf } from "../lib/intent";
import { inOrder, keysText, labelsText, matchedWords, partKey, partStates, rankOf, reaches, roleWords, targetWords } from "../lib/layers";
import { Icon } from "../shell/icons";
import { useListKeys, useScreenKey } from "../shell/keys";
import { meQuery } from "../shell/session";
import { ApplyButton, applyingRow, ConfirmApply, invalidEverywhere } from "../ui/applyConfirm";
import { Who } from "../ui/who";
import { Cmds, TERMINAL } from "../ui/cluster";
import { Rows, Status } from "../ui/bits";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { CodeLines } from "../ui/code";
import { isRendered, Rendering } from "../ui/rendering";
import { PartLine, shown as stateOf, useIntent, useIntentLayers, useIntentPaths, useIntentReports } from "../ui/intent";
import { StateBadge } from "../ui/page";
import { Alert, Card, Details, RowMenu } from "../ui/parts";
import { DESCRIBED_WHY, DescriptionCard, DownloadFiles, useDescription } from "../ui/description";
import { useValidation, ValidationLine } from "../ui/validate";
import { configLine, type Line, type LineKind } from "../lib/cfgline";

export default function ClusterIntentTab() {
  return <ClusterFrame>{(c) => <Intent c={c} />}</ClusterFrame>;
}

function Intent({ c }: { c: Cluster }) {
  const navigate = useNavigate();
  const read = useIntent(c.id);
  const onLayer = (id: string) => navigate(`/clusters/${c.id}/intent/layers/${encodeURIComponent(id)}`);
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const described = read.state === "declared" && read.intent.descriptionVersion !== undefined;
  useScreenKey("e", () => navigate(`/clusters/${c.id}/intent/edit`), { enabled: operator && !described && (read.state === "none" || read.state === "declared") });
  return (
    <>
      <PageHead title="Base and layers" trail={[{ label: "Base and layers" }]} />
      <IntentBody c={c} read={read} onLayer={onLayer} />
    </>
  );
}

function IntentBody({ c, read, onLayer }: { c: Cluster; read: ReturnType<typeof useIntent>; onLayer(id: string): void }) {
  switch (read.state) {
    case "none":
      return <Empty c={c} onLayer={onLayer} />;
    case "error":
      return <p className="note">The hub did not answer: {read.message}.</p>;
    case "loading":
      return <p className="note dim">Loading…</p>;
    case "declared":
      return (
        <>
          {read.stale && (
            <p className="note stale" role="status">
              The hub did not answer the last read ({read.stale}): what is shown may be out of date.
            </p>
          )}
          <Declared c={c} intent={read.intent} onLayer={onLayer} />
        </>
      );
  }
}

function Empty({ c, onLayer }: { c: Cluster; onLayer(id: string): void }) {
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  return (
    <div className="cfg">
      <Alert tone="info" title="No configuration yet">
        <p>nothing is compared</p>
      </Alert>
      <Card title="Base" icon="file-text">
        <div className="empty-st">
          <p>Declare Talos patches for this cluster. An agent that compares reports, per node, which paths match. Nothing changes in the cluster.</p>
          <div className="acts">
            {operator ? (
              <>
                <Link className="btn primary" to={`/clusters/${c.id}/intent/edit`} aria-keyshortcuts="e">
                  Declare patches <kbd aria-hidden="true">e</kbd>
                </Link>
                <button type="button" className="btn" onClick={() => onLayer("new")}>
                  <Icon name="plus" />
                  Add a patch…
                </button>
              </>
            ) : (
              <Gated why={ROLE_WHY.declare}>Declare patches</Gated>
            )}
            {operator && (
              // An agent that reads imports gives the whole configuration;
              // another, the fields of the Settings tab.
              <Link className="btn" to={`/clusters/${c.id}/intent/${c.attachment.configImport === "allowed" ? "config-import" : "import"}`}>
                Import from the cluster
              </Link>
            )}
          </div>
        </div>
        <details className="fold">
          <summary>What the hub refuses</summary>
          <p>Private keys, fields Talos hides, registry credential documents and JSON patches. The rest is stored as written; only operators read it.</p>
        </details>
      </Card>
    </div>
  );
}

/** A part of the version: the cluster's text (key "") or a layer. */
interface Part {
  key: string;
  layer?: IntentLayer;
  name: string;
  rank: number;
}

function Declared({ c, intent, onLayer }: { c: Cluster; intent: ClusterIntent; onLayer(id: string): void }) {
  const paths = useIntentPaths(c.id);
  const layers = useIntentLayers(c.id);
  const reports = useIntentReports(c.id);
  const machines = useQuery(getListMachinesQueryOptions({ clusterId: [c.id], pageSize: 200 }));
  const now = useNow();
  const manage = c.attachment.mode === "manage";
  const newest = useQuery({ ...getListApplyRequestsQueryOptions(c.id, { pageSize: 3 }), enabled: manage });
  const location = useLocation();
  const navigate = useNavigate();
  const [search, setSearch] = useSearchParams();
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const isDescribed = intent.descriptionVersion !== undefined;
  const desc = useDescription(c.id, isDescribed);
  const described = desc.state === "kept" ? desc.d : undefined;
  const [confirming, setConfirming] = useState(false);
  // The machine "Apply version N to it" chose, when the confirmation was opened from its band.
  const [only, setOnly] = useState<string | undefined>(undefined);
  const applyBtn = useRef<HTMLButtonElement>(null);
  const hosts = useMemo(() => new Map((reports.data?.items ?? []).map((r) => [r.machineId, r.hostname])), [reports.data]);
  const last = newest.data?.items[0];
  const openReq = Boolean(last && isOpen(last));
  const closeConfirm = (refocus: boolean) => {
    setConfirming(false);
    setOnly(undefined);
    if (refocus) {
      setTimeout(() => applyBtn.current?.focus(), 0);
    }
  };
  // Drawn once every read has answered, so that nothing moves when one arrives last.
  const ready = [paths, reports, layers, machines, ...(manage ? [newest] : [])].every((q) => q.data || q.isError) && desc.state !== "loading";
  const items = paths.data?.items ?? [];
  const ordered = useMemo(() => inOrder(layers.data?.items ?? []), [layers.data]);
  const name = (id: string) => hosts.get(id) ?? id;
  const parts: Part[] = [{ key: "", name: "Common", rank: 1 }, ...ordered.map((l) => ({ key: l.id, layer: l, name: targetWords(l.target, name), rank: rankOf(l.target) + 1 }))];
  // A machine a version of the whole form does not cover is not in the
  // configuration: Apply leaves it, so it is counted apart, whatever its comparison says.
  const covers = useMemo(() => (intent.form === "whole" ? new Set(intent.machineIds ?? []) : undefined), [intent]);
  const notCovered = (id: string) => Boolean(covers && !covers.has(id));
  // A node no part reaches is never compared: it is counted apart, as nothing declared for it.
  const nodes = (() => {
    const by = { differs: 0, extra: 0, invalid: 0, absent: 0, matches: 0, notCompared: 0, nothing: 0, notImported: 0 } as Record<string, number>;
    const ms = new Map((machines.data?.items ?? []).map((m) => [m.id, m]));
    for (const r of reports.data?.items ?? []) {
      const w = worstOf(r);
      const m = ms.get(r.machineId);
      const k = notCovered(r.machineId) ? "notImported" : w === "notCompared" && m && declaredFor(parts, items, m, r).nothing ? "nothing" : w;
      by[k] = (by[k] ?? 0) + 1;
    }
    return by;
  })();
  const documents = [...new Set(items.map((p) => p.document))];
  // For the estimate only: the agent decides per machine what its change waits for.
  const meta = Boolean(paths.data && !paths.data.partial && metadataOnly(items));
  const total = (reports.data?.items.length ?? 0) - (nodes.nothing ?? 0) - (nodes.notImported ?? 0);
  const compared = total - (nodes.notCompared ?? 0);
  const refused = items.some((p) => p.refused);
  const first = states.find((s) => s.state !== "matches" && (nodes[s.state] ?? 0) > 0);
  // The comparison is current only while the agent reports and this tab
  // has the hub; otherwise it is said as of the last comparison, never in
  // green, so a match of an hour ago is not read as one now.
  const live = isLive(viewState(c.attachment)) && streamLostAt() === undefined;
  const comparedAt = (reports.data?.items ?? []).reduce<string | undefined>((a, r) => (r.reportedAt && (!a || Date.parse(r.reportedAt) > Date.parse(a)) ? r.reportedAt : a), undefined);
  // Every compared node invalid for some path: the agent would refuse each, nothing would be applied.
  const current = (reports.data?.items ?? []).filter((r) => r.comparison === "current").length;
  const invalid = paths.data && reports.data ? invalidEverywhere(nodes.invalid ?? 0, compared, items.filter((p) => !p.refused && p.invalid > 0 && p.invalid === current).length) : "";
  // An agent that cannot read its cluster can neither compare nor apply (blocked says so): the next step is the owner's.
  const blind = viewState(c.attachment) === "cannotRead" ? c.attachment.readFailure : undefined;
  const canStart = manage && !blocked(c, operator) && !invalid && !openReq;
  useScreenKey("a", () => setConfirming(true), { enabled: canStart && !confirming && ready });
  // "Apply again" on a request's page, and "Save and apply" on the edit page, come here and open the confirmation once.
  const again = (location.state as { apply?: boolean } | null)?.apply === true;
  const [asked, setAsked] = useState(false);
  if (again && ready && !asked) {
    setAsked(true);
    if (canStart) {
      setConfirming(true);
    }
  }
  useEffect(() => {
    if (asked && again) {
      navigate(location.pathname + location.search, { replace: true, state: null });
    }
  }, [asked, again, navigate, location.pathname, location.search]);

  const chosen = parts.find((p) => p.key === (search.get("part") ?? "")) ?? (parts[0] as Part);
  const choose = (key: string) =>
    setSearch(
      (cur) => {
        const n = new URLSearchParams(cur);
        if (key) {
          n.set("part", key);
        } else {
          n.delete("part");
        }
        return n;
      },
      { replace: true },
    );
  const pstates = paths.data && reports.data ? partStates(items, reports.data.items) : undefined;
  // Paths: only those that do not match by default, every path under "all" (the address keeps it).
  const allPaths = search.get("paths") === "all";
  const showAll = (on: boolean) =>
    setSearch(
      (cur) => {
        const n = new URLSearchParams(cur);
        if (on) {
          n.set("paths", "all");
        } else {
          n.delete("paths");
        }
        return n;
      },
      { replace: true },
    );
  const offCount = items.filter(isOff).length;
  // Fields only the machines hold are in no row below (the rows are the declared paths): counted here, so
  // that "Differences (0)" is not read as "nothing differs".
  const declaredPaths = new Set(items.map((x) => `${x.document}\u0000${x.path}`));
  const onlyOnMachines = new Set(
    (reports.data?.items ?? [])
      .filter((r) => r.comparison === "current" && !notCovered(r.machineId))
      .flatMap((r) => r.paths.filter((x) => x.state === "extra" && !declaredPaths.has(`${x.document}\u0000${x.path}`)).map((x) => `${x.document}\u0000${x.path}`)),
  ).size;
  // The machines of the version that differ from it now: each gets a band with what can be done
  // about it, when something can (the table below says the rest).
  const takeIn = Boolean(covers && operator && c.attachment.configImport === "allowed");
  const differing =
    live && (takeIn || canStart)
      ? (reports.data?.items ?? []).filter((r) => r.comparison === "current" && !notCovered(r.machineId) && ["differs", "absent", "extra", "invalid"].includes(worstOf(r)))
      : [];

  // Three views of the configuration, each at its own address (?view=):
  // what is written, what a machine gets, where the machines differ. With no
  // view in the address the page opens on the differences when there are
  // any, else on the settings.
  const anyOff = ["differs", "extra", "invalid", "absent"].some((k) => (nodes[k] ?? 0) > 0);
  const viewAsked = search.get("view");
  const view = viewAsked === "settings" || viewAsked === "differences" || (viewAsked === "machine" && isRendered(intent)) ? viewAsked : anyOff ? "differences" : "settings";
  const viewTo = (v: string) => {
    const n = new URLSearchParams(search);
    n.set("view", v);
    return `?${n.toString()}`;
  };

  if (!ready) {
    return <p className="note dim">Loading…</p>;
  }
  const stopped = last?.state === "failed" ? stoppedOn(last.machines) : undefined;
  const line = configLine({
    version: intent.version,
    manage,
    live,
    refused,
    last,
    total,
    compared,
    matches: nodes.matches ?? 0,
    differ: (nodes.differs ?? 0) + (nodes.extra ?? 0) + (nodes.absent ?? 0),
    invalid: nodes.invalid ?? 0,
    names: (reports.data?.items ?? []).filter((r) => r.comparison === "current" && !notCovered(r.machineId) && ["differs", "absent", "extra"].includes(worstOf(r))).map((r) => r.hostname),
  });
  // The states the line's title does not already say, counted beside it.
  const said: string[] = line.kind === "invalid" ? ["invalid"] : line.kind === "differ" || line.kind === "notApplied" ? ["differs", "extra", "absent"] : line.kind === "inStep" ? ["matches"] : [];
  const beside = compared ? states.filter((x) => !said.includes(x.state) && (nodes[x.state] ?? 0) > 0) : [];
  return (
    <div className="cfg">
      <PageHead
        badge={<span className="tag">version {intent.version}</span>}
        facts={
          <>
            Saved {utc(intent.savedAt)} by <Who a={intent.savedBy} />
          </>
        }
        actions={
          <>
            <Link className="btn" to={`/clusters/${c.id}/history?kind=version`}>
              <Icon name="history" />
              History
            </Link>
            {operator && covers && c.attachment.configImport === "allowed" && (
              // The differences come from a fresh read of the machines: 5A's table.
              <Link className="btn" to={`/clusters/${c.id}/intent/config-import`}>
                Compare with the cluster
              </Link>
            )}
            {operator && <DownloadFiles c={c} described={isDescribed} />}
            {operator && isDescribed ? (
              <Gated why={DESCRIBED_WHY}>Change…</Gated>
            ) : operator ? (
              <>
                <button type="button" className="btn" onClick={() => onLayer("new")}>
                  <Icon name="plus" />
                  {intent.form === "whole" ? "Add a part…" : "Add a patch…"}
                </button>
                <Link className="btn primary" to={`/clusters/${c.id}/intent/edit`} aria-keyshortcuts="e">
                  Change… <kbd aria-hidden="true">e</kbd>
                </Link>
              </>
            ) : (
              <Gated why={ROLE_WHY.declare}>Change…</Gated>
            )}
          </>
        }
      />
      <FirstLine
        line={line}
        action={(kind) =>
          (kind === "applying" || kind === "failed") && last ? (
            <Link className="btn" to={`/clusters/${c.id}/intent/requests/${last.id}`}>
              Open the apply <Icon name="chevron-right" />
            </Link>
          ) : kind === "notApplied" && canStart ? (
            <button type="button" className="btn primary" onClick={() => setConfirming(true)}>
              Review and apply…
            </button>
          ) : kind === "differ" && (canStart || takeIn) ? (
            <>
              {canStart && (
                <button type="button" className="btn" onClick={() => setConfirming(true)}>
                  Put version {intent.version} back…
                </button>
              )}
              {takeIn && (
                <Link className="btn" to={`/clusters/${c.id}/intent/config-import`}>
                  Take it into the configuration…
                </Link>
              )}
            </>
          ) : undefined
        }
      >
        {stopped && (
          <p>
            It stopped on <span data-row>{hosts.get(stopped.machineId ?? "") ?? stopped.machine}</span>.
          </p>
        )}
        {!live && compared > 0 && (
          <p className="stw">
            Compared {comparedAt ? `${utc(comparedAt)} (${ago(comparedAt, now)} ago)` : "before the agent stopped reporting"}: not the current state while the agent is away.
          </p>
        )}
        {live && compared > 0 && comparedAt && <p className="stw">Checked {ago(comparedAt, now)} ago</p>}
        {blind && manage && operator && (
          <div className="stw" data-blind-apply>
            <p>
              Nothing can be applied while the agent cannot read the cluster: {readFailureWords(blind.reason).what}. {readFailureWords(blind.reason).next}
            </p>
            <Cmds commands={readFailureWords(blind.reason).commands.map((x) => withFiles(x, loadFiles(c.id)))} label={TERMINAL} />
          </div>
        )}
        {beside.length > 0 || ((nodes.notCompared ?? 0) > 0 && compared > 0) || (nodes.nothing ?? 0) > 0 || (nodes.notImported ?? 0) > 0 || reports.data?.partial ? (
          <p className="stw">
            {beside.map((x) => (
              <span key={x.state}>
                {count(nodes[x.state] ?? 0)} {x.state === "matches" ? "match" : x.word}
              </span>
            ))}
            {(nodes.notCompared ?? 0) > 0 && compared > 0 && <span>{count(nodes.notCompared ?? 0)} not compared</span>}
            {(nodes.nothing ?? 0) > 0 && <span>{count(nodes.nothing ?? 0)} with nothing in the configuration</span>}
            {(nodes.notImported ?? 0) > 0 && <span>{count(nodes.notImported ?? 0)} not in the configuration</span>}
            {reports.data?.partial && <span>of the first 1,000 machines</span>}
          </p>
        ) : null}
      </FirstLine>
      {described && <DescriptionCard c={c} d={described} machines={machines.data?.items ?? []} operator={operator} />}
      {differing.slice(0, BANDS).map((r) => {
        const off = r.paths.filter((x) => x.state !== "matches");
        const changed = off.some((x) => x.changedOnMachine);
        return (
          <Alert
            key={r.machineId}
            tone={worstOf(r) === "invalid" ? "err" : "warn"}
            title={
              <>
                <span data-row>{r.hostname}</span> differs from version {intent.version}
              </>
            }
            action={
              <>
                {takeIn && (
                  <Link className="btn" to={`/clusters/${c.id}/intent/config-import`}>
                    Take it into the configuration…
                  </Link>
                )}
                {canStart && (
                  <button
                    type="button"
                    className="btn"
                    onClick={() => {
                      setOnly(r.machineId);
                      setConfirming(true);
                    }}
                  >
                    Apply to <span data-row>{r.hostname}</span> alone…
                  </button>
                )}
              </>
            }
          >
            <p>
              {plural(off.length, "path")}
              {changed ? ", changed on the machine" : ""}
              {off[0] && (
                <>
                  : <span className="mono" data-row>{off[0].path || off[0].document}</span>
                </>
              )}
            </p>
          </Alert>
        );
      })}
      {differing.length > BANDS && <p className="fhint">and {plural(differing.length - BANDS, "more machine")} that differ: in the table below.</p>}
      <nav className="tabs" aria-label="Configuration views">
        <Link to={viewTo("settings")} replace aria-current={view === "settings" ? "page" : undefined}>
          Settings
        </Link>
        {isRendered(intent) && (
          <Link to={viewTo("machine")} replace aria-current={view === "machine" ? "page" : undefined}>
            Machine configuration
          </Link>
        )}
        <Link to={viewTo("differences")} replace aria-current={view === "differences" ? "page" : undefined}>
          Differences{offCount > 0 && <span className="pill">{count(offCount)}</span>}
        </Link>
      </nav>
      <div className="cm">
        <div className="col">
          {view === "machine" && <Rendering clusterId={c.id} intent={intent} layers={layers.data?.items ?? []} />}
          {view === "differences" && (
          <>
          <Reach parts={parts} items={items} machines={machines.data} reports={reports.data?.items ?? []} version={intent.version} notCovered={notCovered} importTo={operator && c.attachment.configImport === "allowed" ? (id) => `/clusters/${c.id}/intent/config-import?add=${encodeURIComponent(id)}` : undefined} />
          <section className="panel" aria-labelledby="ip-h">
            <div className="ph">
              <h2 id="ip-h">
                Version {intent.version} against the machines<span className="pill">{paths.data ? `${count(items.length)}${paths.data.partial ? "+" : ""}` : " "}</span>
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
                {operator && c.attachment.configImport === "allowed" ? (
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
              {!paths.data || !reports.data ? (
                <p className="load">The hub did not answer.</p>
              ) : (
                <PathRows items={items} reports={reports.data.items} patches={intent.patches ?? ""} total={total} partName={(k) => parts.find((p) => p.key === k)?.name ?? k} live={live} all={allPaths} onAll={() => showAll(true)} />
              )}
            </div>
          </section>
          </>
          )}
          {view === "settings" && (
          <TextFold intent={intent} parts={parts} hidden={!operator} open={Boolean(search.get("part")) || intent.form !== "whole"}>
            <Parts c={c} intent={intent} parts={parts} chosen={chosen} items={items} pstates={pstates} machines={machines.data?.items ?? []} onChoose={choose} onLayer={onLayer} />
            <PartText c={c} intent={intent} part={chosen} onLayer={onLayer} hidden={!operator} />
          </TextFold>
          )}
        </div>
        <div className="col">
          {chosen.layer && <LayerDetails l={chosen.layer} part={chosen} items={items} name={name} machines={machines.data?.items ?? []} onLayer={onLayer} />}
          <section className="panel" aria-labelledby="id-h">
            <div className="ph">
              <h2 id="id-h">Declared</h2>
            </div>
            <Rows
              label="Declared"
              rows={[
                ["Version", `${intent.version}, ${utc(intent.savedAt)}`],
                ["By", <Who a={intent.savedBy} />],
                [
                  "Documents",
                  documents.length ? (
                    <details className="inl">
                      <summary data-row>{count(documents.length)}</summary>
                      <span className="mono">{documents.join(", ")}</span>
                    </details>
                  ) : (
                    "—"
                  ),
                ],
                ...(manage ? [applyingRow(c)] : []),
              ]}
            />
            {manage && !openReq && !confirming && (
              <div className="body acts">
                <ApplyButton
                  c={c}
                  intent={intent}
                  operator={operator}
                  allMatch={Boolean(compared && !first && !(nodes.notCompared ?? 0))}
                  invalid={invalid}
                  onStart={() => setConfirming(true)}
                  btn={applyBtn}
                />
              </div>
            )}
            {!manage && <p className="body fhint">Compared only: this cluster is observed, nothing is applied.</p>}
          </section>
          <Wins ordered={ordered} />
          <Terminal c={c} part={chosen} machines={machines.data?.items ?? []} />
        </div>
      </div>
      {confirming && <ConfirmApply c={c} intent={intent} matching={nodes.matches ?? 0} meta={meta} only={only} onClose={closeConfirm} onMade={() => undefined} />}
    </div>
  );
}

/** The page's first line: whether the cluster runs what is written, and the next step. */
function FirstLine({ line, action, children }: { line: Line; action(kind: LineKind): ReactNode; children?: ReactNode }) {
  return (
    <Alert tone={line.tone} title={<b>{line.title}</b>} action={action(line.kind)}>
      {line.facts && <p className="stw">{line.facts}</p>}
      {children}
    </Alert>
  );
}

/** What a target reaches, for the Target column: all machines, a role, labels or one machine, and how many of the listed machines. */
function targetCell(l: IntentLayer | undefined, machines: readonly Machine[], name: (id: string) => string): [ReactNode, string] {
  if (!l) {
    return ["All machines", plural(machines.length, "machine")];
  }
  const t = l.target as { kind: string; role?: string; labels?: Record<string, string>; machineId?: string };
  switch (t.kind) {
    case "role":
      return [<span className="tg">role={t.role}</span>, plural(machines.filter((m) => m.role === t.role).length, "machine")];
    case "labels":
      return [<span className="tg">{labelsText(t.labels ?? {})}</span>, "by node labels"];
    case "machine":
      return [<span className="tg">{name(t.machineId ?? "")}</span>, "1 machine"];
    case "match":
      return [<span className="tg">{keysText((l.target as { match: IntentLayerMatch }).match)}</span>, matchedWords(l.matched, name, (l.target as { role?: string }).role, (l.target as { match: IntentLayerMatch }).match)];
  }
  return [t.kind, ""];
}

/** The parts of the version in the order they take effect; a row chooses the part whose text is shown below. */
function Parts(p: {
  c: Cluster;
  intent: ClusterIntent;
  parts: Part[];
  chosen: Part;
  items: IntentPathSummary[];
  pstates: ReturnType<typeof partStates> | undefined;
  machines: Machine[];
  onChoose(key: string): void;
  onLayer(id: string): void;
}) {
  const name = (id: string) => p.machines.find((m) => m.id === id)?.hostname ?? id;
  return (
    <Card title={`Parts of version ${p.intent.version}`} actions={
        <span className="dim" data-row>
          {plural(p.parts.length, "part")} · {plural(p.items.length, "path")}
        </span>
      }>
      <table className="t tall parts" aria-label="Parts, in the order they take effect">
        <thead>
          <tr>
            <th className="w-rk">Rank</th>
            <th className="w-pt">Part</th>
            <th className="w-tg">Target</th>
            <th>Against the machines</th>
            <th className="w-sv">Saved</th>
            <th className="w-mn">
              <span className="vh">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody data-row>
          {p.parts.map((part) => {
            const l = part.layer;
            const n = p.items.filter((x) => partKey(x) === part.key).length;
            const [target, reach] = targetCell(l, p.machines, name);
            const on = part.key === p.chosen.key;
            const s = p.pstates?.get(part.key);
            return (
              <tr key={part.key || "base"} className={on ? "on" : undefined} aria-current={on ? "true" : undefined} onClick={() => p.onChoose(part.key)}>
                <td>
                  <span className={on ? "rk on" : "rk"}>{part.rank}</span>
                </td>
                <td className="pc">
                  <button type="button" className="lnk pn" onClick={() => p.onChoose(part.key)} aria-pressed={on}>
                    {part.name}
                  </button>
                  <span className="sub">{l ? plural(n, "path") : p.intent.patches || n > 0 ? `the cluster's text · ${plural(n, "path")}` : "no text: the parts carry the configuration"}</span>
                </td>
                <td>
                  {target}
                  <span className="sub">{reach}</span>
                </td>
                <td>
                  {l?.refused ? (
                    <StateBadge tone="crit" word={`refused: ${reasonWords(l.refused[0]?.reason ?? "")}`} />
                  ) : !l && !p.intent.patches && n === 0 ? (
                    <span className="dim">—</span>
                  ) : (
                    <PartLine s={s} />
                  )}
                </td>
                <td className="sv">
                  <span data-row>{utc((l ?? p.intent).savedAt).slice(0, 10)}</span>
                  <span className="sub">
                    <span data-row>{utc((l ?? p.intent).savedAt).slice(11, 16)}</span> · <Who a={(l ?? p.intent).savedBy} compact />
                  </span>
                </td>
                <td onClick={(e) => e.stopPropagation()}>
                  <RowMenu
                    label={`More for ${part.name}`}
                    items={[
                      { label: "Show its text", onSelect: () => p.onChoose(part.key) },
                      l ? { label: "Edit the layer", onSelect: () => p.onLayer(l.id) } : { label: "Edit the base", to: `/clusters/${p.c.id}/intent/edit` },
                    ]}
                  />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </Card>
  );
}

/**
 * The chosen part's text with its line numbers, and the hub's validation of it at its footer. hidden:
 * the caller is not an operator of the cluster, and the hub gives a viewer no text.
 */
function PartText({ c, intent, part, onLayer, hidden }: { c: Cluster; intent: ClusterIntent; part: Part; onLayer(id: string): void; hidden: boolean }) {
  const l = part.layer;
  const text = (l ? l.patches : intent.patches) ?? "";
  // A text of the whole form is not validated as patches: the hub checked it when it was saved.
  const whole = intent.form === "whole";
  const { v } = useValidation(c.id, whole ? "" : text, l?.target);
  const lines = text ? text.replace(/\n$/, "").split("\n").length : 0;
  return (
    <Card
      title={
        <>
          {part.name} <span className="dim">text of version {intent.version}</span>
        </>
      }
      actions={
        hidden && !text ? undefined : l ? (
          <button type="button" className="btn sm" onClick={() => onLayer(l.id)} aria-label={`Edit the patch of ${part.name}`}>
            Edit layer
          </button>
        ) : (
          <Link className="btn sm" to={`/clusters/${c.id}/intent/edit`}>
            Edit text
          </Link>
        )
      }
      footer={
        <>
          {whole ? <span className="dim">checked when saved</span> : <ValidationLine v={v} />}
          <span className="sp" />
          <span data-row>{plural(lines, "line")} · YAML</span>
        </>
      }
    >
      <div className="fileh">
        <Icon name="file-text" />
        <b>{l ? "layer" : "base"}</b>
        <span className="dim">for {l ? targetWords(l.target).toLowerCase() : "all machines"}</span>
        <span className="vv" data-row>
          rank {part.rank} · <b>v{intent.version}</b>
        </span>
      </div>
      {l?.refused || (!l && intent.refused) ? (
        <p className="wy body">This hub refuses this text ({reasonWords((l?.refused ?? intent.refused)?.[0]?.reason ?? "")}): replace it.</p>
      ) : hidden && !text ? (
        <p className="body dim">Only operators and admins of this cluster read the text. Its paths and states are under Differences.</p>
      ) : text ? (
        <CodeLines text={text} label={`The text of ${part.name}`} kept={whole} />
      ) : (
        <p className="body dim">No text: the parts carry the configuration.</p>
      )}
    </Card>
  );
}

/** A layer's facts: its target, rank, the machines it reaches, its paths, when it was saved and its id. */
function LayerDetails({ l, part, items, name, machines, onLayer }: { l: IntentLayer; part: Part; items: IntentPathSummary[]; name(id: string): string; machines: Machine[]; onLayer(id: string): void }) {
  const ps = items.filter((x) => x.layerId === l.id);
  const reached = machines.filter((m) => reaches(l.target, m, l.matched) === "yes");
  return (
    <Card title={part.name} actions={<RowMenu label={`More for ${part.name}`} items={[{ label: "Edit the layer", onSelect: () => onLayer(l.id) }]} />}>
      <Details
        items={[
          ["Target", targetCell(l, machines, name)[0]],
          ["Rank", `${part.rank} · ${l.target.kind} · position ${l.position}`],
          [
            "Reaches",
            l.target.kind === "labels" ? (
              "the machines whose node has these labels"
            ) : l.target.kind === "match" && !reached.length ? (
              matchedWords(l.matched, name, (l.target as { role?: string }).role, (l.target as { match: IntentLayerMatch }).match)
            ) : (
              <span className="mono" data-row>
                {reached
                  .slice(0, 6)
                  .map((m) => m.hostname)
                  .join(" ") || "no machine listed"}
                {reached.length > 6 && ` and ${count(reached.length - 6)} more`}
              </span>
            ),
          ],
          ["Paths", <span data-row>{count(ps.length)}</span>],
          [
            "Saved",
            <span data-row>
              {utc(l.savedAt)} · <Who a={l.savedBy} compact />
            </span>,
          ],
          ["Id", <span className="mono" data-row>{l.id}</span>],
        ]}
      />
    </Card>
  );
}

/** Which part wins on the same path: narrower wins. */
function Wins({ ordered }: { ordered: IntentLayer[] }) {
  const of = (kind: string) => ordered.filter((l) => l.target.kind === kind || (kind === "machine" && l.target.kind === "match"));
  const rows: [number, string, string][] = [
    [4, "One machine", of("machine").length ? plural(of("machine").length, "layer") : "no layer"],
    [3, "Node labels", of("labels").length ? plural(of("labels").length, "layer") : "no layer"],
    [2, "Role", of("role").length ? `${plural(of("role").length, "layer")} · ${of("role").map((l) => roleWords((l.target as { role: string }).role)).join(", ")}` : "no layer"],
    [1, "Common", "all machines"],
  ];
  return (
    <Card title="Which part wins" actions={<span className="dim">narrower wins</span>}>
      <Details items={rows.map(([rk, w, n]) => [`${rk} · ${w}`, <span data-row>{n}</span>])} />
    </Card>
  );
}

/** The commands that read the same with the standard tools: the configuration of a machine the chosen part reaches, and the nodes. */
function Terminal({ c, part, machines }: { c: Cluster; part: Part; machines: Machine[] }) {
  const m = machines.find((x) => !part.layer || reaches(part.layer.target, x, part.layer.matched) === "yes") ?? machines[0];
  // Only an address goes into a command: a reported text never does.
  const addr = m?.addresses.find((a) => /^[0-9a-fA-F.:]+$/.test(a));
  const cmds = [...(addr ? [`talosctl -n ${addr} get machineconfig -o yaml   # prints the machine's keys: not on a shared screen`] : []), "kubectl get nodes -o wide"].map((x) => withFiles(x, loadFiles(c.id)));
  return (
    <Card title="Check from a terminal">
      <pre className="code cbody" aria-label={`Commands for ${c.name}`} data-cmd>
        {cmds.map((x) => (
          <span key={x}>
            <span className="p">$ </span>
            {x}
            {"\n"}
          </span>
        ))}
      </pre>
    </Card>
  );
}

/**
 * The parts of the intent known to reach a machine, in the order they apply, and how many paths they
 * name on it, from the intent itself: the base when it has a path, a role or machine layer by its
 * target, and a labels layer only when the machine's report names it (its node's labels decide, in
 * the cluster). Nothing declared: no part reaches it, nor may a labels layer.
 */
export function declaredFor(parts: readonly Part[], items: readonly IntentPathSummary[], m: Machine, r: IntentReport | undefined): { on: Part[]; paths: number; nothing: boolean } {
  const named = new Set((r?.comparison === "current" ? r.paths : []).map((x) => partKey(x)));
  const on = parts.filter((p) => (p.layer ? reaches(p.layer.target, m, p.layer.matched) === "yes" || named.has(p.key) : items.some((x) => partKey(x) === "")));
  const keys = new Set(on.map((p) => p.key));
  const paths = new Set(items.filter((x) => keys.has(partKey(x))).map((x) => `${x.document} ${x.path}`)).size;
  const maybe = parts.some((p) => p.layer && reaches(p.layer.target, m, p.layer.matched) === "labels");
  return { on, paths, nothing: on.length === 0 && !maybe };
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
  machines: { items: Machine[]; nextCursor?: string } | undefined;
  reports: IntentReport[];
  version: number;
  notCovered(id: string): boolean;
  importTo?: (id: string) => string;
}) {
  const by = useMemo(() => new Map(reports.map((r) => [r.machineId, r])), [reports]);
  const ms = machines?.items ?? [];
  return (
    <Card title="What reaches each machine" actions={
        <span className="dim" data-row>
          {plural(ms.length, "machine")}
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
          {ms.map((m) => {
            const r = by.get(m.id);
            const { on, paths, nothing } = declaredFor(parts, items, m, r);
            const w = r ? worstOf(r) : "notCompared";
            const off = r?.paths.filter((x) => x.state !== "matches") ?? [];
            const tone = notCovered(m.id) ? "warn" : w === "notCompared" ? "off" : stateOf(w).tone;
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
                  ) : nothing && w === "notCompared" ? (
                    <Status tone="off" word="nothing declared for it" />
                  ) : !r || r.comparison === "none" ? (
                    <Status tone="off" word="not compared" />
                  ) : r.comparison === "outdated" ? (
                    <Status tone="off" word={`compared with version ${r.intentVersion ?? "?"}`} />
                  ) : off.length ? (
                    <>
                      <Status tone={tone} word={`${count(off.length)} ${stateOf(w).word}`} />{" "}
                      <span className="mono dim" data-row>
                        {off[0]?.path}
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

/** A path some machine does not match, or the hub refuses: shown without asking. */
function isOff(p: IntentPathSummary): boolean {
  return Boolean(p.refused || p.invalid || p.differs || p.absent);
}

/** How many machines that differ get a band of their own above the page. */
const BANDS = 3;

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

/** The parts and the chosen part's text, folded under one line that counts each part's lines. */
function TextFold({ intent, parts, open, hidden, children }: { intent: ClusterIntent; parts: Part[]; open: boolean; hidden: boolean; children: ReactNode }) {
  const [on, setOn] = useState(open);
  const lines = (t: string | undefined) => (t ? t.replace(/\n$/, "").split("\n").length : 0);
  // A viewer is given no text: no line is counted, since "0 lines" would say the parts are empty.
  const counts = hidden
    ? `${parts.map((x) => x.name).join(" · ")} · shown to operators`
    : `${parts.map((x) => `${x.name} ${count(lines(x.layer ? x.layer.patches : intent.patches))}`).join(" · ")} lines`;
  return (
    <details className="tfold" open={on} onToggle={(e) => setOn(e.currentTarget.open)}>
      <summary>
        <b>Text of the parts</b>
        <span className="dim" data-row>
          {counts}
        </span>
      </summary>
      <div className="tfold-b">{children}</div>
    </details>
  );
}

/** Why a node differs on a path, when the comparison says: a change made on the machine, or a value no setting names any more. */
function whyOf(e: IntentReport["paths"][number], now: number): string {
  if (e.changedOnMachine) {
    return `changed outside minosd${e.since ? `, ${ago(e.since, now)} ago` : ""}`;
  }
  return e.state === "extra" && e.talosDefault ? "Talos's default at the next apply" : "";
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
