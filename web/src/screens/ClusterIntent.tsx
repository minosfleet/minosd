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
import { lazy, Suspense, useEffect, useMemo, useRef, useState, type ComponentProps, type ReactNode } from "react";
import { Link, useLocation, useNavigate, useSearchParams } from "react-router";

import { getListApplyRequestsQueryOptions, getListMachinesQueryOptions } from "../api/gen/minosd";
import type { Cluster, ClusterIntent, IntentLayer, IntentLayerMatch, IntentPathSummary, Machine } from "../api/gen/minosd.schemas";
import { canOperate, blocked, isOpen, metadataOnly, stoppedOn } from "../lib/applyStart";
import { ROLE_WHY } from "../lib/roles";
import { Gated } from "../ui/gated";
import { ago, count, plural, utc } from "../lib/format";
import { streamLostAt } from "../lib/stream";
import { isLive, viewState } from "../lib/tone";
import { readFailureWords } from "../lib/readfailure";
import { useNow } from "../lib/useNow";
import { CannotCompare } from "../ui/cannotCompare";
import { loadFiles, withFiles } from "../lib/minosctl";
import { isOff, offOf, states, worstOf } from "../lib/intent";
import { isRendered } from "../lib/intentform";
import { declaredFor, inOrder, type Part, matchedWords, partStates, rankOf, reaches, roleWords, targetWords } from "../lib/layers";
import { Icon } from "../shell/icons";
import { useScreenKey } from "../shell/keys";
import { meQuery } from "../shell/session";
import { ApplyButton, applyingRow, ConfirmApply, invalidEverywhere } from "../ui/applyConfirm";
import { Who } from "../ui/who";
import { Cmds, TERMINAL } from "../ui/cluster";
import { Rows } from "../ui/bits";
import { ClusterFrame } from "../ui/ClusterFrame";
import { PageHead } from "../ui/head";
import { useIntent, useIntentLayers, useIntentPaths, useIntentReports } from "../ui/intent";
import { Alert, Card, Details, RowMenu } from "../ui/parts";
import { DESCRIBED_WHY, DownloadFiles, useDescription } from "../ui/description";
import { targetCell } from "../ui/target";
import { configLine, type Line, type LineKind } from "../lib/cfgline";

export default function ClusterIntentTab() {
  return <ClusterFrame>{(c) => <Intent c={c} />}</ClusterFrame>;
}


// Each view of the page loads on demand: no view carries another's code (ADR 0215).
// The description's card too: only a cluster that has one needs it.
const loadDescriptionCard = () => import("./IntentDescription");
const LazyDescriptionCard = lazy(loadDescriptionCard);
const DescriptionCard = (p: ComponentProps<typeof LazyDescriptionCard>) => (
  <Suspense fallback={null}>
    <LazyDescriptionCard {...p} />
  </Suspense>
);
const Differences = lazy(() => import("./IntentDifferences"));
const Settings = lazy(() => import("./IntentSettings"));
const Rendering = lazy(() => import("./IntentMachine"));

function Intent({ c }: { c: Cluster }) {
  const navigate = useNavigate();
  const read = useIntent(c.id);
  const onLayer = (id: string) => navigate(`/clusters/${c.id}/intent/layers/${encodeURIComponent(id)}`);
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const described = read.state === "declared" && read.intent.descriptionVersion !== undefined;
  useScreenKey("e", () => navigate(`/clusters/${c.id}/intent/edit`), { enabled: operator && !described && ((read.state === "none" && c.attachment.configImport !== "forbidden" && c.attachment.state !== "pending") || read.state === "declared") });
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
      return <Empty c={c} />;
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

function Empty({ c }: { c: Cluster }) {
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  const imports = c.attachment.configImport;
  if (c.attachment.state === "pending") {
    return (
      <div className="cfg">
        <Card title="No configuration yet" icon="file-text">
          <div className="empty-st">
            <p>
              The cluster has not joined: a configuration starts from what its machines hold, once the agent has reported. <Link to={`/clusters/${c.id}/attachment`}>Attachment</Link>
            </p>
          </div>
        </Card>
      </div>
    );
  }
  return (
    <div className="cfg">
      <Card title="No configuration yet" icon="file-text">
        <div className="empty-st">
          {imports === "forbidden" ? (
            <>
              <p>
                This cluster&apos;s owner does not allow imports (<code>--config-import=forbidden</code>), so its machines cannot be read into settings. Nothing is compared.
              </p>
              <ul>
                <li>
                  Keep it in Git: a description with <code>base: generated</code> needs no import. <code>minosctl describe push</code> gives it to the hub.
                </li>
                <li>
                  Or change it with <code>talosctl</code>: versions and health are shown as before.
                </li>
              </ul>
            </>
          ) : (
            <p>Import reads what the machines hold and keeps your own changes as settings. Everything they do not name stays at Talos&apos;s default. Nothing changes in the cluster.</p>
          )}
          {imports === undefined && (
            <p>
              The cluster&apos;s agent is older than imports: update it first. <Link to={`/clusters/${c.id}/attachment`}>Attachment</Link>
            </p>
          )}
          {imports !== "forbidden" && (
            <div className="acts">
              {!operator ? (
                <Gated why={ROLE_WHY.declare}>Import from the cluster</Gated>
              ) : (
                <>
                  {imports === "allowed" && (
                    <Link className="btn primary" to={`/clusters/${c.id}/intent/config-import`}>
                      Import from the cluster
                    </Link>
                  )}
                  <Link to={`/clusters/${c.id}/intent/edit`} aria-keyshortcuts="e">
                    Write settings by hand
                  </Link>
                </>
              )}
            </div>
          )}
        </div>
      </Card>
    </div>
  );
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
  // Asked for beside the description itself, not after it.
  useEffect(() => {
    if (isDescribed) {
      void loadDescriptionCard();
    }
  }, [isDescribed]);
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
  // A machine a version of settings or of the whole form does not cover is not in the
  // configuration: Apply leaves it, so it is counted apart, whatever its comparison says.
  const covers = useMemo(() => (intent.form === "whole" || (intent.form === "settings" && intent.machineIds) ? new Set(intent.machineIds ?? []) : undefined), [intent]);
  const notCovered = (id: string) => Boolean(covers && !covers.has(id));
  // A node no part reaches is never compared: it is counted apart, as nothing declared for it.
  const nodes = (() => {
    const by = { differs: 0, extra: 0, invalid: 0, absent: 0, matches: 0, notCompared: 0, nothing: 0, notImported: 0 } as Record<string, number>;
    const ms = new Map((machines.data?.items ?? []).map((m) => [m.id, m]));
    for (const r of reports.data?.items ?? []) {
      const w = worstOf(r);
      const m = ms.get(r.machineId);
      const k = notCovered(r.machineId) ? "notImported" : w === "notCompared" && m && declaredFor(parts, items, m, r).nothing ? "nothing" : states.some((s) => s.state === w) ? w : "notCompared";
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
  // The hub answers 409 to an apply of a text it refuses (one an earlier hub kept).
  const refusedWhy = refused || intent.refused?.length ? `This hub refuses the text of version ${intent.version}: nothing is applied until it is corrected.` : "";
  // Settings written by hand cover no machine until a read adds one (ADR 0229).
  const coversNone = intent.form === "settings" && !isDescribed && covers?.size === 0 && machines.data?.items.length !== 0;
  const nothing = coversNone ? "It covers no machine yet: read the machines first." : invalid;
  const canStart = manage && !blocked(c, operator) && !refusedWhy && !nothing && !openReq;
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
  const inventory = new Map((machines.data?.items ?? []).map((m) => [m.id, m]));
  const reachesOn = (key: string, id: string) => {
    const l = parts.find((p) => p.key === key)?.layer;
    const m = inventory.get(id);
    return !l || (m !== undefined && reaches(l.target, m, l.matched) === "yes");
  };
  const pstates = paths.data && reports.data ? partStates(items, reports.data.items, isRendered(intent) ? reachesOn : undefined) : undefined;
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
  // A value of a machine is taken into the whole form alone: an import of settings is saved whole.
  const takeIn = intent.form === "whole" && operator && c.attachment.configImport === "allowed";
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
    unread: !reports.data,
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
            {takeIn && (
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
      {(intent.form === "patches" || intent.form === "whole") && !isDescribed && (
        // The old forms go (ADR 0216): an import proposes the settings, and the owner saves them.
        <p className="note" role="note">
          Version {intent.version} is of the {intent.form === "whole" ? "whole" : "patches"} form. minosd keeps settings now: only what differs from Talos&apos;s defaults.{" "}
          {operator && c.attachment.configImport === "allowed" ? (
            <Link to={`/clusters/${c.id}/intent/config-import?convert=1`}>Convert: import the cluster…</Link>
          ) : (
            "An operator converts it by importing the cluster."
          )}{" "}
          Nothing changes on a machine until an Apply.
        </p>
      )}
      {!(coversNone && line.kind === "nothing") && <FirstLine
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
      </FirstLine>}
      {!blind && <CannotCompare clusterId={c.id} version={intent.version} reports={(reports.data?.items ?? []).filter((r) => !notCovered(r.machineId))} now={now} />}
      {coversNone && (
        <Alert
          tone="warn"
          title={`Version ${intent.version} covers no machine`}
          action={
            operator && c.attachment.configImport === "allowed" ? (
              <Link className="btn" to={`/clusters/${c.id}/intent/config-import?add=all`}>
                Read the machines…
              </Link>
            ) : undefined
          }
        >
          <p>A machine is added after its own settings are read, so nothing it holds is lost. Until then an apply reaches none.</p>
          {c.attachment.configImport === "forbidden" && (
            <p>
              This cluster&apos;s owner does not allow that read (<code>--config-import=forbidden</code>). A description with <code>base: generated</code> needs none: it covers the machines it names.
            </p>
          )}
          {c.attachment.configImport === undefined && (
            <p>
              The cluster&apos;s agent is older than that read: update it first. <Link to={`/clusters/${c.id}/attachment`}>Attachment</Link>
            </p>
          )}
        </Alert>
      )}
      {described && <DescriptionCard c={c} d={described} intent={intent} machines={machines.data?.items ?? []} more={Boolean(machines.data?.nextCursor)} operator={operator} />}
      {differing.slice(0, BANDS).map((r) => {
        const off = offOf(r);
        const changed = off.named.some((x) => x.changedOnMachine);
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
              {plural(off.n, "path")}
              {changed ? ", changed on the machine" : ""}
              {off.named[0] && (
                <>
                  : <span className="mono" data-row>{off.named[0].path || off.named[0].document}</span>
                </>
              )}
            </p>
          </Alert>
        );
      })}
      {differing.length > BANDS && <p className="fhint">and {plural(differing.length - BANDS, "more machine")} that differ: in the table below.</p>}
      {layers.isError && !layers.data && (
        <Alert tone="err" title="The patches were not read">
          <p>Only the common part is shown. Machines may have more.</p>
        </Alert>
      )}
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
          {view === "machine" && (
            <Suspense fallback={null}>
              <Rendering clusterId={c.id} intent={intent} layers={layers.data?.items ?? []} />
            </Suspense>
          )}
          {view === "differences" && (
            <Suspense fallback={null}>
              <Differences
                c={c}
                intent={intent}
                parts={parts}
                items={items}
                partial={Boolean(paths.data?.partial)}
                pathsRead={Boolean(paths.data)}
                machines={machines.data}
                reports={reports.data?.items}
                notCovered={notCovered}
                operator={operator}
                offCount={offCount}
                onlyOnMachines={onlyOnMachines}
                total={total}
                live={live}
                allPaths={allPaths}
                showAll={showAll}
              />
            </Suspense>
          )}
          {view === "settings" && (
            <Suspense fallback={null}>
              <Settings
                c={c}
                intent={intent}
                parts={parts}
                chosen={chosen}
                items={items}
                pstates={pstates}
                machines={machines.data?.items ?? []}
                onChoose={choose}
                onLayer={onLayer}
                operator={operator}
                open={Boolean(search.get("part")) || intent.form !== "whole"}
              />
            </Suspense>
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
                  refused={refusedWhy}
                  correct={
                    intent.refused?.length && !isDescribed ? (
                      <Link className="lk" to={`/clusters/${c.id}/intent/edit`}>
                        Edit text
                      </Link>
                    ) : undefined
                  }
                  invalid={nothing}
                  outside={nodes.notImported ?? 0}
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

/** How many machines that differ get a band of their own above the page. */
const BANDS = 3;
