// The Patches tab of a machine: the parts of its cluster's intent that reach
// it, in the order they take effect (the cluster's text, its role, node
// labels, the machine itself), and how the machine stands against the
// intent as its agent last reported it. A labels layer is listed with what
// it asks of the node: the contract does not give a node's labels, so
// whether it reaches the machine is the agent's to say. Each part says how
// its paths stand on the machine, from the report's paths of that part
// (the text's carry no layer): matches, differs or invalid on how many, or
// not compared, with the first path not matched. "Patch this machine" (key p,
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
import { inOrder, labelsText, reaches, roleWords, targetWords } from "../lib/layers";
import { type MachinePartState, machinePartState } from "../lib/machinepart";
import { Status } from "../ui/bits";
import { useNow } from "../lib/useNow";
import { isRendered } from "../lib/intentform";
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
    return <p className="note">The hub did not answer: {read.message}.</p>;
  }
  const text = read.state === "declared" ? read.intent.patches : undefined;
  const parts = inOrder(layers.data?.items ?? []).filter((l) => reaches(l.target, m, l.matched) !== "no");
  // A report read before a save is of the version before, whatever it said when it was read: it is
  // shown as outdated until the agent compares the machine with the version held now.
  // A report of the whole and of the settings form names only what does not match.
  const sparse = read.state === "declared" && isRendered(read.intent);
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
          <b>{report.isError ? "Comparison not read" : "Loading…"}</b>
        ) : worst === "notCompared" ? (
          <b>{never ? "Cannot be compared" : "Not compared yet"}</b>
        ) : !st ? (
          <b>
            {worst} on {plural(bad, "path")}
          </b>
        ) : worst === "matches" ? (
          <b>Matches the intent</b>
        ) : st.state === "extra" ? (
          <b>Set only on the machine: {plural(bad, "path")}</b>
        ) : (
          <b>
            {st.word === "invalid" ? "Invalid" : st.word === "differs" ? "Differs" : "Absent"} on {plural(bad, "path")}
          </b>
        )}
        {r && r.comparison !== "none" && <span>version {r.intentVersion}</span>}
        {r?.comparison === "outdated" && <span>an older version: not compared to the current one yet</span>}
      </p>
      <div className="grid">
        <section className="panel c8" aria-labelledby="mp-h">
          <div className="ph">
            <h2 id="mp-h">What reaches this machine</h2>
            {!unread && <span className="tag">{count((base ? 1 : 0) + parts.length)}</span>}
            <span className="sub">narrower wins: this machine, then a label, then the role, then the base</span>
          </div>
          {unread && <p className="note">The patches were not read: {failure(layers.error)}.</p>}
          {unread && !base ? null : !base && !parts.length ? (
            <div className="empty-st">
              {read.state === "none" ? (
                <p>
                  The cluster has no configuration yet. <Link to={`/clusters/${m.clusterId}/intent`}>Import it first</Link>.
                </p>
              ) : (
                <>
                  <p>No patch of the cluster&apos;s intent reaches {m.hostname}.</p>
                  <button type="button" className="btn primary" onClick={onPatch}>
                    Patch this machine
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
                    <span className="dim">the base</span>
                    <span className="sp" />
                    <Link className="btn sm" to={`/clusters/${c.id}/intent`}>
                      Open
                    </Link>
                  </div>
                  {report.data && <MachinePartLine s={machinePartState(r, "", sparse)} />}
                  <details className="fold">
                    <summary>Text</summary>
                    {text ? <pre className="code">{text}</pre> : <p className="dim">Only operators of this cluster read the text.</p>}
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
                        {l.target.kind === "labels" ? `if its node has ${labelsText((l.target as { labels: Record<string, string> }).labels)}; ` : ""}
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
                    {report.data && !l.refused && <MachinePartLine s={machinePartState(r, l.id, sparse)} />}
                    {l.refused ? (
                      <p className="why">This hub refuses this patch: replace it.</p>
                    ) : (
                      <details className="fold" open={mine}>
                        <summary>Text</summary>
                        {l.patches === undefined && !operator ? <p className="dim">Only operators of this cluster read the text.</p> : <pre className="code">{l.patches}</pre>}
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
              <h2 id="mi-h">Against the declared configuration</h2>
              <p className="cl-note">
                {r?.notCompared && never ? (
                  <>
                    <Status tone="warn" word="cannot be compared" /> {whyNot(r.notCompared.reason).what.replace(/^./, (x) => x.toUpperCase())}, since{" "}
                    <time dateTime={r.notCompared.since}>{utc(r.notCompared.since)}</time>. {whyNot(r.notCompared.reason).next}
                  </>
                ) : r ? (
                  <>
                    <Status tone="off" word="not compared" /> The agent has not compared this machine yet.
                  </>
                ) : report.isError ? (
                  `The comparison was not read: ${failure(report.error)}.`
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

/** One part of the intent on one machine: matches, differs or invalid on how many of its paths, not compared, or none of its paths here. */
function MachinePartLine({ s }: { s: MachinePartState }) {
  const x = shown(s.state);
  const word = s.state === "notCompared" ? "not compared" : s.state === "none" ? "none of its paths here" : s.state === "matches" ? x.word : `${x.word} on ${plural(s.bad, "path")}`;
  return (
    <p className="lst">
      <Status tone={s.state === "notCompared" || s.state === "none" ? "off" : x.tone} word={word} />
      <First p={s.first} />
    </p>
  );
}
