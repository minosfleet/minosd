// The Patches tab of a machine: the parts of its cluster's intent that reach
// it, in the order they take effect (the cluster's text, its role, node
// labels, the machine itself), and how the machine stands against the
// intent as its agent last reported it. A labels layer is listed with what
// it asks of the node: the contract does not give a node's labels, so
// whether it reaches the machine is the agent's to say. Each part says how
// its paths stand on the machine, from the report's paths of that part
// (the text's carry no layer): matches, differs or invalid on how many, or
// not compared, with the first path not matched. "Patch machine" (key p,
// the button and the ⋯ menu of the frame) opens the panel of the machine's
// own layer here (?patch), loaded on demand.

import { useQuery } from "@tanstack/react-query";
import { lazy, Suspense } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";

import { getGetMachineIntentReportQueryOptions } from "../api/gen/minosd";
import type { Cluster, Machine } from "../api/gen/minosd.schemas";
import { canOperate, failure } from "../lib/applyStart";
import { cannotCompare, whyNot } from "../lib/cannotCompare";
import { count, plural, utc } from "../lib/format";
import { offOf, states, worstOf } from "../lib/intent";
import { inOrder, reaches, roleWords, targetWords } from "../lib/layers";
import { type MachinePartState, machinePartState } from "../lib/machinepart";
import { Status } from "../ui/bits";
import { useNow } from "../lib/useNow";
import { First, MachineIntent, shown, useIntent, useIntentLayers } from "../ui/intent";
import { MachineFrame } from "../ui/MachineFrame";
import { meQuery } from "../shell/session";
import { loadPatchText } from "../ui/lazyText";
import "../styles/cluster.css";

// The panel fetches the editor beside its own code.
const LayerPanel = lazy(() => {
  void loadPatchText();
  return import("./LayerPanel");
});

export default function MachinePatchesTab() {
  return <MachineFrame tab="patches">{(m, c) => (c ? <Tab m={m} c={c} /> : <p className="note dim">Loading…</p>)}</MachineFrame>;
}

function Tab({ m, c }: { m: Machine; c: Cluster }) {
  const [search] = useSearchParams();
  const navigate = useNavigate();
  const base = `/machines/${m.id}/patches`;
  const onPatch = () => navigate(`${base}?patch`, { replace: true });
  return (
    <>
      <MachinePatches m={m} c={c} onPatch={onPatch} />
      {search.has("patch") && (
        <Suspense fallback={null}>
          <LayerPanel c={c} machine={{ id: m.id, hostname: m.hostname, role: m.role }} onClose={() => navigate(base, { replace: true })} />
        </Suspense>
      )}
    </>
  );
}

function MachinePatches({ m, c, onPatch }: { m: Machine; c: Cluster; onPatch(): void }) {
  const read = useIntent(c.id);
  const layers = useIntentLayers(c.id);
  const report = useQuery(getGetMachineIntentReportQueryOptions(m.id));
  const now = useNow();
  // The hub gives the text only to operators and admins of the cluster.
  const operator = canOperate(useQuery(meQuery()).data, c.id);
  if (read.state === "loading" || (read.state === "declared" && !layers.data && !layers.isError)) {
    return <p className="note dim">Loading…</p>;
  }
  if (read.state === "error") {
    return <p className="note">Couldn&apos;t load the configuration. Reload the page.</p>;
  }
  const text = read.state === "declared" ? read.intent.patches : undefined;
  const parts = inOrder(layers.data?.items ?? []).filter((l) => reaches(l.target, m, l.matched) !== "no");
  // A report read before a save is of the version before, whatever it said when it was read: it is
  // shown as outdated until the agent compares the machine with the version held now.
  const held = read.state === "declared" ? read.intent.version : undefined;
  const r = report.data && held !== undefined && report.data.comparison === "current" && report.data.intentVersion !== held ? { ...report.data, comparison: "outdated" as const } : report.data;
  // A viewer knows the base by the paths the machine's report names.
  const base = Boolean(text) || (!operator && read.state === "declared" && Boolean(r?.paths.some((x) => !x.layerId)));
  const worst = r ? worstOf(r) : "notCompared";
  const st = states.find((s) => s.state === worst);
  const bad = offOf(r).n;
  const never = cannotCompare(r, now);
  const unread = layers.isError && !layers.data;
  return (
    <>
      <p className="stl mp-s">
        {read.state === "none" ? (
          <b>No configuration yet</b>
        ) : !r ? (
          <b>{report.isError ? "Couldn't load sync status" : "Loading…"}</b>
        ) : worst === "notCompared" ? (
          <b>Unknown</b>
        ) : !st ? (
          <b>
            {worst}: {plural(bad, "field")}
          </b>
        ) : worst === "matches" ? (
          <b>In sync</b>
        ) : (
          <b>
            {st.state === "invalid" ? "Invalid" : "Out of sync"}: {plural(bad, "field")}
          </b>
        )}
        {r && r.comparison !== "none" && <span>version {r.intentVersion}</span>}
        {r?.comparison === "outdated" && <span>not compared with the current version yet</span>}
      </p>
      <div className="grid">
        <section className="panel c8" aria-labelledby="mp-h">
          <div className="ph">
            <h2 id="mp-h" title="When patches set the same field, the highest priority wins: machine, label, role, all machines.">Patches</h2>
            {!unread && <span className="tag">{count((base ? 1 : 0) + parts.length)}</span>}
          </div>
          {unread && <p className="note">Couldn&apos;t load patches: {failure(layers.error)}.</p>}
          {unread && !base ? null : !base && !parts.length ? (
            <div className="empty-st">
              {read.state === "none" ? (
                <p>
                  No configuration yet. <Link to={`/clusters/${m.clusterId}/intent`}>Import configuration</Link>
                </p>
              ) : (
                <>
                  <p>No patches</p>
                  <button type="button" className="btn primary" onClick={onPatch}>
                    Patch machine
                  </button>
                </>
              )}
            </div>
          ) : (
            <ol className="layers">
              {base && (
                <li>
                  <div className="lh">
                    <b>All machines</b>
                    <span className="sp" />
                    <Link className="btn sm" to={`/clusters/${c.id}/intent`}>
                      Open
                    </Link>
                  </div>
                  {report.data && <MachinePartLine s={machinePartState(r, "")} />}
                  <details className="fold">
                    <summary>YAML</summary>
                    {text ? <pre className="code">{text}</pre> : <p className="dim">Requires the operator role</p>}
                  </details>
                </li>
              )}
              {parts.map((l) => {
                const mine = l.target.kind === "machine";
                return (
                  <li key={l.id}>
                    <div className="lh">
                      <b>{mine ? "This machine" : l.target.kind === "role" ? `${roleWords(m.role, true)}` : targetWords(l.target)}</b>
                      <span className="dim">
                        saved {utc(l.savedAt)}
                      </span>
                      <span className="sp" />
                      {mine ? (
                        <button type="button" className="btn sm" onClick={onPatch}>
                          Edit
                        </button>
                      ) : (
                        <Link className="btn sm" to={`/clusters/${c.id}/intent/layers/${encodeURIComponent(l.id)}`}>
                          Open
                        </Link>
                      )}
                    </div>
                    {report.data && !l.refused && <MachinePartLine s={machinePartState(r, l.id)} />}
                    {l.refused ? (
                      <p className="why">Invalid patch. Edit or delete it.</p>
                    ) : (
                      <details className="fold" open={mine}>
                        <summary>YAML</summary>
                        {l.patches === undefined && !operator ? <p className="dim">Requires the operator role</p> : <pre className="code">{l.patches}</pre>}
                      </details>
                    )}
                  </li>
                );
              })}
            </ol>
          )}
        </section>
        <section className="panel c4" aria-labelledby="mi-h">
          {r && r.comparison !== "none" ? (
            <MachineIntent machineId={m.id} clusterId={c.id} />
          ) : (
            <>
              <h2 id="mi-h">Sync status</h2>
              <p className="cl-note">
                {r?.notCompared && never ? (
                  <>
                    <Status tone="warn" word="Unknown" /> {whyNot(r.notCompared.reason).what.replace(/^./, (x) => x.toUpperCase())}, since{" "}
                    <time dateTime={r.notCompared.since}>{utc(r.notCompared.since)}</time>. {whyNot(r.notCompared.reason).next}
                  </>
                ) : r ? (
                  <>
                    <Status tone="off" word="Unknown" /> Not compared yet
                  </>
                ) : report.isError ? (
                  `Couldn't load sync status: ${failure(report.error)}.`
                ) : (
                  "Loading…"
                )}
              </p>
            </>
          )}
        </section>
      </div>
    </>
  );
}

/** One part of the intent on one machine: matches, differs or invalid on how many of its paths, or not compared. */
function MachinePartLine({ s }: { s: MachinePartState }) {
  const x = shown(s.state);
  const word = s.state === "notCompared" ? "Unknown" : s.state === "matches" ? x.word : `${x.word}: ${plural(s.bad, "field")}`;
  return (
    <p className="lst">
      <Status tone={s.state === "notCompared" ? "off" : x.tone} word={word} />
      <First p={s.first} />
    </p>
  );
}
