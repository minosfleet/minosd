// The wizard that asks a cluster's agent to upgrade Talos
// (/clusters/<id>/upgrades/new): five steps, one per screen, the step and
// the chosen version in the address (?step=version&to=v1.14.7), Back at any
// time. What: Talos (Kubernetes is not offered yet). Version: the hub's
// upgrade targets, newest first, a version whose checks fail cannot be
// picked. Checks: the hub's five, and the two only the agent makes, said as
// such. Options: machines, drain and its timeout, workers at once, a pause
// after the first worker, two control planes where the cluster has two, and
// the installer's schematic: each machine's own, or one the owner names and
// confirms, since machines whose own differs change their extensions.
// Review: every machine in the order the agent takes it, then Start, which
// makes the request and opens its page. Everything is read from the API.

import "../styles/config.css";
import "../styles/apply.css";
import "../styles/upgrade.css";

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";

import { ApiError } from "../api/fetcher";
import { createUpgradeRequest, getGetUpgradeRequestQueryKey, getGetUpgradeTargetsQueryOptions } from "../api/gen/minosd";
import type { Cluster, Machine, UpgradeCreateProblem, UpgradeProblem, UpgradeTarget, UpgradeTargets, UpgradeTargetsProblem } from "../api/gen/minosd.schemas";
import { AT_ONCE, canOperate, failure, type AtOnce } from "../lib/applyStart";
import { plural, utc } from "../lib/format";
import {
  CHECK_NAME,
  CHECKS,
  checksLine,
  checkWords,
  clusterBlock,
  DRAIN_MINUTES,
  failing,
  plan,
  type PlanStep,
  resultMark,
  SCHEMATIC,
  upgradeBlocked,
  upgradeConflictWords,
  upgradeRuleWords,
  versionListWords,
  versionMarks,
} from "../lib/upgrade";
import { meQuery } from "../shell/session";
import { ClusterFrame } from "../ui/ClusterFrame";
import { useClusterMachines } from "../ui/clusterMachines";
import { PageHead } from "../ui/head";
import { Alert } from "../ui/parts";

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
  pause: boolean;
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
  pause: false,
  twoControlPlanes: false,
  named: false,
  schematic: "",
  confirmed: false,
};

/** The schematic the options name, trimmed; "" when automatic. */
function namedSchematic(o: Options): string {
  return o.named ? o.schematic.trim() : "";
}

function Wizard({ c }: { c: Cluster }) {
  const me = useQuery(meQuery());
  const why = upgradeBlocked(c, canOperate(me.data, c.id));
  const head = <PageHead title="Upgrade Talos" trail={[{ label: "Upgrade Talos" }]} />;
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
          {why} <Link to={`/clusters/${c.id}/upgrades`}>Back to upgrades</Link>.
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
  const targets = useQuery({ ...getGetUpgradeTargetsQueryOptions(c.id), retry: false });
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
  const go = (s: Step, version = to) => {
    const n = new URLSearchParams();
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
            {step === "what" && <What c={c} h={h} next={() => go("version")} />}
            {step === "version" && <Version h={h} targets={targets} to={to} pick={(v) => go("version", v)} back={() => go("what")} next={() => go("checks")} />}
            {step === "checks" && picked && targets.data && <Checks t={picked} all={targets.data} c={c} h={h} again={() => void targets.refetch()} busy={targets.isFetching} back={() => go("version")} next={() => go("options")} />}
            {step === "options" && picked && <OptionsStep c={c} h={h} t={picked} machines={machines.machines} opts={opts} set={setOpts} back={() => go("checks")} next={() => go("review")} />}
            {step === "review" && picked && <Review c={c} h={h} t={picked} machines={machines.machines} opts={opts} back={() => go("options")} />}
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

function What({ c, h, next }: { c: Cluster; next(): void } & H) {
  const o = c.observed;
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        What to upgrade
      </h2>
      <div className="wzc" role="radiogroup" aria-label="What to upgrade">
        <label className="tc on">
          <input type="radio" name="what" checked onChange={() => undefined} />
          <span className="t1">Talos</span>
          <span className="t2" data-row>
            {o ? `${o.talosVersions.join(", ")} on ${plural(o.machines.total, "machine")}` : "versions not reported yet"}
          </span>
        </label>
        <label className="tc off">
          <input type="radio" name="what" disabled />
          <span className="t1">Kubernetes</span>
          <span className="t2">Not yet in minosd: talosctl upgrade-k8s.</span>
        </label>
      </div>
      <Foot next={next} nextLabel="Next: version" />
    </>
  );
}

// ---------------------------------------------------------------- 2. version

function Version({
  h,
  targets,
  to,
  pick,
  back,
  next,
}: { targets: { data?: UpgradeTargets; isError: boolean; error: unknown }; to: string; pick(v: string): void; back(): void; next(): void } & H) {
  const name = useId();
  const t = targets.data;
  const picked = t?.versions.find((v) => v.version === to);
  const ok = picked !== undefined && failing(picked).length === 0;
  const block = t ? clusterBlock(t.versions) : "";
  let body: ReactNode;
  if (targets.isError && !t) {
    const e = targets.error;
    const p = e instanceof ApiError && e.status === 502 ? (e.problem as UpgradeTargetsProblem | undefined) : undefined;
    body = <p className="note stale">{p?.versionList ? versionListWords(p.versionList) : `The versions were not read: ${failure(e)}.`}</p>;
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
        <div className="vlist" role="radiogroup" aria-label="Talos versions, newest first">
          {t.versions.map((v) => (
            <VersionRow key={v.version} v={v} name={name} on={v.version === to} pick={pick} />
          ))}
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
          {t.source === "file" ? "From the hub's file of versions" : "From the image factory"}, read {utc(t.listedAt)}.{t.stale && " The hub could not read it again: this is its last good copy."}
          {t.truncated && " The oldest versions are left out."}
        </p>
      )}
      {body}
      <Foot back={back} next={next} nextLabel="Next: checks" disabled={!ok} hint={picked && !ok ? "This version cannot be picked: a check fails." : undefined} />
    </>
  );
}

function VersionRow({ v, name, on, pick }: { v: UpgradeTarget; name: string; on: boolean; pick(v: string): void }) {
  const bad = failing(v).length > 0;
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
      <span className={bad ? "cl crit" : "cl dim"}>{checksLine(v)}</span>
    </label>
  );
}

// ---------------------------------------------------------------- 3. checks

function Checks({ t, all, c, h, again, busy, back, next }: { t: UpgradeTarget; all: UpgradeTargets; c: Cluster; again(): void; busy: boolean; back(): void; next(): void } & H) {
  const kube = c.observed?.kubernetesVersion ?? "";
  const bad = failing(t).length > 0;
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Checks for Talos {t.version}
        {c.observed ? ` on ${plural(c.observed.machines.total, "machine")}` : ""}
      </h2>
      <table className="t chk" aria-label="Checks">
        <tbody>
          {CHECKS.map((k) => {
            const [word, tone] = resultMark(t.checks[k].result);
            return (
              <tr key={k}>
                <td className={`res ${tone}`}>{word}</td>
                <th scope="row">{CHECK_NAME[k]}</th>
                <td className="wrap">{checkWords(t.checks[k], t.version, k === "kubernetes" ? kube : undefined)}</td>
              </tr>
            );
          })}
          {all.notChecked.map((k) => (
            <tr key={k}>
              <td className="res off">AGENT</td>
              <th scope="row">{k === "installer" ? "Installer and signature" : "Disruption budgets"}</th>
              <td className="wrap">{k === "installer" ? "Checked by the agent before any machine changes." : "A disruption budget stops the drain on its machine."}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {all.observedAt && <p className="fhint pad">From the agent&apos;s report of {utc(all.observedAt)}. The agent checks path, Kubernetes and etcd again before it starts.</p>}
      <div className="wzf">
        <button type="button" className="btn sm" disabled={busy} onClick={again}>
          Run checks again
        </button>
        <span className="sp" />
        <button type="button" className="btn" onClick={back}>
          Back
        </button>
        <button type="button" className="btn primary" disabled={bad} onClick={next}>
          Next: options
        </button>
      </div>
    </>
  );
}

// ---------------------------------------------------------------- 4. options

function OptionsStep({ c, h, t, machines, opts, set, back, next }: { c: Cluster; t: UpgradeTarget; machines: Machine[]; opts: Options; set(o: Options): void; back(): void; next(): void } & H) {
  const mach = useId();
  const batches = useId();
  const sch = useId();
  const two = t.checks.etcd.reason === "twoControlPlanes";
  const named = namedSchematic(opts);
  const chosen = machines.filter((m) => opts.chosen.includes(m.id));
  const toggle = (id: string, on: boolean) => set({ ...opts, chosen: on ? [...opts.chosen.filter((x) => x !== id), id] : opts.chosen.filter((x) => x !== id) });
  const why =
    !opts.all && chosen.length === 0
      ? "Choose at least one machine."
      : two && !opts.twoControlPlanes
        ? "Allow two control planes, or add a third first."
        : opts.named && !SCHEMATIC.test(named)
          ? "The schematic is 64 lowercase hex digits."
          : opts.named && !opts.confirmed
            ? "Confirm that extensions may change."
            : "";
  return (
    <>
      <h2 ref={h} tabIndex={-1}>
        Options
      </h2>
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
              {machines.map((x) => (
                <label key={x.id}>
                  <input type="checkbox" checked={opts.chosen.includes(x.id)} onChange={(e) => toggle(x.id, e.target.checked)} />
                  <span data-row>{x.hostname}</span> <span className="dim">{x.role === "controlplane" ? "control plane" : "worker"}</span>{" "}
                  <span className="mono dim" data-row>
                    {x.versions.talos}
                  </span>
                </label>
              ))}
            </div>
          )}
        </div>
        <div className="f">
          <label className="chkl">
            <input type="checkbox" checked={opts.drain} onChange={(e) => set({ ...opts, drain: e.target.checked })} />
            Drain each machine before its reboot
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
          {!opts.drain && <p className="fhint">Pods stay on the machine and restart with it.</p>}
        </div>
        <div className="f">
          <span className="lbl" id={`${batches}-l`}>
            Workers at once, after the first
          </span>
          <div className="seg2" role="radiogroup" aria-labelledby={`${batches}-l`}>
            {AT_ONCE.map((v) => (
              <label key={v}>
                <input type="radio" name={batches} checked={opts.atOnce === v} onChange={() => set({ ...opts, atOnce: v })} />
                {v.replace(/%$/, " %")}
              </label>
            ))}
          </div>
        </div>
        <div className="f">
          <label className="chkl">
            <input type="checkbox" checked={opts.pause} onChange={(e) => set({ ...opts, pause: e.target.checked })} />
            Pause after the first worker, until I resume
          </label>
        </div>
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
function goes(s: PlanStep, pause: boolean): string {
  switch (s.phase) {
    case "cp":
      return "alone";
    case "first":
      return pause ? "alone, then a pause" : "alone, first worker";
    default:
      return s.machines.length > 1 ? `batch ${s.batch}, ${s.machines.length} together` : `batch ${s.batch}`;
  }
}

/** The body of the request the options make. */
export function requestOf(to: string, o: Options) {
  return {
    kind: "talos" as const,
    toVersion: to,
    ...(o.all ? {} : { machineIds: o.chosen }),
    ...(o.atOnce === "1" ? {} : { workersAtOnce: o.atOnce }),
    drain: o.drain,
    drainTimeoutSeconds: o.drainMinutes * 60,
    pauseAfterFirstWorker: o.pause,
    allowTwoControlPlanes: o.twoControlPlanes,
    ...(o.named ? { schematic: namedSchematic(o), schematicOverride: o.confirmed } : {}),
  };
}

function Review({ c, h, t, machines, opts, back }: { c: Cluster; t: UpgradeTarget; machines: Machine[]; opts: Options; back(): void } & H) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const keys = useRef(new Map<string, string>());
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState("");
  const shown = opts.all ? machines : machines.filter((m) => opts.chosen.includes(m.id));
  const p = plan(shown, t.version, opts.atOnce);
  const n = p.steps.reduce((sum, s) => sum + s.machines.length, 0);
  const body = requestOf(t.version, opts);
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
        Talos <span className="mono">{t.version}</span> on {plural(n, "machine")}
        {opts.drain ? `, each drained first (up to ${opts.drainMinutes} min)` : ", without a drain"}
        {opts.pause ? ", pausing after the first worker" : ""}.
      </p>
      {opts.named && (
        <p className="pad">
          Installer schematic <span className="mono">{namedSchematic(opts)}</span>, for every machine: extensions may change.
        </p>
      )}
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
                <span data-row>{m.versions.talos}</span>
              </td>
              <td className="dim">{goes(s, opts.pause)}</td>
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
                <span data-row>{m.versions.talos}</span>
              </td>
              <td className="dim">already at it, passed over</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="fhint pad">The machine that runs the agent goes last; the hub does not say which it is.</p>
      <Foot
        back={back}
        next={() => void start()}
        nextLabel={`Upgrade Talos to ${t.version} on ${plural(n, "machine")}`}
        disabled={busy || n === 0}
        hint={n === 0 ? "Every chosen machine runs it already." : "Stop is not a rollback."}
      />
    </>
  );
}
