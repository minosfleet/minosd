// Starting an apply of a cluster's intent, on its Configuration page: the
// Apply button with the reason it cannot be pressed beside it, and the
// confirmation, a dialog that names the cluster, the version, the order and
// the machines, with the one button that makes the request. What the
// confirmation says is read from the API; the request itself is followed on
// its own page (ui/apply.tsx).

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useRef, useState, type ReactNode, type RefObject } from "react";
import { Link, useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import { createApplyRequest, getGetApplyRequestQueryKey, getGetClusterIntentVersionQueryOptions } from "../api/gen/minosd";
import type { ApplyConflict, ApplyCreateProblem, ApplyPreviewed, ApplyProblem, Cluster, ClusterIntent } from "../api/gen/minosd.schemas";
import { isRendered } from "../lib/intentform";
import { AT_ONCE, blocked, conflictWords, failure, isOpen, rolloutEstimate, stoppedOn, WINDOW, type AtOnce } from "../lib/applyStart";
import { fromProblem, lineOf, needed, notAppliedWhy, WARNING_WORDS, warningPath, type Needed } from "../lib/applyWarnings";
import { conflictOf, hubsWords, useApplyList, useRefresh } from "./applyList";
import { cannotCompare } from "../lib/cannotCompare";
import { useNow } from "../lib/useNow";
import { count as counted, plural, utc } from "../lib/format";
import { Icon } from "../shell/icons";
import { Dialog } from "./Dialog";
import { Alert, Details } from "./parts";
import { useClusterMachines } from "./clusterMachines";
import { useVersionAdvice, VersionAdvice } from "./versionAdvice";
import { ResumeLink } from "./ManageSwitch";
import { WholeChanges } from "./applyPreview";
import { useIntentReports } from "./intent";
import { PlanByEffect } from "./planEffect";

/** How the cluster applies its intent, as a row of the Declared card of a manage cluster; the setting itself is changed with the mode, on the Attachment page. */
export function applyingRow(c: Cluster): [ReactNode, ReactNode] {
  return ["Applying", (c.apply ?? "report") === "onRequest" ? "on request" : "report only"];
}

/** Why applying would change nothing because the intent is invalid on every compared machine, or "". */
export function invalidEverywhere(invalidNodes: number, compared: number, pathsOnEvery: number): string {
  if (!compared || invalidNodes < compared) {
    return "";
  }
  return pathsOnEvery
    ? `${plural(pathsOnEvery, "path")} ${pathsOnEvery === 1 ? "is" : "are"} invalid on every node: nothing would be applied.`
    : "Every node has a path that is invalid: nothing would be applied.";
}

/**
 * The Apply button, key a, naming the version and the machines, with the reason beside it when it
 * cannot be pressed (refused: this hub refuses the stored text, and correct is the way to it;
 * invalid: nothing would be applied), or why there is none. The machines outside the configuration
 * (outside) are not counted: an apply leaves them.
 */
export function ApplyButton({ c, intent, operator, allMatch, refused, correct, invalid, outside, onStart, btn }: { c: Cluster; intent: ClusterIntent; operator: boolean; allMatch: boolean; refused: string; correct?: ReactNode; invalid: string; outside: number; onStart(): void; btn: RefObject<HTMLButtonElement | null> }) {
  const no = refused || invalid;
  const why = blocked(c, operator) || no;
  if (!operator) {
    return <p className="fhint">{why}</p>;
  }
  const hint = why || (allMatch ? "Every node matches: each would be passed over." : "");
  const total = Math.max(0, (c.observed?.machines.total ?? 0) - outside);
  return (
    <span className="apb">
      <button ref={btn} type="button" className={why || allMatch ? "btn" : "btn primary"} aria-keyshortcuts="a" disabled={Boolean(why)} aria-describedby={hint ? `apb-${c.id}` : undefined} onClick={onStart}>
        <Icon name="play" />
        Apply version {intent.version} to {plural(total, "machine")}… <kbd aria-hidden="true">a</kbd>
      </button>
      {hint && (
        <span id={`apb-${c.id}`} className={no && why === no ? "no" : "fhint"}>
          {hint}
        </span>
      )}
      {refused && why === refused && correct}
      <ResumeLink c={c} />
    </span>
  );
}

/** A 422 that names a rule of the machines: one is no longer the cluster's. */
const CHOSEN_GONE = "A chosen machine is no longer in the cluster. Choose again.";

/**
 * The confirmation, a dialog: the cluster, the version, the machines (all, or the ones chosen),
 * workers at once, the order and the try, the last apply when it failed, and the one button that
 * names the version and the machines. Esc and Cancel close it without a request.
 */
/** only: the dialog opens with that machine alone chosen, as "Apply version N to it" on the Configuration page asks. */
export function ConfirmApply(p: { c: Cluster; intent: ClusterIntent; matching: number; meta: boolean; only?: string; onClose(refocus: boolean): void; onMade(id: string): void }) {
  const { c, intent } = p;
  const navigate = useNavigate();
  const client = useQueryClient();
  const refresh = useRefresh(c.id);
  // The version shown when the confirmation opened: one saved meanwhile is refused (409), never applied unseen.
  const [version] = useState(intent.version);
  // One key per version and choice: the same request sent again is not made twice, another choice is another request.
  const keys = useRef(new Map<string, string>());
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<{ conflict: ApplyConflict | ""; asked: number; text: string } | null>(null);
  const [pick, setPick] = useState(Boolean(p.only));
  const [chosen, setChosen] = useState<string[]>(p.only ? [p.only] : []);
  const [atOnce, setAtOnce] = useState<AtOnce>("1");
  const group = useId();
  const batches = useId();
  const whole = intent.form === "whole";
  const reports = useIntentReports(c.id);
  const listed = useClusterMachines(c.id, pick || whole || Boolean(intent.machineIds));
  const all = listed.machines;
  // A whole form, and one of settings, reaches only the machines its version covers; a machine that joined later is not in the configuration.
  const covered = intent.machineIds ?? (whole ? [] : null);
  const machines = covered ? all.filter((x) => covered.includes(x.id)) : all;
  const left = covered && !listed.partial ? all.length - machines.length : 0;
  // The last apply, when it failed: the new one starts from the same first machine, when that machine is among the chosen.
  const last = useApplyList(c.id, 3).data?.items[0];
  const lastBad = last?.state === "failed" ? stoppedOn(last.machines) : undefined;

  const m = c.observed?.machines;
  const total = m?.total ?? 0;
  // Which machines the request reaches is said before it is made: while the list that says it is not
  // read, or was not read to its end with a covered machine still missing, there is no request.
  const unknown = pick
    ? ""
    : covered
      ? !listed.settled
        ? "The cluster's machines are being read."
        : !listed.loaded
          ? `The cluster's machines were not read: ${failure(listed.error)}.`
          : listed.partial && machines.length < covered.length
            ? `The first ${counted(all.length)} machines were read, and not all of version ${version} are among them: choose the machines.`
            : machines.length
              ? ""
              : `No machine of version ${version} is in the cluster now.`
      : m
        ? ""
        : "The agent has not reported the cluster's machines yet.";
  const now = useNow();
  // Of the whole and the settings form the hub refuses a machine it has no comparison of: one that
  // cannot be compared cannot be chosen.
  const byMachine = new Map((reports.data?.items ?? []).map((r) => [r.machineId, r]));
  const never = (id: string) => isRendered(intent) && cannotCompare(byMachine.get(id), now);
  // The machines in the order the agent takes them, as chosen.
  const picked = machines.filter((x) => chosen.includes(x.id) && !never(x.id));
  const cps = picked.filter((x) => x.role === "controlplane").length;
  const cpsAll = machines.filter((x) => x.role === "controlplane").length;
  const count = pick ? picked.length : covered ? machines.length : total;
  const cpCount = pick ? cps : covered ? cpsAll : (m?.controlPlane ?? 0);
  const workerCount = pick ? picked.length - cps : covered ? machines.length - cpsAll : (m?.worker ?? 0);
  const order = pick
    ? `${plural(cps, "control plane")}, then ${plural(picked.length - cps, "worker")}`
    : covered && !unknown
      ? `${plural(cpsAll, "control plane")}, then ${plural(machines.length - cpsAll, "worker")}`
    : !covered && m
      ? `${plural(m.controlPlane, "control plane")}, then ${plural(m.worker, "worker")}`
      : "control planes, then workers";
  // The version before, read once machines are chosen: a changed base reaches every machine.
  const before = useQuery({ ...getGetClusterIntentVersionQueryOptions(c.id, version - 1), enabled: pick && version > 1 });
  const baseChanged = pick && before.isSuccess && (before.data.patches ?? "") !== (intent.patches ?? "");
  const others = total - picked.length;
  // The machines the apply reaches, in the order the agent takes them: control planes, then workers.
  const reached = (pick ? picked : machines).slice().sort((x, y) => Number(y.role === "controlplane") - Number(x.role === "controlplane"));
  // What the request must acknowledge on the lines of its machines:
  // from the intent's read, or from the hub's 409 for the same choice when the read had none.
  const lines = pick ? picked.map((x) => lineOf(x.versions.talos)).filter(Boolean) : null;
  const choiceOf = (ids?: string[]) => `${version}:${atOnce}:${ids?.join(",") ?? ""}`;
  const current = choiceOf(pick ? picked.map((x) => x.id) : undefined);
  const [fromHub, setFromHub] = useState<{ choice: string; need: Needed } | null>(null);
  const need = fromHub?.choice === current ? fromHub.need : needed(intent.applyWarnings, lines);
  const needKey = need.words.join(",");
  // Each warning is acknowledged on its own; a new set of warnings starts with none.
  const [ack, setAck] = useState<{ key: string; words: ReadonlySet<string> }>({ key: "", words: new Set() });
  const ticked = ack.key === needKey ? need.words.filter((w) => ack.words.has(w)).length : 0;
  const acked = ticked === need.words.length;
  const tick = (w: string, on: boolean) =>
    setAck((was) => {
      const words = new Set(was.key === needKey ? was.words : []);
      if (on) {
        words.add(w);
      } else {
        words.delete(w);
      }
      return { key: needKey, words };
    });
  // The hub's validation of the version's parts: its errors stop the apply, as in the editor.
  const advice = useVersionAdvice(c.id, intent);
  // A whole form is applied bound to the read shown, where the cluster allows reads.
  const [readId, setReadId] = useState<string | undefined>(undefined);
  const [previewed, setPreviewed] = useState<ApplyPreviewed[]>([]);
  const needsRead = whole && c.attachment.configImport === "allowed" && !readId;
  // Of the whole and the settings form the hub refuses a request with a machine it has no comparison of this version for: the button waits for it.
  const waits = !isRendered(intent) ? 0 : reached.filter((x) => {
    const r = byMachine.get(x.id);
    return r ? r.comparison !== "current" || r.intentVersion !== version : reports.data?.partial === false;
  }).length;
  const dark = reached.filter((x) => never(x.id));
  const waiting = dark.length ? `${dark.length > 3 ? plural(dark.length, "machine") : dark.map((x) => x.hostname).join(", ")} cannot be compared with version ${version}: what an apply would change there cannot be told. Choose the other machines.` : waits ? `${plural(waits, "machine")} ${waits === 1 ? "is" : "are"} not compared with version ${version} yet: the hub would refuse the request. This button waits for it.` : "";
  const stop = waits > 0 || need.notApplied.length > 0 || !acked || needsRead || unknown !== "" || (advice.state === "done" && advice.errors > 0);
  const toggle = (id: string, on: boolean) => setChosen((was) => (on ? [...was.filter((x) => x !== id), id] : was.filter((x) => x !== id)));
  const start = async () => {
    if (busy || (pick && picked.length === 0) || stop) {
      return;
    }
    const ids = pick ? picked.map((x) => x.id) : undefined;
    const shown = whole && readId ? previewed.filter((x) => !ids || ids.includes(x.machineId)) : [];
    const choice = `${choiceOf(ids)}:${needKey}:${readId ?? ""}:${shown.map((x) => `${x.machineId}=${x.previewDigest}`).join(",")}`;
    let key = keys.current.get(choice);
    if (!key) {
      key = crypto.randomUUID();
      keys.current.set(choice, key);
    }
    setBusy(true);
    setRefused(null);
    try {
      const r = await createApplyRequest(
        c.id,
        {
          intentVersion: version,
          ...(ids ? { machineIds: ids } : {}),
          ...(atOnce === "1" ? {} : { workersAtOnce: atOnce }),
          ...(need.words.length ? { acknowledgedWarnings: need.words } : {}),
          ...(whole && readId ? { configImportId: readId } : {}),
          ...(shown.length ? { previewed: shown } : {}),
        },
        { headers: { "Idempotency-Key": key } },
      );
      client.setQueryData(getGetApplyRequestQueryKey(c.id, r.id), r);
      p.onMade(r.id);
      void refresh();
      p.onClose(false);
      navigate(`/clusters/${c.id}/intent/requests/${r.id}`, { state: { focus: "cancel" } });
    } catch (e) {
      const conflict = conflictOf(e);
      const gone = e instanceof ApiError && e.status === 422 && Boolean((e.problem as ApplyCreateProblem | undefined)?.rule);
      if (conflict === "previewChanged") {
        // Shown again as the machines are compared now.
        void client.invalidateQueries({
          predicate: (q) => typeof q.queryKey[0] === "string" && q.queryKey[0].startsWith(`/api/v1alpha1/clusters/${c.id}/config-imports/`) && q.queryKey[0].endsWith("/preview"),
        });
      }
      if (conflict === "warningsNotAcknowledged") {
        setFromHub({ choice: choiceOf(ids), need: fromProblem((e as ApiError).problem && ((e as ApiError).problem as ApplyProblem).warnings) });
        setAck({ key: "", words: new Set() });
      }
      setRefused({ conflict: conflict ?? "", asked: version, text: gone ? CHOSEN_GONE : conflict === undefined ? failure(e) : hubsWords(e, conflict) });
      await refresh();
    } finally {
      setBusy(false);
    }
  };

  const machinesRow = (
    <div className="f">
      <div className="seg2" role="radiogroup" aria-label="Machines">
        <label>
          <input type="radio" name={group} checked={!pick} onChange={() => setPick(false)} data-focus />
          All machines
        </label>
        <label>
          <input type="radio" name={group} checked={pick} onChange={() => setPick(true)} />
          Chosen machines
        </label>
      </div>
      {pick && (
        <div className="picks" role="group" aria-label="Chosen machines">
          {!listed.settled ? (
            <p className="note dim">Loading…</p>
          ) : !listed.loaded ? (
            <p className="note stale">The machines were not read: {failure(listed.error)}.</p>
          ) : (
            <>
              {machines.map((x) => (
                <label key={x.id}>
                  <input type="checkbox" checked={chosen.includes(x.id) && !never(x.id)} disabled={never(x.id)} onChange={(e) => toggle(x.id, e.target.checked)} />
                  {x.hostname} {x.addresses[0] && x.addresses[0] !== x.hostname && <span className="mono dim">{x.addresses[0]}</span>}{" "}
                  <span className="dim">{x.role === "controlplane" ? "control plane" : "worker"}</span>
                  {never(x.id) && <span className="warn small"> cannot be compared</span>}
                </label>
              ))}
              {listed.partial && <p className="note dim">The first {counted(all.length)} machines.</p>}
            </>
          )}
        </div>
      )}
      {left > 0 && <p className="note dim">{plural(left, "machine")} not in the configuration: Apply leaves {left === 1 ? "it" : "them"}{whole && `; an import of the cluster takes ${left === 1 ? "it" : "them"} in`}.</p>}
    </div>
  );
  const atOnceRow = (
    <div className="seg2" role="radiogroup" aria-label="Workers at a time, after the first">
      {AT_ONCE.map((v) => (
        <label key={v}>
          <input type="radio" name={batches} checked={atOnce === v} onChange={() => setAtOnce(v)} />
          {v.replaceAll("%", " %")}
        </label>
      ))}
    </div>
  );

  return (
    <Dialog title={`Apply version ${version}?`} onClose={() => p.onClose(true)} wide>
      <div className="cfg">
        {refused && (
          <div className="live-s bad" role="alert">
            <span>
              <b>Not applied.</b>{" "}
              {refused.text === CHOSEN_GONE || (refused.conflict && refused.text)
                ? refused.text
                : refused.conflict || !refused.text
                  ? conflictWords(refused.conflict, refused.asked, intent.version)
                  : `Not sent: ${refused.text}. Apply again: it is not made twice.`}
              {refused.conflict === "requestOpen" && (
                <>
                  {" "}
                  <Link className="inl" to={`/clusters/${c.id}/intent/requests${last && isOpen(last) ? `/${last.id}` : ""}`} onClick={() => p.onClose(false)}>
                    Open it
                  </Link>
                </>
              )}
            </span>
          </div>
        )}
        <div className="box">
          <Details
            items={[
              ["Cluster", <span data-row>{c.name} · {c.attachment.mode} · {c.observed?.talosVersions.join(", ") ?? "–"}</span>],
              ["Version", <span data-row>{version} · {utc(intent.savedAt)}</span>],
              ["Machines", machinesRow],
              ["Workers at once", atOnceRow],
              ["Order", `${order}. Control planes one at a time.`],
            ]}
          />
        </div>
        <ul className="plan">
          <li>Each machine gets the change in Talos&apos;s try mode. It keeps it only if it passes its checks within its window: {WINDOW}. Otherwise Talos takes it back.</li>
          <li>Checks: the node answers, its kubelet Ready, new connections reach Talos and the kubelet; on a control plane also etcd and the API server.</li>
          <li>A machine not kept stops every later batch; so do Cancel, a new version of the configuration and 2 min without the hub.</li>
        </ul>
        {need.notApplied.length > 0 ? (
          <Alert tone="err" title={`The manage mode never changes ${plural(need.notApplied.length, "path")} of version ${version}`}>
            <ul className="plan">
              {need.notApplied.slice(0, 5).map((x) => (
                <li key={warningPath(x)}>
                  <code>{warningPath(x)}</code> {notAppliedWhy(x)}
                </li>
              ))}
            </ul>
            <p>Take these out of the configuration to apply the rest.</p>
          </Alert>
        ) : (
          need.words.length > 0 && (
            <Alert tone="warn" title={`Version ${version} carries ${plural(need.words.length, "warning")} on these machines: acknowledge each`}>
              <ul className="plan">
                {need.words.map((w) => {
                  const at = need.paths.get(w) ?? [];
                  return (
                    <li key={w}>
                      <label className="ck">
                        <input type="checkbox" checked={ack.key === needKey && ack.words.has(w)} onChange={(e) => tick(w, e.target.checked)} />
                        <code>{w}</code> {WARNING_WORDS[w]}
                      </label>
                      {w === "overwritesChange" && whole && (
                        <>
                          {" "}
                          <Link className="inl" to={`/clusters/${c.id}/intent/config-import`} onClick={() => p.onClose(false)}>
                            Import it instead
                          </Link>
                        </>
                      )}
                      {at.length > 0 && (
                        <span className="mono dim">
                          {" "}
                          {at.slice(0, 3).join(", ")}
                          {at.length > 3 && ` and ${at.length - 3} more`}
                        </span>
                      )}
                    </li>
                  );
                })}
              </ul>
              <p className="fhint">
                Acknowledged: {ticked} of {need.words.length}.
              </p>
            </Alert>
          )
        )}
        {need.notCompared > 0 && (
          <Alert tone="warn">
            <p>
              {plural(need.notCompared, "machine")} of these Talos lines {need.notCompared === 1 ? "has" : "have"} no comparison of version {version} yet: what an apply would change there is not in these
              warnings, and a request that includes {need.notCompared === 1 ? "it" : "them"} is refused until the agent has compared {need.notCompared === 1 ? "it" : "them"}.
            </p>
          </Alert>
        )}
        {whole ? (
          <WholeChanges c={c} version={version} machines={reached} onRead={setReadId} onPreviewed={setPreviewed} />
        ) : (
          <PlanByEffect reports={reports.data?.items} lines={intent.applyWarnings} version={version} only={pick ? chosen : undefined} />
        )}
        <VersionAdvice advice={advice} version={version} />
        {baseChanged && picked.length > 0 && others > 0 && (
          <Alert tone="warn">
            <p>
              Version {version} changes the <b>base</b>, which every machine of {c.name} takes. Applied to {plural(picked.length, "chosen machine")} only, the other {plural(others, "machine")} will
              show as differing until version {version} is applied to them too. For a change meant only for some machines, save it as a patch for them instead.
            </p>
            <p>
              <button type="button" className="btn sm" onClick={() => setPick(false)}>
                Apply to all {total} instead
              </button>
            </p>
          </Alert>
        )}
        {lastBad && last && (!pick || picked.some((x) => x.addresses.includes(lastBad.machine))) && (
          <Alert tone="err">
            <p>
              The apply of version {last.intentVersion} stopped on <span data-row>{lastBad.machine}</span>. This one starts from the same first machine.
            </p>
          </Alert>
        )}
        <p className="fhint">
          {!pick && p.matching > 0 && `${plural(p.matching, "machine")} already ${p.matching === 1 ? "matches" : "match"}: passed over. `}
          {pick && "Machines not chosen are not changed. "}
          {!unknown && rolloutEstimate(cpCount, workerCount, atOnce, p.meta)}
        </p>
      </div>
      <div className="acts">
        <span id={`${group}-why`} className="fhint">
          {unknown || waiting || "You can stop it from the apply request."}
        </span>
        <button type="button" className="btn" onClick={() => p.onClose(true)}>
          Back
        </button>
        <button type="button" className="btn primary" disabled={busy || (pick && count === 0) || stop} aria-describedby={unknown || waiting ? `${group}-why` : undefined} onClick={() => void start()}>
          <Icon name="play" />
          Apply version {version}
          {!unknown && ` to ${plural(count, "machine")}`}
        </button>
      </div>
    </Dialog>
  );
}
