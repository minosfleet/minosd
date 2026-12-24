// The wizard that asks a cluster's agent to upgrade Talos or Kubernetes
// (/clusters/<id>/upgrades/new): five steps, one per screen, the kind, the
// step and the chosen version in the address
// (?kind=kubernetes&step=version&to=v1.37.2; no kind is Talos), Back at any
// time. What: Talos or Kubernetes. Version: the hub's upgrade targets of
// that kind, newest first, a version whose checks fail cannot be picked.
// Checks: the hub's checks, and what the agent checks or nobody does, said as
// such. Options: machines, drain and its timeout, workers at once, the
// pauses (none, after the first worker, or after every step), and for Talos
// two control planes where the cluster has two and the installer's
// schematic: each machine's own, or one the owner names and confirms, since
// machines whose own differs change their extensions. Review: every machine
// in the order the agent takes it (its own machine said apart), then Start, which makes the request and
// opens its page. Everything is read from the API.

import "../styles/config.css";
import "../styles/apply.css";
import "../styles/upgrade.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { createUpgradeRequest, getGetUpgradeRequestQueryKey, getGetUpgradeTargetsQueryOptions } from "../api/gen/minosd";
import type { Cluster, Machine, UpgradeCreateProblem, UpgradeKind, UpgradeProblem, UpgradeTarget, UpgradeTargets, UpgradeTargetsProblem } from "../api/gen/minosd.schemas";
import { AT_ONCE, canOperate, failure, type AtOnce } from "../lib/applyStart";
import { ago, plural, utc } from "../lib/format";
import { hms } from "../lib/apply";
import { useNow } from "../lib/useNow";
import {
  byMinor,
  CHECKS,
  type CheckName,
  checkName,
  checkSays,
  checksLine,
  checkWords,
  volumesWords,
  clusterBlock,
  DRAIN_MINUTES,
  failing,
  groupLine,
  orOldView,
  kindName,
  notCheckedRow,
  type Pauses,
  plan,
  type PlanStep,
  resultMark,
  controlPlanesLeftOut,
  runs,
  SCHEMATIC,
  upgradeBlocked,
  upgradeConflictWords,
  upgradeRuleWords,
  versionListWords,
  versionMarks,
} from "../lib/upgrade";
import { findingName, readCheck } from "../lib/upgradecheck";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useClusterMachines } from "../ui/clusterMachines";
import { PageHead } from "../ui/head";
import { Alert } from "../ui/parts";
import { ResumeLink } from "../ui/ManageSwitch";
import { HeldPods, PinnedPods } from "./HeldPods";
import { AnswerRows, type AgentCheck, type Confirmed, NOTHING, useAgentCheck, WaitingRows } from "./UpgradeCheck";

export default function ClusterUpgradeNew() {
  return <ClusterFrame>{(c) => <Wizard c={c} />}</ClusterFrame>;
}

const STEPS = [
  { key: "what", title: "What" },
  { key: "version", title: "Version" },
  { key: "checks", title: "Checks" },
  { key: "options", title: "Options" },
  { key: "review", title: "Review" },
] as const;
type Step = (typeof STEPS)[number]["key"];

/** The options of the request, kept while the wizard is open. */
export interface Options {
  all: boolean;
  chosen: string[];
  drain: boolean;
  drainMinutes: number;
  atOnce: AtOnce;
  pauses: Pauses;
  twoControlPlanes: boolean;
  /** A schematic named for every machine's installer, with its confirmation; "automatic" when named is false. */
  named: boolean;
  schematic: string;
  confirmed: boolean;
}

const DEFAULTS: Options = {
  all: true,
  chosen: [],
  drain: true,
  drainMinutes: 10,
  atOnce: "1",
  pauses: "none",
  twoControlPlanes: false,
  named: false,
  schematic: "",
  confirmed: false,
};

/** The schematic the options name, trimmed; "" when automatic. */
function namedSchematic(o: Options): string {
  return o.named ? o.schematic.trim() : "";
}

/** The kind the address names; Talos when it names none. */
function kindOf(search: URLSearchParams): UpgradeKind {
  return search.get("kind") === "kubernetes" ? "kubernetes" : "talos";
}

function Wizard({ c }: { c: Cluster }) {
  const me = useQuery(meQuery());
  const [search] = useSearchParams();
  const why = upgradeBlocked(c, canOperate(me.data, c.id));
  const title = `Upgrade ${kindName(kindOf(search))}`;
  const head = <PageHead title={title} trail={[{ label: title }]} />;
  if (me.isPending) {
    return (
      <>
        {head}
        <p className="note dim">Loading…</p>
      </>
    );
  }
  if (why) {
    return (
      <>
        {head}
        <p className="note stale" role="status">
          {why} <ResumeLink c={c} /> <Link to={`/clusters/${c.id}/upgrades`}>Back to upgrades</Link>.
        </p>
      </>
    );
  }
  return (
    <>
      {head}
      <Steps c={c} />
    </>
  );
}

function Steps({ c }: { c: Cluster }) {
  const [search, setSearch] = useSearchParams();
  const kind = kindOf(search);
  const targets = useQuery({ ...getGetUpgradeTargetsQueryOptions(c.id, kind === "kubernetes" ? { kind } : undefined), retry: false });
  const machines = useClusterMachines(c.id);
  const [opts, setOpts] = useState<Options>(DEFAULTS);
  const to = search.get("to") ?? "";
  const picked = targets.data?.versions.find((t) => t.version === to);
  // A step that needs a version the address does not give (or one that cannot be picked) shows the Version step.
  let step = (STEPS.find((s) => s.key === search.get("step"))?.key ?? "what") as Step;
  if (step !== "what" && step !== "version" && ((targets.isError && !targets.data) || (targets.data && (!picked || failing(picked).length > 0)))) {
    step = "version";
  }
  const at = STEPS.findIndex((s) => s.key === step);
  const go = (s: Step, version = to, k: UpgradeKind = kind) => {
    const n = new URLSearchParams();
    if (k === "kubernetes") {
      n.set("kind", k);
    }
    if (s !== "what") {
      n.set("step", s);
    }
    if (version) {
      n.set("to", version);
    }
    setSearch(n);
  };
  // The heading of each step takes the focus when the step changes, so that the keyboard starts there.
  const h = useRef<HTMLHeadingElement>(null);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    h.current?.focus();
  }, [step]);

  // The agent's own check of the version, asked when the Checks step opens, and what a person confirmed of it: both are of one version.
  const asks = targets.data?.agentChecks === true && picked !== undefined && failing(picked).length === 0;
  const [opened, setOpened] = useState("");
  const here = `${kind} ${to}`;
  if (step === "checks" && asks && opened !== here) {
    setOpened(here);
  }
  const check = useAgentCheck(c.id, kind, to, asks && opened === here);
  const [said, setSaid] = useState<Confirmed>(NOTHING);
  // Only what the last answer names is sent: a finding that is gone is confirmed no more.
  const confirmed = said.to === to && check.answer ? { ...said, names: said.names.filter((n) => check.answer?.findings.some((f) => f.name === n)) } : NOTHING;

  const reachable = (i: number) => i <= 1 || (picked !== undefined && failing(picked).length === 0 && i <= Math.max(at, 2));
  return (
    <div className="wz">
      <ol className="wzsteps" aria-label="Steps">
        {STEPS.map((s, i) => (
          <li key={s.key} className={i < at ? "done" : i === at ? "now" : undefined} aria-current={i === at ? "step" : undefined}>
            {i !== at && reachable(i) ? (
              <button type="button" className="lnk" onClick={() => go(s.key)}>
                {i + 1} {s.title}
              </button>
            ) : (
              <span>
                {i + 1} {s.title}
              </span>
            )}
          </li>
        ))}
      </ol>
      <section className="panel wzb">
        {/* Drawn once the versions and the machines are read (or cannot be), so that nothing moves when they arrive. */}
        {(!targets.data && !targets.isError) || !machines.settled ? (
          <p className="note dim">Loading…</p>
        ) : (
          <>
            {step === "what" && <What c={c} h={h} kind={kind} pick={(k) => go("what", "", k)} next={() => go("version")} />}
            {step === "version" && <Version h={h} kind={kind} reports={c.attachment.state === "connected"} kube={c.observed?.kubernetesVersion ?? ""} targets={targets} to={to} pick={(v) => go("version", v)} back={() => go("what")} next={() => go("checks")} />}
            {step === "checks" && picked && targets.data && <Checks t={picked} all={targets.data} c={c} h={h} names={machines.hostnames} check={check} confirmed={confirmed} confirm={setSaid} again={() => targets.refetch().then((r) => !r.isError)} back={() => go("version")} next={() => go("options")} />}
            {step === "options" && picked && <OptionsStep c={c} h={h} kind={kind} t={picked} machines={machines.machines} unread={!machines.loaded} opts={opts} set={setOpts} back={() => go("checks")} next={() => go("review")} />}
            {step === "review" && picked && <Review c={c} h={h} kind={kind} t={picked} machines={machines.machines} unread={!machines.loaded} opts={opts} confirmed={confirmed} back={() => go("options")} />}
          </>
        )}
      </section>
    </div>
  );
}

function Foot({ back, next, nextLabel, disabled, hint }: { back?: () => void; next?: () => void; nextLabel?: string; disabled?: boolean; hint?: ReactNode }) {
  return (
    <div className="wzf">
      {hint && <span className="fhint">{hint}</span>}
      <span className="sp" />
      {back && (
        <button type="button" className="btn" onClick={back}>
          Back
        </button>
      )}
      {next && (
        <button type="button" className="btn primary" disabled={disabled} onClick={next}>
          {nextLabel ?? "Next"}
        </button>
      )}
    </div>
  );
}

type H = { h: React.RefObject<HTMLHeadingElement | null> };

// ---------------------------------------------------------------- 1. what

function What({ c, h, kind, pick, next }: { c: Cluster; kind: UpgradeKind; pick(k: UpgradeKind): void; next(): void } & H) {
  const o = c.observed;
  const name = useId();
  const card = (k: UpgradeKind, says: string) => (
    <label className={kind === k ? "tc on" : "tc"}>
      <input type="radio" name={name} value={k} checked={kind === k} onChange={() => pick(k)} />
      <span className="t1">{kindName(k)}</span>
      <span className="t2" data-row>
        {says}
      </span>
    </label>
  );
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        What to upgrade
      </h2>
      <div className="wzc" role="radiogroup" aria-label="What to upgrade">
        {card("talos", o ? `${o.talosVersions.join(", ")} on ${plural(o.machines.total, "machine")}` : "versions not reported yet")}
        {card("kubernetes", o?.kubernetesVersion ? `${o.kubernetesVersion} on ${plural(o.machines.total, "machine")}` : "version not reported yet")}
      </div>
      <Foot next={next} nextLabel="Next: version" />
    </>
  );
}

// ---------------------------------------------------------------- 2. version

function Version({
  h,
  kind,
  reports,
  kube,
  targets,
  to,
  pick,
  back,
  next,
}: { kind: UpgradeKind; reports: boolean; kube: string; targets: { data?: UpgradeTargets; isError: boolean; error: unknown }; to: string; pick(v: string): void; back(): void; next(): void } & H) {
  const name = useId();
  const t = targets.data;
  const picked = t?.versions.find((v) => v.version === to);
  const ok = picked !== undefined && failing(picked).length === 0;
  const block = t ? clusterBlock(t.versions) : "";
  let body: ReactNode;
  if (targets.isError && !t) {
    const e = targets.error;
    const p = e instanceof ApiError && e.status === 502 ? (e.problem as UpgradeTargetsProblem | undefined) : undefined;
    body = <p className="note stale">{p?.versionList ? versionListWords(p.versionList, kind) : `The versions were not read: ${failure(e)}.`}</p>;
  } else if (!t) {
    body = <p className="note dim">Loading…</p>;
  } else if (!t.versions.length) {
    body = <p className="note">Every machine runs the newest version the hub knows.</p>;
  } else {
    body = (
      <>
        {block && (
          <Alert tone="err" title="No version can be picked now">
            <p>{block}</p>
          </Alert>
        )}
        <div className="vlist" role="radiogroup" aria-label={`${kindName(kind)} versions, newest first`}>
          {byMinor(t.versions).map((g) =>
            g.closed ? (
              <div key={g.minor} className="vg no">
                <span className="mono">{g.minor}</span>
                <span className="cl">{groupLine(g, kind)}</span>
                <span className="n">{plural(g.versions.length, "version")}</span>
              </div>
            ) : (
              <Fragment key={g.minor}>
                <div className="vg">
                  <span className="mono">{g.minor}</span>
                </div>
                {g.versions.map((v) => (
                  <VersionRow key={v.version} v={v} kind={kind} reports={reports} kube={kube} name={name} on={v.version === to} pick={pick} />
                ))}
              </Fragment>
            ),
          )}
        </div>
      </>
    );
  }
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Version
      </h2>
      {t && (
        <p className="fhint pad">
          {t.source === "file" ? "From the hub's file of versions" : t.source === "release" ? "From the Kubernetes release markers" : "From the image factory"}, read {utc(t.listedAt)}.
          {t.stale && " The hub could not read it again: this is its last good copy."}
          {t.truncated && " The oldest versions are left out."}
        </p>
      )}
      {body}
      <Foot back={back} next={next} nextLabel="Next: checks" disabled={!ok} hint={picked && !ok ? "This version cannot be picked: a check fails." : undefined} />
    </>
  );
}

/** The picked version's warnings and unknowns, each under its row, so that "1 warn" is read where it is said. */
function VersionRow({ v, kind, reports, kube, name, on, pick }: { v: UpgradeTarget; kind: UpgradeKind; reports: boolean; kube: string; name: string; on: boolean; pick(v: string): void }) {
  const bad = failing(v).length > 0;
  const said = on && !bad ? CHECKS.filter((k) => v.checks[k].result === "warn" || v.checks[k].result === "unknown") : [];
  return (
    <label className={["vr", on ? "on" : "", bad ? "no" : ""].join(" ").trim()}>
      <input type="radio" name={name} value={v.version} checked={on} disabled={bad} onChange={() => pick(v.version)} />
      <span className="mono v" data-row>
        {v.version}
      </span>
      <span className="marks">
        {versionMarks(v).map((m) => (
          <span key={m} className="mk">
            {m}
          </span>
        ))}
      </span>
      <span className="cl dim">{checksLine(v, kind)}</span>
      {said.map((k) => {
        const [word, tone] = resultMark(v.checks[k].result);
        return (
          <span key={k} className="why">
            <span className={`res ${tone}`}>{word}</span> {checkName(k, kind)}: {orOldView(v.checks[k], reports, checkSays(k, v.checks[k], v.version, kind, kube))}
          </span>
        );
      })}
    </label>
  );
}

// ---------------------------------------------------------------- 3. checks

/** Each check's result, to tell what a second read changed. */
type Results = Record<string, string>;

/** How long CHECKING stays on the rows at least, so that a quick read is still seen. */
export const CHECKING_MS = 600;

function Checks({
  t,
  all,
  c,
  h,
  names,
  check,
  confirmed,
  confirm,
  again,
  back,
  next,
}: { t: UpgradeTarget; all: UpgradeTargets; c: Cluster; names: Map<string, string>; check: AgentCheck; confirmed: Confirmed; confirm(c: Confirmed): void; again(): Promise<boolean>; back(): void; next(): void } & H) {
  const kube = c.observed?.kubernetesVersion ?? "";
  const kind = all.kind;
  const reports = c.attachment.state === "connected";
  const bad = failing(t).length > 0;
  const now = useNow(1000);
  // The second read: what the rows said before it, and when it came back.
  const [checking, setChecking] = useState(false);
  const [read, setRead] = useState<{ before: Results; report?: string; at: string; ok: boolean } | null>(null);
  const live = useRef(true);
  useEffect(() => () => void (live.current = false), []);
  async function run() {
    const before: Results = Object.fromEntries(CHECKS.map((k) => [k, t.checks[k].result]));
    const report = all.observedAt;
    setChecking(true);
    setRead(null);
    if (check.state !== "off" && check.state !== "running") {
      check.again();
    }
    const [ok] = await Promise.all([again(), new Promise((r) => setTimeout(r, CHECKING_MS))]);
    if (live.current) {
      setChecking(false);
      setRead({ before, report, at: new Date().toISOString(), ok });
    }
  }
  const host = (m: { machine: string; machineId?: string }) => (m.machineId && names.get(m.machineId)) || m.machine;
  const verdict = check.answer ? readCheck(check.answer, new Set(confirmed.names), confirmed.leave, host) : undefined;
  const waits = check.state === "running";
  // What the agent answers is not among what it will only look at later.
  const later = check.state === "off" ? all.notChecked : all.notChecked.filter((k) => k === "disruptionBudgets");
  const changed = read?.ok ? CHECKS.filter((k) => read.before[k] !== t.checks[k].result) : [];
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Checks for {kindName(kind)} {t.version}
        {c.observed ? ` on ${plural(c.observed.machines.total, "machine")}` : ""}
      </h2>
      {all.observedAt && (
        <p className="fhint">
          From the agent&apos;s report of {hms(all.observedAt)} ({ago(all.observedAt, now)} ago). The agent checks {kind === "kubernetes" ? "Talos support and the path" : "path, Kubernetes and etcd"} again first.
        </p>
      )}
      <table className="t chk" aria-label="Checks">
        <tbody>
          {CHECKS.map((k) => {
            const [word, tone] = resultMark(t.checks[k].result);
            const was = changed.includes(k) ? resultMark(read?.before[k] ?? "")[0] : "";
            return (
              <tr key={k} className={was ? "chg" : undefined}>
                {checking ? (
                  <td className="res run">
                    <span className="spin" aria-hidden="true" />
                    CHECKING
                  </td>
                ) : (
                  <td className={`res ${tone}`}>{word}</td>
                )}
                <th scope="row">{checkName(k, kind)}</th>
                <td className="wrap">
                  {orOldView(t.checks[k], reports, checkSays(k, t.checks[k], t.version, kind, kube))}
                  {was && <span className="was">was {was}</span>}
                </td>
              </tr>
            );
          })}
          {/* Not reported: the agent's row below says the budgets. */}
          {all.budgets && all.budgets.reason !== "budgetsUnread" && (
            <tr>
              <td className={`res ${checking ? "run" : resultMark(all.budgets.result)[1]}`}>{checking ? "CHECKING" : resultMark(all.budgets.result)[0]}</td>
              <th scope="row">Disruption budgets</th>
              <td className="wrap">{checkWords(all.budgets, t.version)}</td>
            </tr>
          )}
          {!checking && (all.budgetHolds?.length ?? 0) > 0 && (
            <tr>
              <td colSpan={3} className="held">
                {all.budgetHolds?.map((m) => <HeldPods key={m.machine} machine={(m.machineId && names.get(m.machineId)) || m.machine} holds={m.holds} showMachine />)}
              </td>
            </tr>
          )}
          {/* An older hub sends no volumes check. */}
          {all.volumes && (
            <tr>
              <td className={`res ${checking ? "run" : resultMark(all.volumes.result)[1]}`}>{checking ? "CHECKING" : resultMark(all.volumes.result)[0]}</td>
              <th scope="row">Volumes on one node</th>
              <td className="wrap">{orOldView(all.volumes, reports, volumesWords(all.volumes, kind === "kubernetes"))}</td>
            </tr>
          )}
          {!checking && (all.pinnedPods?.length ?? 0) > 0 && (
            <tr>
              <td colSpan={3} className="held">
                <PinnedPods machines={all.pinnedPods ?? []} names={names} />
              </td>
            </tr>
          )}
          {verdict && <AnswerRows rows={verdict.rows} more={check.answer?.manifestsMore ?? false} version={t.version} host={host} confirmed={confirmed} confirm={confirm} />}
          {!verdict && check.state !== "off" && <WaitingRows kind={kind} check={check} />}
          {later.map((k) => {
            const x = notCheckedRow(k, kind === "kubernetes" && t.relation === "patch");
            return (
              <tr key={k}>
                <td className="res off">{x.by}</td>
                <th scope="row">{x.name}</th>
                <td className="wrap">{x.says}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
      <div className="wzf">
        <button type="button" className="btn sm" disabled={checking || waits} onClick={() => void run()}>
          {checking || waits ? "Checking…" : "Run checks again"}
        </button>
        <span className="resline" role="status">
          {read && againWords(read, all.observedAt, changed, kind)}
          {check.state === "none" && ` ${check.why ?? ""} The agent checks again before any machine changes.`}
        </span>
        <span className="sp" />
        {verdict?.stops && <span className="fhint">{verdict.stops}</span>}
        <button type="button" className="btn" onClick={back}>
          Back
        </button>
        <button type="button" className="btn primary" disabled={bad || waits || Boolean(verdict?.stops)} onClick={next}>
          Next: options
        </button>
      </div>
    </>
  );
}

/** What a second read of the checks found, said beside its button. */
export function againWords(read: { report?: string; at: string; ok: boolean }, report: string | undefined, changed: CheckName[], kind: UpgradeKind): string {
  const at = `Checked again at ${hms(read.at)}`;
  if (!read.ok) {
    return `${at}: the hub did not answer; the rows are from before.`;
  }
  if (changed.length > 0) {
    return `${at}: ${changed.length} changed, ${changed.map((k) => checkName(k, kind)).join(", ")}.`;
  }
  return report && report !== read.report ? `${at}: a newer report, nothing changed.` : `${at}: nothing changed since the report of ${hms(report)}.`;
}

// ---------------------------------------------------------------- 4. options

/** Said where the machines would be listed when their read failed: none is known, which is not that there is none. */
const NOT_READ = "The machines were not read: the hub did not answer.";

function OptionsStep({ c, h, kind, t, machines, unread, opts, set, back, next }: { c: Cluster; kind: UpgradeKind; t: UpgradeTarget; machines: Machine[]; unread: boolean; opts: Options; set(o: Options): void; back(): void; next(): void } & H) {
  const mach = useId();
  const batches = useId();
  const pauses = useId();
  const sch = useId();
  const kube = kind === "kubernetes";
  const two = !kube && t.checks.etcd.reason === "twoControlPlanes";
  const named = namedSchematic(opts);
  const chosen = machines.filter((m) => opts.chosen.includes(m.id));
  const toggle = (id: string, on: boolean) => set({ ...opts, chosen: on ? [...opts.chosen.filter((x) => x !== id), id] : opts.chosen.filter((x) => x !== id) });
  const leftOut = kube && !opts.all && chosen.length > 0 ? controlPlanesLeftOut(machines, opts.chosen, t.version) : [];
  const why =
    !opts.all && chosen.length === 0
      ? "Choose at least one machine."
      : leftOut.length > 0
        ? `Choose every control plane not on ${t.version} too.`
        : two && !opts.twoControlPlanes
          ? "Allow two control planes, or add a third first."
          : !kube && opts.named && !SCHEMATIC.test(named)
            ? "The schematic is 64 lowercase hex digits."
            : !kube && opts.named && !opts.confirmed
              ? "Confirm that extensions may change."
              : "";
  const steps = opts.pauses === "each";
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Options
      </h2>
      {kube && <p className="fhint pad">Control planes go first, one at a time; a kubelet is never newer than an API server. No machine reboots.</p>}
      <div className="wzo">
        <div className="f">
          <span className="lbl" id={`${mach}-l`}>
            Machines
          </span>
          <div className="seg2" role="radiogroup" aria-labelledby={`${mach}-l`}>
            <label>
              <input type="radio" name={mach} checked={opts.all} onChange={() => set({ ...opts, all: true })} />
              All {c.observed ? c.observed.machines.total : ""}
            </label>
            <label>
              <input type="radio" name={mach} checked={!opts.all} onChange={() => set({ ...opts, all: false })} />
              Chosen
            </label>
          </div>
          {!opts.all && (
            <div className="picks" role="group" aria-label="Chosen machines">
              {unread && <p className="fhint">{NOT_READ}</p>}
              {machines.map((x) => (
                <label key={x.id}>
                  <input type="checkbox" checked={opts.chosen.includes(x.id)} onChange={(e) => toggle(x.id, e.target.checked)} />
                  <span data-row>{x.hostname}</span> <span className="dim">{x.role === "controlplane" ? "control plane" : "worker"}</span>{" "}
                  <span className="mono dim" data-row>
                    {runs(x, kind)}
                  </span>
                </label>
              ))}
            </div>
          )}
        </div>
        <div className="f">
          <label className="chkl">
            <input type="checkbox" checked={opts.drain} onChange={(e) => set({ ...opts, drain: e.target.checked })} />
            {kube ? "Drain each machine before its kubelet changes" : "Drain each machine before its reboot"}
          </label>
          {opts.drain && (
            <label className="sub">
              Stop the rollout when a drain takes more than{" "}
              <select className="filter plain" value={opts.drainMinutes} onChange={(e) => set({ ...opts, drainMinutes: Number(e.target.value) })}>
                {DRAIN_MINUTES.map((m) => (
                  <option key={m} value={m}>
                    {m} min
                  </option>
                ))}
              </select>
            </label>
          )}
          {!opts.drain && <p className="fhint">{kube ? "Pods stay where they are; the kubelet restarts under them." : "Pods stay on the machine and restart with it."}</p>}
        </div>
        <div className="f">
          <span className="lbl" id={`${batches}-l`}>
            Workers at once, after the first
          </span>
          <div className="seg2" role="radiogroup" aria-labelledby={`${batches}-l`}>
            {AT_ONCE.map((v) => (
              <label key={v}>
                <input type="radio" name={batches} disabled={steps} checked={steps ? v === "1" : opts.atOnce === v} onChange={() => set({ ...opts, atOnce: v })} />
                {v.replace(/%$/, " %")}
              </label>
            ))}
          </div>
        </div>
        <div className="f">
          <span className="lbl" id={`${pauses}-l`}>
            Pauses
          </span>
          <div className="seg2" role="radiogroup" aria-labelledby={`${pauses}-l`}>
            {(
              [
                ["none", "None"],
                ["first", "After the first worker"],
                ["each", kube ? "After every step" : "After every machine"],
              ] as const
            ).map(([v, label]) => (
              <label key={v}>
                <input type="radio" name={pauses} checked={opts.pauses === v} onChange={() => set({ ...opts, pauses: v })} />
                {label}
              </label>
            ))}
          </div>
          {steps && (
            <p className="fhint">
              {kube ? "A step is one control plane's images (its API server, then the rest, once every API server is moved), or one machine's kubelet. " : ""}The next {kube ? "step" : "machine"} starts only when you press Continue. While it waits, no node is cordoned and nothing is
              in flight. Workers go one at a time.
            </p>
          )}
        </div>
        {!kube && (
        <div className="f">
          <span className="lbl" id={`${sch}-l`}>
            Installer schematic
          </span>
          <div className="seg2" role="radiogroup" aria-labelledby={`${sch}-l`}>
            <label>
              <input type="radio" name={sch} checked={!opts.named} onChange={() => set({ ...opts, named: false })} />
              Automatic
            </label>
            <label>
              <input type="radio" name={sch} checked={opts.named} onChange={() => set({ ...opts, named: true })} />
              This one
            </label>
          </div>
          {opts.named && (
            <>
              <input
                className="filter plain mono"
                aria-label="Schematic id"
                placeholder="64 hex digits"
                spellCheck={false}
                autoComplete="off"
                value={opts.schematic}
                onChange={(e) => set({ ...opts, schematic: e.target.value, confirmed: false })}
              />
              <Alert tone="warn" title="Extensions may change">
                <p>
                  Every chosen machine installs this schematic: its extensions change to this one's. Only official extensions are accepted. A machine without a
                  schematic of its own loses anything else its image carried.
                </p>
                <p>
                  <label className="chkl">
                    <input type="checkbox" checked={opts.confirmed} onChange={(e) => set({ ...opts, confirmed: e.target.checked })} />
                    Use it anyway
                  </label>
                </p>
              </Alert>
            </>
          )}
        </div>
        )}
        {two && (
          <Alert tone="warn" title="Two control planes">
            <p>etcd loses its quorum while one of them reboots: the Kubernetes API stops until it is back.</p>
            <p>
              <label className="chkl">
                <input type="checkbox" checked={opts.twoControlPlanes} onChange={(e) => set({ ...opts, twoControlPlanes: e.target.checked })} />
                Allow it
              </label>
            </p>
          </Alert>
        )}
      </div>
      <Foot back={back} next={next} nextLabel="Next: review" disabled={Boolean(why)} hint={why || undefined} />
    </>
  );
}

// ---------------------------------------------------------------- 5. review

/** When a step of the plan goes, in a few words. */
function goes(s: PlanStep, pauses: Pauses): string {
  if (pauses === "each") {
    return "alone, then a pause";
  }
  switch (s.phase) {
    case "cp":
      return "alone";
    case "first":
      return pauses === "first" ? "alone, then a pause" : "alone, first worker";
    default:
      return s.machines.length > 1 ? `batch ${s.batch}, ${s.machines.length} together` : `batch ${s.batch}`;
  }
}

/**
 * The body of the request the options make. Step mode is sent only when
 * asked, so that a request without it reaches an agent of an earlier
 * release; its workers go one at a time whatever the batches said.
 */
export function requestOf(to: string, o: Options, kind: UpgradeKind = "talos", confirmed: Confirmed = NOTHING) {
  const steps = o.pauses === "each";
  return {
    kind,
    toVersion: to,
    ...(o.all ? {} : { machineIds: o.chosen }),
    ...(o.atOnce === "1" || steps ? {} : { workersAtOnce: o.atOnce }),
    drain: o.drain,
    drainTimeoutSeconds: o.drainMinutes * 60,
    pauseAfterFirstWorker: o.pauses === "first",
    ...(steps ? { pauseAfterEachStep: true } : {}),
    ...(kind === "talos" ? { allowTwoControlPlanes: o.twoControlPlanes } : {}),
    ...(kind === "talos" && o.named ? { schematic: namedSchematic(o), schematicOverride: o.confirmed } : {}),
    ...(kind === "kubernetes" && confirmed.names.length > 0 ? { acceptedFindings: confirmed.names } : {}),
    ...(kind === "kubernetes" && confirmed.leave ? { bootstrapManifests: "leave" as const } : {}),
  };
}

function Review({ c, h, kind, t, machines, unread, opts, confirmed, back }: { c: Cluster; kind: UpgradeKind; t: UpgradeTarget; machines: Machine[]; unread: boolean; opts: Options; confirmed: Confirmed; back(): void } & H) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const keys = useRef(new Map<string, string>());
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState("");
  const shown = opts.all ? machines : machines.filter((m) => opts.chosen.includes(m.id));
  const kube = kind === "kubernetes";
  const p = plan(shown, t.version, opts.pauses === "each" ? "1" : opts.atOnce, kind);
  const n = p.steps.reduce((sum, s) => sum + s.machines.length, 0);
  const on = unread ? "" : ` on ${plural(n, "machine")}`;
  const body = requestOf(t.version, opts, kind, confirmed);
  const start = async () => {
    if (busy) {
      return;
    }
    // One key per choice: the same request sent again after a lost answer is not made twice.
    const choice = JSON.stringify(body);
    let key = keys.current.get(choice);
    if (!key) {
      key = crypto.randomUUID();
      keys.current.set(choice, key);
    }
    setBusy(true);
    setRefused("");
    try {
      const r = await createUpgradeRequest(c.id, body, { headers: { "Idempotency-Key": key } });
      client.setQueryData(getGetUpgradeRequestQueryKey(c.id, r.id), r);
      void client.invalidateQueries({ predicate: (q) => String(q.queryKey[0]).startsWith(`/api/v1alpha1/clusters/${c.id}/upgrade`) });
      navigate(`/clusters/${c.id}/upgrades/${r.id}`);
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setRefused(upgradeConflictWords((e.problem as UpgradeProblem | undefined)?.conflict));
      } else if (e instanceof ApiError && e.status === 422) {
        setRefused(upgradeRuleWords((e.problem as UpgradeCreateProblem | undefined)?.rule));
      } else {
        setRefused(`Not sent: ${failure(e)}. Start again: it is not made twice.`);
      }
    } finally {
      setBusy(false);
    }
  };
  const rows = p.steps.flatMap((s) => s.machines.map((m) => ({ s, m })));
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Review
      </h2>
      {refused && (
        <div className="live-s bad" role="alert">
          <span>
            <b>Not started.</b> {refused}
          </span>
        </div>
      )}
      <p className="pad">
        {kindName(kind)} <span className="mono">{t.version}</span>
        {on}
        {opts.drain ? `, each drained first (up to ${opts.drainMinutes} min)` : ", without a drain"}
        {opts.pauses === "first" ? ", pausing after the first worker" : opts.pauses === "each" ? ", pausing after every step until you press Continue" : ""}.
        {kube && " No machine reboots: each change is an image tag, tried and kept after its gates."}
      </p>
      {kube && <p className="pad">{confirmed.leave ? "The bootstrap manifests are left as they are." : "The last step syncs the bootstrap manifests, as talosctl upgrade-k8s does."}</p>}
      {kube && confirmed.names.length > 0 && (
        <p className="pad">
          Goes on although the version removes{" "}
          {confirmed.names.map((n, i) => (
            <Fragment key={n}>
              {i > 0 && "; "}
              <span className="mono" data-row>
                {findingName(n)}
              </span>
            </Fragment>
          ))}
          : confirmed.
        </p>
      )}
      {!kube && opts.named && (
        <p className="pad">
          Installer schematic <span className="mono">{namedSchematic(opts)}</span>, for every machine: extensions may change.
        </p>
      )}
      {/* Said before the table: the hub does not know which machine the agent runs on, so the table cannot show where it goes. */}
      <p className="fhint pad">This order, but the agent's machine goes last without a ready standby pod.</p>
      <table className="t plan" aria-label="The plan, in the order the agent takes machines">
        <thead>
          <tr>
            <th className="w-n">#</th>
            <th>Machine</th>
            <th className="w-role">Role</th>
            <th className="w-ver">Now</th>
            <th>Goes</th>
          </tr>
        </thead>
        <tbody>
          {rows.map(({ s, m }, i) => (
            <tr key={m.id}>
              <td className="dim">{i + 1}</td>
              <td>
                <span data-row>{m.hostname}</span>
              </td>
              <td>{m.role === "controlplane" ? "control plane" : "worker"}</td>
              <td className="mono">
                <span data-row>{runs(m, kind)}</span>
              </td>
              <td className="dim">{goes(s, opts.pauses)}</td>
            </tr>
          ))}
          {p.already.map((m) => (
            <tr key={m.id}>
              <td className="dim">–</td>
              <td>
                <span data-row>{m.hostname}</span>
              </td>
              <td>{m.role === "controlplane" ? "control plane" : "worker"}</td>
              <td className="mono">
                <span data-row>{runs(m, kind)}</span>
              </td>
              <td className="dim">already at it, passed over</td>
            </tr>
          ))}
        </tbody>
      </table>
      <Foot
        back={back}
        next={() => void start()}
        nextLabel={`Upgrade ${kindName(kind)} to ${t.version}${on}`}
        disabled={busy || n === 0}
        hint={unread ? NOT_READ : n === 0 ? "Every chosen machine runs it already." : "Stop is not a rollback."}
      />
    </>
  );
}
