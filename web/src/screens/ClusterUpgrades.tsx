// A cluster's upgrades of Talos and Kubernetes (the item "Upgrades" of its
// tree, only where its agent manages): the newest requests the hub keeps,
// filtered by state (/clusters/<id>/upgrades), and one request on its own
// address (/clusters/<id>/upgrades/<request>): its machines in the order
// the agent takes them, each with its step, version and time; Pause after
// this machine, Continue (one step in step mode), Run the rest without
// pauses and Stop; where a paused request waits and what Continue runs;
// what a stopped upgrade left on a machine with the command that finishes
// it, and what a Kubernetes upgrade leaves to its owner. Followed live
// through the one event stream per tab (upgradeRequest events). The wizard
// that makes a request is its own screen (ClusterUpgradeNew.tsx,
// /clusters/<id>/upgrades/new).

import "../styles/config.css";
import "../styles/apply.css";
import "../styles/upgrade.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, useMemo, useRef, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import {
  cancelUpgradeRequest,
  getGetUpgradeRequestQueryKey,
  getGetClusterComponentsQueryOptions,
  getGetUpgradeRequestQueryOptions,
  getListUpgradeRequestsQueryOptions,
  pauseUpgradeRequest,
  deleteHeldPods,
  resumeUpgradeRequest,
  runUpgradeRequestWithoutPauses,
} from "../api/gen/minosd";
import type { Cluster, MachineUpgradeProgress, PodPick, UpgradeManifestsStep, UpgradeProblem, UpgradeRequest, UpgradeRequestState } from "../api/gen/minosd.schemas";
import { hms, ranOrder, took } from "../lib/apply";
import { canOperate, failure } from "../lib/applyStart";
import { mixedControlPlane } from "../lib/components";
import { ago, count, plural, utc } from "../lib/format";
import {
  commandVersion,
  kindName,
  kubeRound,
  leftOn,
  liveMachines,
  machineChips,
  machineWord,
  machineReasonWords,
  machineWhy,
  machineState,
  manifestsLeft,
  manifestsMark,
  pausedWords,
  pausesOf,
  proxyVersionOnly,
  requestMark,
  requestReasonWords,
  requestWhy,
  rounds,
  runningWords,
  stepWords,
  type UpgradeAction,
  upgradeBlocked,
  upgradeConflictWords,
  upgradeOpen,
  upgradeProgress,
} from "../lib/upgrade";
import { findingName } from "../lib/upgradecheck";
import { type Files, loadFiles, withFiles } from "../lib/minosctl";
import { useNow } from "../lib/useNow";
import { Icon } from "../shell/icons";
import { meQuery } from "../shell/session";
import { CheckWithout } from "../ui/bits";
import { Cmds } from "../ui/cluster";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useClusterMachines } from "../ui/clusterMachines";
import { PageHead } from "../ui/head";
import { StateBadge } from "../ui/page";
import { Card, Details } from "../ui/parts";
import { ResumeLink } from "../ui/ManageSwitch";
import { Who } from "../ui/who";
import { EndpointHint } from "../ui/endpointhint";
import { HeldDelete, HeldPods, HeldWait, HoldHints, WaitingPods, type HeldPick } from "./HeldPods";

/** The calls of the page's buttons that name no pod. */
const CALLS = { stop: cancelUpgradeRequest, resume: resumeUpgradeRequest, pause: pauseUpgradeRequest, rest: runUpgradeRequestWithoutPauses };

export default function ClusterUpgrades() {
  return <ClusterFrame>{(c) => <Page c={c} />}</ClusterFrame>;
}

function Page({ c }: { c: Cluster }) {
  const { uid } = useParams();
  const [search] = useSearchParams();
  const me = useQuery(meQuery());
  const operator = canOperate(me.data, c.id);
  if (uid) {
    return <One c={c} uid={uid} operator={operator} />;
  }
  const why = upgradeBlocked(c, operator);
  return (
    <>
      <PageHead
        facts="the newest 100 are kept"
        actions={
          me.isPending ? undefined : why ? (
            <span className="apb">
              <button type="button" className="btn" disabled aria-describedby="up-why">
                <Icon name="play" />
                Upgrade…
              </button>
              <span id="up-why" className="fhint">
                {why}
              </span>
              <ResumeLink c={c} />
            </span>
          ) : (
            <Link className="btn primary" to={`/clusters/${c.id}/upgrades/new`}>
              <Icon name="play" />
              Upgrade…
            </Link>
          )
        }
      />
      {c.attachment.mode === "manage" ? <History c={c} filter={search.get("state") ?? ""} /> : <p className="note">Observed only: this cluster's agent upgrades nothing.</p>}
    </>
  );
}

// ---------------------------------------------------------------- the list

const OPEN: UpgradeRequestState[] = ["pending", "sent", "running", "paused"];
const FILTERS: { key: string; label: string; states?: UpgradeRequestState[] }[] = [
  { key: "", label: "All" },
  { key: "open", label: "Open", states: OPEN },
  { key: "done", label: "Done", states: ["done"] },
  { key: "failed", label: "Failed", states: ["failed"] },
  { key: "canceled", label: "Stopped", states: ["canceled"] },
];

function Badge({ state }: { state: string }) {
  const [tone, word] = requestMark(state);
  return <StateBadge tone={tone} word={word} />;
}

/** The newest requests the hub keeps, filtered by state on the server; a row opens its request. */
function History({ c, filter }: { c: Cluster; filter: string }) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const now = useNow();
  const f = FILTERS.find((x) => x.key === filter) ?? FILTERS[0];
  const list = useQuery(getListUpgradeRequestsQueryOptions(c.id, { pageSize: 100, ...(f?.states ? { state: f.states } : {}) }));
  const items = list.data?.items;
  const path = (r: UpgradeRequest) => `/clusters/${c.id}/upgrades/${r.id}`;
  const seed = (r: UpgradeRequest) => client.setQueryData(getGetUpgradeRequestQueryKey(c.id, r.id), r);
  return (
    <section className="panel" aria-labelledby="uh-h">
      <div className="ph">
        <h2 id="uh-h">Newest first</h2>
      </div>
      <div className="toolbar">
        <span className="dim">State</span>
        <div className="seg" role="group" aria-label="State">
          {FILTERS.map((x) => (
            <button
              key={x.key}
              type="button"
              className="chip"
              aria-pressed={x.key === (f?.key ?? "")}
              onClick={() => navigate(`/clusters/${c.id}/upgrades${x.key ? `?state=${x.key}` : ""}`, { replace: true })}
            >
              {x.label}
            </button>
          ))}
        </div>
      </div>
      {list.isError && !items ? (
        <p className="note">Not read: {failure(list.error)}.</p>
      ) : !items ? (
        <p className="note dim">&nbsp;</p>
      ) : !items.length ? (
        <p className="note">{f?.key ? "None in this state." : "No upgrade yet."}</p>
      ) : (
        <table className="t hist" aria-label="Upgrades, newest first">
          <thead>
            <tr>
              <th className="w-ver">To</th>
              <th className="w-st">State</th>
              <th>Machines</th>
              <th className="opt w-by">Asked by</th>
              <th className="w-at">Asked, UTC</th>
              <th className="opt w-took">Took</th>
            </tr>
          </thead>
          <tbody>
            {items.map((r) => {
              const pr = upgradeProgress(r.machines);
              const why = r.reason && r.reason !== "canceled" ? requestReasonWords(r.reason) : "";
              return (
                <tr
                  key={r.id}
                  className={r.state === "failed" ? "click bad" : "click"}
                  onClick={(e) => {
                    if (!(e.target instanceof Element && e.target.closest("a"))) {
                      seed(r);
                      navigate(path(r));
                    }
                  }}
                >
                  <td>
                    <Link to={path(r)} onClick={() => seed(r)} data-row>
                      {kindName(r.kind)} <span className="mono">{r.toVersion}</span>
                    </Link>
                  </td>
                  <td>
                    <Badge state={r.state} />
                  </td>
                  <td className="wrap">
                    <span data-row>{pr.n ? `${count(pr.done)} of ${count(pr.n)} done` : "not reported yet"}</span>
                    {why && <span className="wy">{why}</span>}
                    {pr.n > 0 && (
                      <span className={pr.bad ? "bar4 err" : "bar4"} aria-hidden="true">
                        <i style={{ width: `${Math.round((100 * pr.done) / pr.n)}%` }} />
                      </span>
                    )}
                  </td>
                  <td className="opt">
                    <Who a={r.requestedBy} compact />
                  </td>
                  <td className="wrap">
                    <span data-row>{utc(r.createdAt).slice(0, 16)}</span>
                    <span className="wy" data-row>
                      {ago(r.createdAt, now)} ago
                    </span>
                  </td>
                  <td className="opt">
                    <span data-row>{took(r.createdAt, r.endedAt) || "–"}</span>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      )}
    </section>
  );
}

// ---------------------------------------------------------------- one request

function One({ c, uid, operator }: { c: Cluster; uid: string; operator: boolean }) {
  const q = useQuery(getGetUpgradeRequestQueryOptions(c.id, uid));
  const all = useClusterMachines(c.id);
  // A Kubernetes request that ended short of done may leave the control
  // plane mixed: the components the agent read after its end say so.
  const r = q.data;
  const short = Boolean(r && r.kind === "kubernetes" && !upgradeOpen(r) && r.state !== "done");
  const comps = useQuery({ ...getGetClusterComponentsQueryOptions(c.id), enabled: short });
  // Drawn once the machines' names are known (or cannot be), so that nothing moves when they arrive.
  if ((!q.data && !q.isError) || !all.settled || (short && comps.isPending)) {
    return <p className="note dim">Loading…</p>;
  }
  if (!q.data) {
    return (
      <p className="note stale" role="status">
        {q.error instanceof ApiError && q.error.status === 404 ? "The hub has no upgrade with this id: it keeps the newest 100 of a cluster." : `This upgrade was not read: ${failure(q.error)}.`}
      </p>
    );
  }
  const read = comps.data?.observedAt;
  const mixed = short && read && q.data.endedAt && Date.parse(read) >= Date.parse(q.data.endedAt) ? mixedControlPlane(comps.data) : undefined;
  return <Progress c={c} r={q.data} operator={operator} hosts={all.hostnames} byAddress={new Map(all.machines.flatMap((m) => m.addresses.map((a): [string, string] => [a, m.hostname])))} mixed={mixed && read ? { ...mixed, read } : undefined} />;
}

/**
 * The phases of a rollout in the order the agent took them (ranOrder), then its report's for what has not begun: control planes, the first worker alone, then the
 * workers; a control plane after a worker is the machine the agent runs on, put off to the end because no standby agent was ready.
 */
function phases(r: UpgradeRequest): { title: string; round?: number; ms: MachineUpgradeProgress[] }[] {
  const reached = ranOrder(
    r.machines.filter((m) => m.state !== "notChosen"),
    (m) => m.startedAt,
  );
  const firstWorker = reached.findIndex((m) => !m.controlPlane);
  const cps = firstWorker < 0 ? reached : reached.slice(0, firstWorker);
  const rest = firstWorker < 0 ? [] : reached.slice(firstWorker);
  const ws = rest.filter((m) => !m.controlPlane);
  const last = rest.filter((m) => m.controlPlane);
  const at = r.pauseAfterEachStep ? "one at a time, a pause after each" : r.workersAtOnce && r.workersAtOnce !== "1" ? `${r.workersAtOnce.replace(/%$/, " %")} at once` : "one at a time";
  const round = kubeRound(r);
  return [
    { title: r.kind === "kubernetes" && cps.length > 1 && !round ? "Control planes, one at a time, kubelets last" : "Control planes, one at a time", round, ms: cps },
    { title: pausesOf(r) === "first" ? "First worker, then a pause" : "First worker, alone", ms: ws.slice(0, 1) },
    { title: `Workers, ${at}`, ms: ws.slice(1) },
    { title: "Last: the machine the agent runs on", ms: last },
    { title: "Not chosen", ms: r.machines.filter((m) => m.state === "notChosen") },
  ].filter((g) => g.ms.length > 0);
}

/** Which of its rounds over the control planes a Kubernetes request is in, in the heading of their rows. */
function Round({ n, of }: { n: number; of: string[] }) {
  return (
    <>
      {" · "}
      <b className="rnd">
        round {n} of {of.length}: {of[n - 1]}
      </b>
      {n < of.length && (
        <>
          {" "}
          <span className="dim">· then {of[n]}</span>
        </>
      )}
    </>
  );
}

/** The columns of the machines' table, after the phases' rows. */
const COLS = 5;

/** A machine's steps as chips: done in green with a tick, the current one with a spinner, a failed one in red, the rest grey; each keeps its place so that nothing moves as they change. */
function Chips({ chips }: { chips: { name: string; state: string }[] }) {
  if (!chips.length) {
    return <span data-row>–</span>;
  }
  return (
    <span className="cs" data-row>
      {chips.map((c) => (
        <span key={c.name} className={`c ${c.state}`}>
          <i aria-hidden="true">{c.state === "done" ? <Icon name="tick" className="i mk" /> : c.state === "fail" ? <Icon name="x" className="i mk" /> : c.state === "now" ? <span className="spin" /> : ""}</i>
          {c.name}
          {c.state !== "todo" && <span className="vh">, {c.state === "now" ? "now" : c.state === "fail" ? "failed" : "done"}</span>}
        </span>
      ))}
    </span>
  );
}

/** A state word, with a spinner while the agent is at work on it. */
function StateWord({ tone, word, live }: { tone: string; word: string; live: boolean }) {
  return (
    <b className={`sw ${tone}`}>
      {live && <span className="spin" aria-hidden="true" />}
      {word}
    </b>
  );
}

/** The last step of a Kubernetes request, under the machines: its state, why, and the control plane its manifests came from. */
function ManifestsRow({ s, to, name, open }: { s: UpgradeManifestsStep; to: string; name: string | undefined; open: boolean }) {
  const [tone, word] = manifestsMark(s.state, open);
  const live = open && s.state === "syncingManifests";
  // A read that failed may be of another control plane or of the
  // inventory: the row's machine is only the last one tried from. On a
  // final request a step that never read one says nothing of what is yet.
  const from = !name ? (open ? "no control plane read yet" : "") : s.reason === "manifestsUnread" ? "the last control plane the sync was tried from" : "read from this control plane";
  const why = machineReasonWords(s.reason);
  return (
    <>
      <tr className="phase">
        <th colSpan={COLS} scope="colgroup">
          Bootstrap manifests, after every machine
        </th>
      </tr>
      <tr className={live ? "now" : tone === "crit" ? "bad" : undefined}>
        <td className="host">
          <b data-row>{name ?? "–"}</b>
          <span className="mono dim" data-row>
            {name && s.machine && name !== s.machine ? `${s.machine} · ` : ""}
            {from}
          </span>
        </td>
        <td className="rsn">
          <StateWord tone={tone} word={word} live={live} />
          {why && <span className={tone === "crit" ? "wy crit" : "wy dim"}> {why}</span>}
        </td>
        <td>
          <Chips chips={[{ name: "sync", state: s.state === "done" ? "done" : live ? "now" : tone === "crit" ? "fail" : "todo" }]} />
        </td>
        <td className="mono">
          <span data-row>{s.state === "done" ? to : "–"}</span>
        </td>
        <td className="tm">
          <span data-row>{s.startedAt && s.endedAt ? took(s.startedAt, s.endedAt) || "–" : "–"}</span>
        </td>
      </tr>
    </>
  );
}

export function Progress({
  c,
  r,
  operator,
  hosts,
  byAddress,
  mixed,
}: {
  c: Cluster;
  r: UpgradeRequest;
  operator: boolean;
  hosts: Map<string, string>;
  byAddress: Map<string, string>;
  /** The control plane as the agent read it after the request ended, when it is mixed. */
  mixed?: NonNullable<ReturnType<typeof mixedControlPlane>> & { read: string };
}) {
  const client = useQueryClient();
  const open = upgradeOpen(r);
  const now = useNow(open ? 1000 : 60_000);
  const head = useRef<HTMLElement>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const name = (m: Pick<MachineUpgradeProgress, "machine" | "machineId">) => (m.machineId && hosts.get(m.machineId)) || byAddress.get(m.machine) || m.machine;
  const act = async (what: Exclude<UpgradeAction, "start">, picks: PodPick[] = []) => {
    if (busy) {
      return;
    }
    setBusy(true);
    setErr("");
    try {
      const fresh =
        what === "deletePods"
          ? await deleteHeldPods(c.id, r.id, { pods: picks })
          : await (what === "resume" && picks.length > 0 ? resumeUpgradeRequest(c.id, r.id, { deletePods: picks }) : CALLS[what](c.id, r.id));
      setPick({ uids: new Set() });
      client.setQueryData(getGetUpgradeRequestQueryKey(c.id, r.id), fresh);
      head.current?.focus();
    } catch (e) {
      const conflict = e instanceof ApiError && e.status === 409 ? (e.problem as UpgradeProblem | undefined)?.conflict : undefined;
      setErr(conflict !== undefined ? upgradeConflictWords(conflict, what) : `Not sent: ${failure(e)}.`);
    } finally {
      await client.invalidateQueries({ queryKey: getGetUpgradeRequestQueryKey(c.id, r.id) });
      setBusy(false);
    }
  };
  const pr = upgradeProgress(r.machines);
  const kube = r.kind === "kubernetes";
  const paused = r.state === "paused";
  const mayAct = operator && open && !r.cancelRequested;
  // One way to each thing: a request not in step mode is paused with Pause;
  // in step mode Continue runs one step and Run the rest ends the pauses.
  const canPause = mayAct && (r.state === "sent" || r.state === "running") && !r.pauseAfterEachStep;
  const canResume = mayAct && paused;
  const canRest = mayAct && r.pauseAfterEachStep;
  const next = paused && r.nextStep ? stepWords(r.nextStep, name(r.nextStep), r.machines.find((m) => m.machine === r.nextStep?.machine)) : undefined;
  // A pause on a disruption budget: the pods are picked under the machine's row, and Continue tries the machine again.
  const held = paused && r.pausedFor === "drainHeld" && r.nextStep ? name(r.nextStep) : undefined;
  // Every machine the pause holds: the one it names and the others of its batch said drainHeld.
  const heldOn = held
    ? r.machines.filter((m) => (m.machine === r.nextStep?.machine || m.reason === "drainHeld") && ((m.holds?.length ?? 0) > 0 || (m.waiting?.length ?? 0) > 0))
    : [];
  // The machines a running request waits on (before the cordon, or in the drain).
  const waitOn = !paused && open ? r.machines.filter((m) => m.heldUntil && (m.holds?.length ?? 0) > 0) : [];
  // The agent takes picks while it waits: the boxes and the bar of the pause come forward to the wait.
  const mayPick = waitOn.filter((m) => m.takesPicks);
  // Picks are of one pause: the next one (a new pausedAt) starts with none.
  const [pick, setPick] = useState<{ at?: string; uids: ReadonlySet<string> }>({ uids: new Set() });
  const picked: ReadonlySet<string> = pick.at === r.pausedAt ? pick.uids : new Set();
  const flip = (uid: string) => {
    const n = new Set(picked);
    if (!n.delete(uid)) {
      n.add(uid);
    }
    setPick({ at: r.pausedAt, uids: n });
  };
  // A pod no longer held (the agent read again) is no longer picked.
  const picks: HeldPick[] = [...heldOn, ...mayPick].flatMap((m) =>
    (m.holds ?? [])
      .filter((h) => picked.has(h.podUid))
      .map((h) => ({ namespace: h.namespace, pod: h.pod, podUid: h.podUid, machine: name(m), installs: !paused && !kube && m.state === "pending" })),
  );
  const at = liveMachines(r)[0];
  const left = useMemo(
    () =>
      r.machines.flatMap((m) => {
        const l = leftOn(m, r.toVersion, (m.machineId && hosts.get(m.machineId)) || byAddress.get(m.machine), !open, r.drain);
        return l ? [{ m, ...l }] : [];
      }),
    [r, hosts, byAddress, open],
  );
  const line = stateLine(r, at ? name(at) : undefined, next, name, heldOn.map(name), now);
  const chosen = r.machineIds?.length;
  const finish = manifestsLeft(r);
  // The owner's files and contexts, so that talosctl and kubectl never fall back to the current context.
  const files = loadFiles(c.id);
  const ms = r.manifests;
  const pauses = pausesOf(r);
  return (
    <div className="ap">
      <PageHead
        title={`Upgrade ${kindName(r.kind)} to ${r.toVersion}`}
        trail={[{ label: r.toVersion }]}
        badge={<Badge state={r.state} />}
        facts={
          <span data-row>
            Asked {utc(r.createdAt)} by <Who a={r.requestedBy} compact />
            {r.endedAt ? ` · ended ${hms(r.endedAt)}` : ""} · {took(r.createdAt, r.endedAt || (open ? new Date(now).toISOString() : undefined))}
          </span>
        }
        actions={
          <>
            {canResume && (
              <button type="button" className="btn primary" disabled={busy} onClick={() => void act("resume")}>
                <Icon name="play" />
                {held ? `Continue: try ${held} again` : next ? `Continue: ${next}` : "Continue"}
              </button>
            )}
            {canRest && (
              <button type="button" className="btn" disabled={busy} onClick={() => void act("rest")}>
                Run the rest without pauses
              </button>
            )}
            {canPause && (
              <button type="button" className="btn" disabled={busy} onClick={() => void act("pause")}>
                {kube ? "Pause after this step" : "Pause after this machine"}
              </button>
            )}
            {mayAct && (
              <button type="button" className="btn danger" disabled={busy} onClick={() => void act("stop")}>
                <Icon name="x" />
                {r.state === "pending" || paused ? "Cancel" : "Stop after this machine"}
              </button>
            )}
          </>
        }
      />
      {err && (
        <div className="live-s bad" role="alert">
          <span>
            <b>Not sent.</b> {err}
          </span>
        </div>
      )}
      <section className="panel prog" aria-label="Progress" ref={head} tabIndex={-1}>
        <div className="hd">
          {pr.n > 0 && r.state !== "running" && (
            <b className="big" data-row>
              {r.state === "done" ? `Done on ${plural(pr.n, "machine")}` : `${count(pr.done)} of ${count(pr.n)} done`}
            </b>
          )}
          <span className={`stline ${line.tone}`} role={line.tone === "bad" ? "alert" : "status"}>
            {line.text}
          </span>
        </div>
        {r.refusedBecause === "membersUnknown" && <EndpointHint clusterId={c.id} />}
        {pr.n > 0 && (
          <div className={pr.bad ? "bar4 err" : r.state === "done" ? "bar4 ok" : "bar4"} aria-hidden="true">
            <i style={{ width: `${Math.round((100 * (pr.done + pr.active / 2)) / pr.n)}%` }} />
          </div>
        )}
      </section>
      <div className="cm">
        <div className="col">
          <section className="panel" aria-labelledby="um-h">
            <div className="ph">
              <h2 id="um-h">Machines</h2>
              <span className="dim">in the order they run</span>
            </div>
            {r.machines.length === 0 ? (
              <p className="note">{open ? "Listed once the agent takes the request." : "The agent reported no machine."}</p>
            ) : (
              <table className="t mr um" aria-label="Machines, in the order the agent takes them">
                <colgroup>
                  <col className="w-host" />
                  <col className="w-ust" />
                  <col />
                  <col className="w-ver" />
                  <col className="w-took" />
                </colgroup>
                <thead>
                  <tr>
                    <th>Machine</th>
                    <th>State</th>
                    <th>Steps</th>
                    <th>{kube ? "Kubelet" : "Talos"}</th>
                    {/* A Kubernetes request takes every API server before the next component: a control plane's time spans the others' turns. */}
                    <th>{kube && r.machines.filter((m) => m.controlPlane).length > 1 ? "Span" : "Took"}</th>
                  </tr>
                </thead>
                <tbody>
                  {phases(r).map((g) => (
                    <Fragment key={g.title}>
                      <tr className="phase">
                        <th colSpan={COLS} scope="colgroup">
                          {g.title}
                          {g.round ? <Round n={g.round} of={rounds(r)} /> : null}
                        </th>
                      </tr>
                      {g.ms.map((m) => {
                        const st = machineState(m, r);
                        const isNext = paused && r.nextStep?.machine === m.machine;
                        // The step is in the chips and the line above; the reason is said once the agent is not at work on it.
                        const holds = heldOn.includes(m) ? (m.holds ?? []) : [];
                        const waiting = heldOn.includes(m) ? (m.waiting ?? []) : [];
                        // The request waits for this machine's holds (before its cordon, or in its drain): shown as at the pause, with its boxes where the agent takes picks now.
                        const waitsFor = waitOn.includes(m) ? (m.holds ?? []) : [];
                        const picksNow = mayPick.includes(m);
                        const deletions = (r.podDeletions ?? []).filter((d) => d.machine === m.machine);
                        const deleted = deletions.some((d) => d.deletedAt);
                        const why =
                          holds.length > 0 || waiting.length > 0
                            ? machineReasonWords("drainHeld")
                            : waitsFor.length > 0
                              ? "a disruption budget holds the drain"
                              : isNext && next
                                ? `next: ${next}`
                                : st.live
                                  ? ""
                                  : machineWhy(m, (addr) => name({ machine: addr }));
                        const shown = name(m);
                        return (
                          <Fragment key={m.machine}>
                          <tr className={st.live ? "now" : st.tone === "crit" || st.tone === "warn" ? "bad" : undefined}>
                            <td className="host">
                              <b data-row>{shown}</b>
                              {shown !== m.machine && (
                                <span className="mono dim" data-row>
                                  {m.machine}
                                </span>
                              )}
                            </td>
                            <td className="rsn">
                              <StateWord {...st} />
                              {why && <span className={st.tone === "crit" ? "wy crit" : "wy dim"}> {why}</span>}
                            </td>
                            <td>
                              <Chips chips={machineChips(m, r)} />
                            </td>
                            <td className="mono">
                              <span data-row>{m.state === "done" ? `${m.fromVersion ? `${m.fromVersion} → ` : ""}${r.toVersion}` : m.state === "alreadyAt" ? r.toVersion : (m.fromVersion ?? "–")}</span>
                            </td>
                            <td className="tm">
                              {/* A control plane that waits for its kubelet is not at work: its clock stops (the contract keeps no time for where it stopped). */}
                              <span data-row>{m.endedAt ? took(m.startedAt, m.endedAt) || "–" : st.live && m.startedAt ? took(m.startedAt, new Date(now).toISOString()) : "–"}</span>
                            </td>
                          </tr>
                          {(holds.length > 0 || waiting.length > 0) && (
                            <tr className="heldrow">
                              <td colSpan={COLS} className="held">
                                {holds.length > 0 && <HeldPods machine={shown} holds={holds} deletions={deletions} picked={picked} onFlip={flip} mayAct={canResume} busy={busy} />}
                                {holds.length > 0 && <HoldHints holds={holds} paused />}
                                {waiting.length > 0 && <WaitingPods pods={waiting} />}
                              </td>
                            </tr>
                          )}
                          {waitsFor.length > 0 && m.heldUntil && (
                            <tr className="heldrow">
                              <td colSpan={COLS} className="held">
                                {picksNow ? (
                                  <HeldPods machine={shown} holds={waitsFor} deletions={deletions} picked={picked} onFlip={flip} mayAct={mayAct} busy={busy} />
                                ) : (
                                  <HeldPods machine={shown} holds={waitsFor} deletions={deletions} />
                                )}
                                <HeldWait until={m.heldUntil} now={now} givesBack={m.state === "draining" && m.reason === "cordonedByRun"} />
                                <HoldHints holds={waitsFor} paused={false} below={picksNow} />
                              </td>
                            </tr>
                          )}
                          {deleted && holds.length === 0 && waitsFor.length === 0 && (
                            <tr className="heldrow">
                              <td colSpan={COLS} className="held">
                                <HeldPods machine={shown} holds={[]} deletions={deletions} />
                              </td>
                            </tr>
                          )}
                          </Fragment>
                        );
                      })}
                    </Fragment>
                  ))}
                  {ms && <ManifestsRow s={ms} to={r.toVersion} name={ms.machine ? name({ machine: ms.machine, machineId: ms.machineId }) : undefined} open={open} />}
                </tbody>
              </table>
            )}
            {heldOn.length > 0 && <HeldDelete picks={picks} mayAct={canResume} busy={busy} onDelete={(p) => void act("resume", p)} />}
            {mayPick.length > 0 && <HeldDelete waits picks={picks} mayAct={mayAct} busy={busy} onDelete={(p) => void act("deletePods", p)} />}
            {kube && proxyVersionOnly(r) && <p className="fhint ufoot">{proxyVersionOnly(r)}</p>}
            <p className="fhint ufoot">Stop is not a rollback: machines already upgraded stay upgraded.</p>
          </section>
        </div>
        <div className="col">
          {mixed && <MixedCard mixed={mixed} to={r.toVersion} files={files} />}
          {finish && (
            <Card title="To finish">
              <div className="cbody left">
                <p>{finish.says}</p>
                {finish.command && <Cmds commands={[withFiles(finish.command, files)]} label="The command that syncs the manifests" />}
                {finish.keep && <Cmds commands={[withFiles(finish.keep, files)]} label="The command that syncs the manifests and deletes nothing" />}
              </div>
            </Card>
          )}
          {left.length > 0 && (
            <Card title="Left to finish">
              <div className="cbody left">
                {left.map((x) => (
                  <div key={x.m.machine}>
                    <p>
                      <b data-row>{name(x.m)}</b>: {machineWord(x.m)[1]}. {x.says}
                    </p>
                    {x.commands.length > 0 && <CheckWithout title="With your own talosconfig and kubeconfig" commands={x.commands.map((x) => withFiles(x, files))} />}
                  </div>
                ))}
              </div>
            </Card>
          )}
          <Card title="Details">
            <Details
              items={[
                ["State", <Badge state={r.state} />],
                ["To", <span className="mono" data-row>{r.toVersion}</span>],
                ["Machines", chosen ? `${plural(chosen, "chosen machine")}` : "every machine"],
                ["Drain", r.drain ? `yes, up to ${Math.round(r.drainTimeoutSeconds / 60)} min` : "no"],
                ["Workers at once", <span data-row>{r.workersAtOnce ?? "1"}</span>],
                ["Pauses", pauses === "each" ? "after every step" : pauses === "first" ? "after the first worker" : r.runsWithoutPauses ? "none, run without pauses" : "none"],
                ...(r.allowTwoControlPlanes ? [["Two control planes", "allowed"] as [ReactNode, ReactNode]] : []),
                ...(r.schematic
                  ? [
                      [
                        "Schematic",
                        <>
                          <span className="mono" data-row>
                            {r.schematic}
                          </span>
                          {r.schematicOverride ? ", change confirmed" : ""}
                        </>,
                      ] as [ReactNode, ReactNode],
                    ]
                  : []),
                ...((r.acceptedFindings?.length ?? 0) > 0
                  ? [
                      [
                        "Confirmed findings",
                        <ul className="mfs">
                          {r.acceptedFindings.map((n) => (
                            <li key={n} className="mono" data-row>
                              {findingName(n)}
                            </li>
                          ))}
                        </ul>,
                      ] as [ReactNode, ReactNode],
                    ]
                  : []),
                ...(r.bootstrapManifests === "leave" ? [["Bootstrap manifests", "left as they are"] as [ReactNode, ReactNode]] : []),
                ...(r.startedAt ? [["Taken", <span data-row>{hms(r.startedAt)}</span>] as [ReactNode, ReactNode]] : []),
                ...(r.cancelRequested ? [["Stop", <>asked by <Who a={r.canceledBy} /></>] as [ReactNode, ReactNode]] : []),
                ["Id", <span className="mono" data-row>{r.id}</span>],
              ]}
            />
          </Card>
        </div>
      </div>
    </div>
  );
}

/**
 * A control plane left on two versions: its components as the agent read them, and the one command
 * that finishes them. files: the owner's files and contexts for the cluster, named in the command.
 */
function MixedCard({ mixed, to, files }: { mixed: NonNullable<ReturnType<typeof mixedControlPlane>> & { read: string }; to: string; files: Files }) {
  const at = mixed.rows.some((x) => x.versions.includes(to)) ? to : mixed.highest;
  const command = commandVersion(at) ? `talosctl upgrade-k8s --to ${at}` : undefined;
  return (
    <Card title="The control plane is mixed">
      <div className="cbody left">
        <Details
          items={mixed.rows.map((x) => [
            x.name,
            <span className={x.mixed ? "mono mixd" : "mono"} data-row>
              {x.versions.join(", ")}
              {x.mixed ? " · mixed" : ""}
            </span>,
          ])}
        />
        <p>
          As the agent read them at {hms(mixed.read)} UTC. Mixed versions are inside Kubernetes's skew policy only while they last. talosctl moves every component, API servers first, then every
          kubelet, and syncs the manifests:
        </p>
        {command && <Cmds commands={[withFiles(command, files)]} label="The command that finishes the upgrade" />}
      </div>
    </Card>
  );
}

/** What the request does now, first; next is the step a paused request runs on Continue, in words. */
function stateLine(r: UpgradeRequest, on: string | undefined, next: string | undefined, name: (m: Pick<MachineUpgradeProgress, "machine" | "machineId">) => string, held: string[] = [], now = Date.now()): { tone: string; text: string } {
  if (upgradeOpen(r) && r.cancelRequested) {
    return { tone: "warn", text: on ? `Stopping: the agent ends ${on}, then begins no other machine.` : "Stopping: the agent begins no other machine." };
  }
  switch (r.state) {
    case "pending":
      return { tone: "", text: "Waiting for the agent to take it." };
    case "sent":
      return { tone: "", text: r.kind === "kubernetes" ? "The agent took it: it checks the path, each machine's Talos and the images' signatures first." : "The agent took it: it checks the path and the installer's signature first." };
    case "running":
      return { tone: "", text: runningWords(r, name) + (r.pauseAfterEachStep ? " It pauses after this step." : "") };
    case "paused":
      return { tone: "warn", text: pausedWords(r, next, held.length > 0 ? held : r.nextStep ? [name(r.nextStep)] : [], r.pausedAt ? `${ago(r.pausedAt, now)}, since ${hms(r.pausedAt)} UTC` : undefined) };
    case "done": {
      const some = r.machines.some((m) => m.state === "notChosen");
      return {
        tone: "ok",
        text:
          r.kind === "kubernetes"
            ? `Components and ${some ? "the chosen machines' " : ""}kubelets run the version.`
            : `Every ${some ? "chosen " : ""}machine runs the version.`,
      };
    }
    case "canceled":
      return { tone: "", text: requestReasonWords("canceled") };
    default:
      return { tone: "bad", text: requestWhy(r) || "It ended without every machine upgraded." };
  }
}
