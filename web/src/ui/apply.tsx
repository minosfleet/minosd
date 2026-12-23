// An apply of a cluster's intent, on its own page under Apply requests: its
// head with Cancel while it is open, how far it is ("Machine 2 of 3") with
// one thin line, the machines as a vertical list grouped by phase (control
// planes one at a time, the first worker alone, then the workers), the
// current or stopped machine open on the agent's own steps with its try
// window, and beside it the request's details, the paths its change touches
// and what to do after an end that is not done. And the list of the newest
// requests. The commands handed out name the kube context the person gave
// for the cluster. Everything is read from the API; the one event stream per
// tab reads it again when a request changes (src/api/live.ts).

import { useQueryClient } from "@tanstack/react-query";
import {
  Fragment,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { Link, useLocation, useNavigate } from "react-router";

import { ApiError } from "../api/fetcher";
import {
  cancelApplyRequest,
  getGetApplyRequestQueryKey,
  getGetApplyRequestQueryOptions,
} from "../api/gen/minosd";
import type {
  ApplyRequest,
  ApplyRequestState,
  Cluster,
  IntentReport,
  MachineApplyProgress,
  MachineApplyStep,
} from "../api/gen/minosd.schemas";
import {
  agentLogCommand,
  blocked,
  clock,
  conflictWords,
  eventsCommand,
  failure,
  hms,
  isOpen,
  calledOffBy,
  machineWhy,
  machineWord,
  requestWhy,
  requestWord,
  runLogCommand,
  shellWord,
  stepMark,
  stepText,
  stoppedOn,
  ranOrder,
  tally,
  took,
  underFor,
  underTry,
  windowEnds,
} from "../lib/apply";
import { ago, count, plural, utc } from "../lib/format";
import { movedFor } from "../lib/intent";
import { useNow } from "../lib/useNow";
import { useQuery } from "@tanstack/react-query";
import { Icon } from "../shell/icons";
import { conflictOf, useApplyList, useRefresh } from "./applyList";
import { PageHead } from "./head";
import { Who } from "./who";
import { StateBadge } from "./page";
import { Card, Details } from "./parts";

const OPEN: ApplyRequestState[] = ["pending", "sent", "running"];

/** The kube context the person gave for a cluster, kept in this browser; a placeholder until they give one. */
export function useKubeContext(
  c: Pick<Cluster, "id">,
): [string, (v: string) => void] {
  const key = `minosd.kubeContext.${c.id}`;
  const [v, setV] = useState(() => {
    try {
      return localStorage.getItem(key) || "";
    } catch {
      return "";
    }
  });
  const set = (n: string) => {
    setV(n);
    try {
      if (n) {
        localStorage.setItem(key, n);
      } else {
        localStorage.removeItem(key);
      }
    } catch {
      // Kept for this page only.
    }
  };
  return [v || "KUBE_CONTEXT", set];
}

/** A command for the cluster, with its kube context and an inline way to change it. */
function ClusterCommand({
  c,
  command,
}: {
  c: Cluster;
  command(context: string): string;
}) {
  const [ctx, setCtx] = useKubeContext(c);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const text = command(ctx);
  return (
    <div className="ccmd">
      <div className="cmdrow">
        <pre className="code" data-cmd>
          {text}
        </pre>
        <CopyText text={text} label="the command" />
      </div>
      {editing ? (
        <form
          className="ctxf"
          onSubmit={(e) => {
            e.preventDefault();
            setCtx(draft.trim());
            setEditing(false);
          }}
        >
          <label>
            Kube context{" "}
            <input
              className="filter plain"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              autoFocus
            />
          </label>
          <button type="submit" className="btn sm">
            Save
          </button>
          <button
            type="button"
            className="btn sm"
            onClick={() => setEditing(false)}
          >
            Back
          </button>
        </form>
      ) : (
        <p className="fhint">
          For the kube context <code>{ctx}</code>.{" "}
          <button
            type="button"
            className="lnk"
            onClick={() => {
              setDraft(ctx);
              setEditing(true);
            }}
          >
            Change
          </button>
        </p>
      )}
    </div>
  );
}

function CopyText({ text, label }: { text: string; label: string }) {
  const [done, setDone] = useState(false);
  useEffect(() => {
    if (!done) {
      return;
    }
    const t = setTimeout(() => setDone(false), 1500);
    return () => clearTimeout(t);
  }, [done]);
  return (
    <button
      type="button"
      className="btn sm"
      aria-label={`Copy ${label}`}
      onClick={() => {
        navigator.clipboard.writeText(text).then(
          () => setDone(true),
          () => undefined,
        );
      }}
    >
      <Icon name={done ? "check" : "copy"} />
      {done ? "Copied" : "Copy"}
    </button>
  );
}

// ---------------------------------------------------------------- a request

/** A request read by its id, for its own address. */
export function useApplyRequest(clusterId: string, id: string | undefined) {
  return useQuery({
    ...getGetApplyRequestQueryOptions(clusterId, id ?? ""),
    enabled: Boolean(id),
  });
}

/** A request's state as a badge: its icon and word, blue while it runs. */
function RequestBadge({ state }: { state: string }) {
  const [tone, word] = requestWord(state);
  return (
    <StateBadge
      tone={tone === "acc" ? "acc" : tone === "off" ? "off" : tone}
      word={word}
    />
  );
}

/** The machines a request runs on: every machine but those not chosen. */
function chosenOf(ms: readonly MachineApplyProgress[]): MachineApplyProgress[] {
  return ms.filter((m) => m.state !== "notChosen");
}

/** The machines a request is at: which one of how many it runs on, and how many ended each way. Machines not chosen are not counted. */
function progress(all: readonly MachineApplyProgress[]) {
  const ms = ranOrder(chosenOf(all), (m) => m.startedAt);
  const confirmed = ms.filter((m) => m.state === "confirmed").length;
  const same = ms.filter(
    (m) => m.state === "refused" && m.reason === "noChange",
  ).length;
  const kept = confirmed + same;
  const running = ms.filter((m) => m.state === "applying").length;
  const waiting = ms.filter((m) => m.state === "pending").length;
  const bad = ms.filter(
    (m) =>
      m.state === "failed" ||
      m.state === "rolledBack" ||
      (m.state === "refused" && m.reason !== "noChange"),
  ).length;
  const broke = ms.some((m) => stoppedOn([m]) && m.reason !== "canceled");
  const at = ms.findIndex((m) => m.state === "applying");
  const stop = ms.findIndex((m) => m === stoppedOn(ms));
  const last = ms.reduce(
    (n, m, i) =>
      m.state !== "pending" && m.state !== "skipped" && m.state !== "notChosen"
        ? i
        : n,
    -1,
  );
  const k = (at >= 0 ? at : stop >= 0 ? stop : last) + 1;
  return {
    kept,
    confirmed,
    same,
    running,
    waiting,
    bad,
    broke,
    k,
    ended: ms.length - waiting - running,
  };
}

/** The progress as one sentence: where it is, or where it ended. broke: a machine failed, not one taken back for the stop. */
export function headline(state: string, k: number, n: number, broke = true): string {
  if (k === 0) {
    // The rollout's machines are listed from its start, all still pending: none was reached.
    return state === "failed"
      ? "Failed before any machine"
      : state === "canceled"
        ? "Canceled before any machine"
        : state === "done"
          ? n === 1
            ? "Done on its 1 machine"
            : `Done on all ${count(n)} machines`
          : `${plural(n, "machine")} to go`;
  }
  switch (state) {
    case "pending":
    case "sent":
      return `${plural(n, "machine")} to go`;
    case "done":
      return n === 1
        ? "Done on its 1 machine"
        : `Done on all ${count(n)} machines`;
    case "failed":
      // A run the agent or a new version stopped: the machine it had reached did not fail.
      return broke ? `Failed on machine ${k} of ${n}` : `Stopped at machine ${k} of ${n}`;
    case "canceled":
      return `Canceled at machine ${k} of ${n}`;
  }
  return `Machine ${k} of ${n}`;
}

/** One request: its head with Cancel while it is open, how far it is, its machines by phase, and beside them its details, its change and what to do. */
export function RequestPanel(p: {
  c: Cluster;
  r: ApplyRequest;
  hosts: Map<string, string>;
  reports: readonly IntentReport[];
  current: number | undefined;
  /** The cluster's intent is the whole form, where an apply is not reverted yet. */
  whole?: boolean;
  operator: boolean;
}) {
  const { c, r } = p;
  const location = useLocation();
  const navigate = useNavigate();
  const client = useQueryClient();
  const refresh = useRefresh(c.id);
  const open = isOpen(r);
  const now = useNow(open ? 1000 : 60_000);
  // Where the focus goes once the Cancel button is gone: the progress, which says the state.
  const head = useRef<HTMLElement>(null);
  const [busy, setBusy] = useState(false);
  const [cancelErr, setCancelErr] = useState("");
  const wantsFocus =
    (location.state as { focus?: string } | null)?.focus === "cancel";
  // The button is in the page's header, drawn there once the header is: focused when it arrives.
  const cancelRef = useCallback(
    (el: HTMLButtonElement | null) => {
      if (el && wantsFocus) {
        el.focus();
      }
    },
    [wantsFocus],
  );

  const cancel = async () => {
    if (busy) {
      return;
    }
    setBusy(true);
    setCancelErr("");
    try {
      const fresh = await cancelApplyRequest(c.id, r.id);
      client.setQueryData(getGetApplyRequestQueryKey(c.id, r.id), fresh);
      head.current?.focus();
    } catch (e) {
      const conflict = conflictOf(e);
      setCancelErr(
        conflict !== undefined
          ? conflictWords(conflict)
          : `Not sent: ${failure(e)}.`,
      );
    } finally {
      await refresh();
      setBusy(false);
    }
  };

  const name = (m: { machine: string; machineId?: string }) =>
    (m.machineId && p.hosts.get(m.machineId)) ||
    p.hosts.get(m.machine) ||
    m.machine;
  const line = stateLine(r, name);
  const canCancel = p.operator && open && !r.cancelRequested;
  const bad = stoppedOn(r.machines);
  // Applying the same text again would be refused the same way: the next step is the patches.
  const edit =
    p.operator &&
    !open &&
    bad?.state === "refused" &&
    bad.reason === "intentInvalid";
  const again =
    p.operator &&
    !edit &&
    !blocked(c, p.operator) &&
    !open &&
    r.state !== "done" &&
    p.current !== undefined;
  // The latest change after version 1, applied to at least one machine, can be reverted: on History, where its panel opens.
  const revert =
    p.operator &&
    !p.whole &&
    !open &&
    r.intentVersion > 1 &&
    p.current === r.intentVersion &&
    r.machines.some((m) => m.state === "confirmed");
  const todo = whatToDo(c, r, name, p.reports);
  const pr = progress(r.machines);
  const n = chosenOf(r.machines).length;
  const cps = r.machines.filter((m) => m.controlPlane).length;
  const tryWindow = r.machines
    .flatMap((m) => m.steps ?? [])
    .find((s) => s.step === "sentTry" && s.seconds)?.seconds;
  const paths = changed(r.machines);
  return (
    <div className="ap">
      <PageHead
        title={`Apply of v${r.intentVersion}`}
        trail={[{ label: `v${r.intentVersion}` }]}
        badge={<RequestBadge state={r.state} />}
        facts={
          <span data-row>
            Asked {utc(r.createdAt)} by <Who a={r.requestedBy} compact />
            {r.endedAt ? ` · ended ${hms(r.endedAt)}` : ""} ·{" "}
            {took(
              r.createdAt,
              r.endedAt || (open ? new Date(now).toISOString() : undefined),
            )}
          </span>
        }
        actions={
          <>
            <Link className="btn" to={`/clusters/${c.id}/intent`}>
              <Icon name="file-text" />
              Configuration
            </Link>
            {revert && (
              <Link
                className="btn"
                to={`/clusters/${encodeURIComponent(c.id)}/history?revert=${encodeURIComponent(r.id)}`}
              >
                <Icon name="history" />
                Revert…
              </Link>
            )}
            {canCancel && (
              <button
                ref={cancelRef}
                type="button"
                className="btn danger"
                disabled={busy}
                onClick={() => void cancel()}
              >
                <Icon name="x" />
                Cancel
              </button>
            )}
          </>
        }
      />
      {cancelErr && (
        <div className="live-s bad" role="alert">
          <span>
            <b>Not canceled.</b> {cancelErr}
          </span>
        </div>
      )}
      <section
        className="panel prog"
        aria-label="Progress"
        ref={head}
        tabIndex={-1}
      >
        <div className="hd">
          {n > 0 && (
            <b className="big" data-row>
              {headline(r.state, pr.k, n, pr.broke)}
            </b>
          )}
          <span
            className={`stline ${line.tone}`}
            role={
              line.tone === "warn" || line.tone === "bad" ? "alert" : "status"
            }
          >
            {line.parts}
          </span>
          {n > 0 && (
            <span className="cnts" data-row>
              <span className={pr.confirmed ? "ok" : "dim"}>
                {pr.confirmed > 0 && <Icon name="circle-check" />}
                {count(pr.confirmed)} kept
              </span>
              {pr.same > 0 && (
                <span className="ok">
                  <Icon name="circle-check" />
                  {count(pr.same)} no change
                </span>
              )}
              {pr.running > 0 && (
                <span className="acc">{count(pr.running)} in progress</span>
              )}
              {pr.waiting > 0 && (
                <span className="dim">{count(pr.waiting)} waiting</span>
              )}
              {pr.bad > 0 && (
                <span className="crit">
                  <Icon name="circle-x" />
                  {count(pr.bad)} not kept
                </span>
              )}
            </span>
          )}
        </div>
        {n > 0 && (
          <div
            className={
              pr.bad ? "bar4 err" : r.state === "done" ? "bar4 ok" : "bar4"
            }
            aria-hidden="true"
          >
            <i
              style={{
                width: `${Math.round((100 * (pr.ended + pr.running / 2)) / n)}%`,
              }}
            />
          </div>
        )}
      </section>
      <div className="cm">
        <div className="col">
          {n > 0 && (
            <Machines c={p.c} r={r} name={name} now={now} reports={p.reports} />
          )}
        </div>
        <div className="col">
          {todo.length > 0 && (
            <Card title="What to do">
              <ol className="todo">
                {todo.map((t, i) => (
                  <li key={i}>
                    <span className="rk">
                      <span className="nb">{i + 1}</span>
                    </span>
                    <div>{t}</div>
                  </li>
                ))}
              </ol>
              {edit && (
                <div className="acts">
                  <Link
                    className="btn primary"
                    to={`/clusters/${c.id}/intent/edit`}
                  >
                    Change…
                  </Link>
                </div>
              )}
              {again && (
                <div className="acts">
                  <button
                    type="button"
                    className="btn"
                    onClick={() =>
                      navigate(`/clusters/${c.id}/intent`, {
                        state: { apply: true },
                      })
                    }
                  >
                    <Icon name="play" />
                    Apply version {p.current}
                    {p.current === r.intentVersion ? " again" : ""}…
                  </button>
                </div>
              )}
            </Card>
          )}
          <Card title="Details">
            <Details
              items={[
                ["State", <RequestBadge state={r.state} />],
                [
                  "Version",
                  <Link to={`/clusters/${c.id}/intent`}>
                    {r.intentVersion}
                  </Link>,
                ],
                [
                  "Asked",
                  <span data-row>
                    <Who a={r.requestedBy} /> · {utc(r.createdAt)}
                  </span>,
                ],
                ...(r.sentAt
                  ? [
                      ["Taken", <span data-row>{hms(r.sentAt)}</span>] as [
                        ReactNode,
                        ReactNode,
                      ],
                    ]
                  : []),
                ...(r.endedAt
                  ? [
                      ["Ended", <span data-row>{hms(r.endedAt)}</span>] as [
                        ReactNode,
                        ReactNode,
                      ],
                    ]
                  : []),
                ...(r.cancelRequested
                  ? [
                      [
                        "Cancel",
                        <>
                          asked by <Who a={r.canceledBy} />
                        </>,
                      ] as [ReactNode, ReactNode],
                    ]
                  : []),
                ...(n
                  ? [
                      [
                        "Machines",
                        <span data-row>
                          {count(n)} · {plural(cps, "control plane")},{" "}
                          {plural(n - cps, "worker")}
                        </span>,
                      ] as [ReactNode, ReactNode],
                    ]
                  : []),
                [
                  "Workers at once",
                  <span data-row>{r.workersAtOnce ?? "1"}</span>,
                ],
                ...(tryWindow
                  ? [
                      ["Try window", <span data-row>{tryWindow} s</span>] as [
                        ReactNode,
                        ReactNode,
                      ],
                    ]
                  : []),
                [
                  "Id",
                  <span className="mono" data-row>
                    {r.id}
                  </span>,
                ],
              ]}
            />
          </Card>
          {paths.names.length > 0 && (
            <Card
              title="The change"
              actions={
                <span className="dim">
                  {plural(paths.names.length + paths.more, "path")}
                </span>
              }
            >
              <ul className="chg" data-row>
                {paths.names.map((x) => (
                  <li key={x} className="mono">
                    {x}
                  </li>
                ))}
                {paths.more > 0 && (
                  <li className="dim">and {count(paths.more)} more</li>
                )}
              </ul>
            </Card>
          )}
          {open && (
            <Card title="Follow it from a terminal">
              <div className="cbody">
                <ClusterCommand c={c} command={eventsCommand} />
              </div>
            </Card>
          )}
        </div>
      </div>
    </div>
  );
}

/** The intent's paths the change touches, as the agent's "built" steps name them, once each. */
function changed(ms: readonly MachineApplyProgress[]): {
  names: string[];
  more: number;
} {
  const names = new Set<string>();
  let more = 0;
  for (const s of ms.flatMap((m) => m.steps ?? [])) {
    if (s.step === "built") {
      for (const p of s.paths ?? []) {
        names.add(
          p.document === "v1alpha1" ? p.path : `${p.document} ${p.path}`,
        );
      }
      more = Math.max(more, s.pathsLeftOut ?? 0);
    }
  }
  return { names: [...names], more };
}

/** The state line of a request: what it does now, first (as every screen's state line). */
function stateLine(
  r: ApplyRequest,
  name: (m: { machine: string; machineId?: string }) => string,
): { tone: string; parts: ReactNode } {
  const ms = r.machines;
  const t = underTry(ms);
  const when = (iso: string | undefined) => <span data-row>{hms(iso)}</span>;
  if (isOpen(r) && r.cancelRequested) {
    const waiting = ms.filter((m) => m.state === "pending").length;
    return {
      tone: "",
      parts: (
        <>
          <b>Stopping</b>
          {t && windowEnds(t) ? (
            <span>
              <span data-row>{name(t)}</span> is not confirmed once the agent
              hears the cancel: Talos takes it back when its window ends at{" "}
              <span data-row>{hms(windowEnds(t))}</span>, unless a confirmation
              sent before took
            </span>
          ) : t ? (
            <span>
              <span data-row>{name(t)}</span> is not confirmed once the agent
              hears the cancel; its try may not be sent yet
            </span>
          ) : (
            <span>the agent begins no further machine</span>
          )}
          {waiting > 0 && <span>{count(waiting)} not touched</span>}
        </>
      ),
    };
  }
  switch (r.state) {
    case "pending":
      return {
        tone: "",
        parts: (
          <>
            <b>Asked: waiting for the agent</b>
            <span>it asks every 30 s</span>
          </>
        ),
      };
    case "sent":
      return {
        tone: "",
        parts: (
          <>
            <b>Taken by the agent</b>
            <span>it begins with the first machine</span>
          </>
        ),
      };
    case "running": {
      const kept = ms.filter((m) => m.state === "confirmed").length;
      return {
        tone: "",
        parts: (
          <>
            <b>Applying version {r.intentVersion}</b>
            {ms.length > 0 && (
              <span>
                {count(kept)} of {count(ms.length)} confirmed
              </span>
            )}
            {t && (
              <span>
                <span data-row>{name(t)}</span> under its try
              </span>
            )}
          </>
        ),
      };
    }
    case "done":
      return {
        tone: "ok",
        parts: (
          <>
            <b>Applied version {r.intentVersion}</b>
            {ms.length > 0 && <span>{tally(ms)}</span>}
            {r.startedAt && <span>took {took(r.createdAt, r.endedAt)}</span>}
          </>
        ),
      };
    case "canceled":
      return {
        tone: "",
        parts: (
          <>
            <b>
              Canceled by <Who a={r.canceledBy} compact />
            </b>
            {ms.length > 0 && <span>{tally(ms)}</span>}
          </>
        ),
      };
  }
  // Failed, or a state this interface does not know.
  const bad = stoppedOn(ms);
  if (r.reason === "agentLost") {
    return {
      tone: "warn",
      parts: (
        <>
          <b>Lost: no word from the agent for 10 min</b>
          <span>last report {when(r.updatedAt)}</span>
          {ms.length > 0 && <span>{tally(ms)}</span>}
        </>
      ),
    };
  }
  if (r.reason === "notTaken") {
    return {
      tone: "warn",
      parts: (
        <>
          <b>Not taken: nothing changed</b>
          <span>the agent did not ask for 10 min</span>
        </>
      ),
    };
  }
  if (r.reason === "intentChanged" && ms.some((m) => m.reason === "canceled")) {
    return {
      tone: "warn",
      parts: (
        <>
          <b>Stopped: the configuration was changed while it ran</b>
          <span>{tally(ms)}</span>
        </>
      ),
    };
  }
  if (bad) {
    const host = <span data-row>{name(bad)}</span>;
    const head =
      bad.state === "failed" ? (
        <b>Failed on {host}: its configuration is unknown</b>
      ) : bad.state === "refused" ? (
        <b>
          Refused on {host}
          {ms.some((m) => m.state === "confirmed") ? "" : ": nothing changed"}
        </b>
      ) : (
        <b>Failed on {host}: rolled back</b>
      );
    return {
      tone: bad.state === "failed" ? "bad" : "warn",
      parts: (
        <>
          {head}
          <span>{tally(ms)}</span>
        </>
      ),
    };
  }
  const started = ms.some((m) => m.state !== "pending");
  return {
    tone: "warn",
    parts: (
      <>
        <b>{started ? "Stopped" : "Not run"}</b>
        <span>{requestWhy(r.reason)[0] || `state ${r.state}`}</span>
        {!started && <span>nothing changed</span>}
      </>
    ),
  };
}

/**
 * What the comparison said of a machine's invalid paths, for the version the request applied: the
 * agent's own messages (no values), each with where Talos moved the field on the machine's line.
 */
function invalidOn(
  m: MachineApplyProgress,
  r: ApplyRequest,
  reports: readonly IntentReport[],
): { message: string; moved: string }[] {
  const rep = m.machineId
    ? reports.find(
        (x) =>
          x.machineId === m.machineId && x.intentVersion === r.intentVersion,
      )
    : undefined;
  const out = new Map<string, string>();
  for (const e of rep?.paths ?? []) {
    if (e.state === "invalid" && e.message && !out.has(e.message)) {
      const mv = movedFor(e.message, rep?.talosVersion);
      out.set(
        e.message,
        mv
          ? `On Talos ${mv.line} ${mv.field.what} are in ${mv.field.kind}.`
          : "",
      );
    }
  }
  return [...out].map(([message, moved]) => ({ message, moved }));
}

/**
 * The machines of a request split into the phases the agent takes them in, in the order they ran (ranOrder): control planes, the first
 * chosen worker alone, then the workers; machines not chosen apart, last.
 */
function phases(
  r: ApplyRequest,
): { title: string; ms: { m: MachineApplyProgress; i: number }[] }[] {
  const all = r.machines.map((m, i) => ({ m, i }));
  const reached = ranOrder(
    all.filter((x) => x.m.state !== "notChosen"),
    (x) => x.m.startedAt,
  );
  const cps = reached.filter((x) => x.m.controlPlane);
  const ws = reached.filter((x) => !x.m.controlPlane);
  const at =
    r.workersAtOnce && r.workersAtOnce !== "1"
      ? `${r.workersAtOnce.replaceAll("%", " %")} at once`
      : "one at a time";
  return [
    { title: "Control planes, one at a time", ms: cps },
    { title: "First worker, alone", ms: ws.slice(0, 1) },
    { title: `Workers, ${at}`, ms: ws.slice(1) },
    { title: "Not chosen", ms: all.filter((x) => x.m.state === "notChosen") },
  ].filter((g) => g.ms.length > 0);
}

/** What a phase of machines came to, in a few words. */
function phaseWords(ms: { m: MachineApplyProgress }[]): string {
  const p = progress(ms.map((x) => x.m));
  if (p.running) {
    return "in progress";
  }
  if (p.bad) {
    return "stopped";
  }
  if (p.waiting === ms.length) {
    return "waiting";
  }
  const said = [
    p.confirmed ? `${count(p.confirmed)} of ${count(ms.length)} kept` : "",
    p.same ? `${count(p.same)} no change` : "",
  ].filter(Boolean);
  return said.join(", ") || `0 of ${count(ms.length)} kept`;
}

const dotOf: Record<string, string> = {
  ok: "ok",
  crit: "crit",
  warn: "crit",
  acc: "now",
  off: "",
};

/** The machines of a request, grouped by phase, one row each; a machine with a log opens on its steps. */
function Machines({
  c,
  r,
  name,
  now,
  reports,
}: {
  c: Cluster;
  r: ApplyRequest;
  name(m: { machine: string; machineId?: string }): string;
  now: number;
  reports: readonly IntentReport[];
}) {
  const halt = stoppedOn(r.machines);
  // The machine under its try while the request runs, and the one it stopped on, are open from the start.
  const [open, setOpen] = useState<ReadonlySet<string>>(
    () =>
      new Set(
        [underTry(r.machines), halt].flatMap((m) =>
          m?.steps?.length ? [m.machine] : [],
        ),
      ),
  );
  const toggle = (machine: string) =>
    setOpen((o) => {
      const n = new Set(o);
      if (!n.delete(machine)) {
        n.add(machine);
      }
      return n;
    });
  const live = isOpen(r);
  return (
    <section className="panel" aria-labelledby="mt-h">
      <div className="ph">
        <h2 id="mt-h">Machines</h2>
        <span className="dim">in the order they run</span>
      </div>
      <div className="mrc">
      <table
        className="t mr"
        aria-label="Machines, in the order the agent takes them"
      >
        {/* The widths live here: the header row is hidden, so it sets none. What takes the rest. */}
        <colgroup>
          <col className="w-ic" />
          <col className="w-host" />
          <col className="w-role" />
          <col />
          <col className="w-tm" />
          <col className="w-took" />
          <col className="w-stp" />
        </colgroup>
        <thead className="vh">
          <tr>
            <th>State</th>
            <th>Machine</th>
            <th>Role</th>
            <th>What</th>
            <th>Started</th>
            <th>Took</th>
            <th>Steps</th>
          </tr>
        </thead>
        <tbody>
          {phases(r).map((g) => (
            <Fragment key={g.title}>
              <tr className="phase">
                <th colSpan={5} scope="colgroup">
                  {g.title}
                </th>
                <td className="r" colSpan={2}>
                  {phaseWords(g.ms)}
                </td>
              </tr>
              {g.ms.map(({ m, i }) => {
                const [tone, word] = machineWord(m.state, m.reason);
                const applying = m.state === "applying";
                let why = machineWhy(m.state, m.reason, calledOffBy(r));
                if (applying && r.cancelRequested && live) {
                  const ends = windowEnds(m);
                  why = ends
                    ? `Not confirmed once the agent hears the cancel: Talos takes the change back when its window ends at ${hms(ends)}, unless a confirmation sent before took.`
                    : "Not confirmed once the agent hears the cancel. Its try may not have been sent yet; the agent reads what the machine holds.";
                } else if (applying && r.state === "running") {
                  why = `${why} Under it for ${clock(underFor(m.startedAt, now))}.`;
                } else if (applying && !live) {
                  why =
                    "Last reported under its try. Talos takes it back at the end of the window unless it was kept.";
                } else if (
                  m.state === "skipped" &&
                  m.reason === "halted" &&
                  halt
                ) {
                  why = `The rollout stopped at ${name(halt)}.`;
                }
                const invalid =
                  m.state === "refused" && m.reason === "intentInvalid"
                    ? invalidOn(m, r, reports)
                    : [];
                const shown = name(m);
                const isOpenRow = open.has(m.machine);
                const badRow =
                  tone === "crit" ||
                  (tone === "warn" && m.state !== "refused") ||
                  m === halt;
                const steps = m.steps ?? [];
                return (
                  <Fragment key={`${i} ${m.machine}`}>
                    <tr
                      className={
                        [
                          applying && live ? "now" : badRow ? "bad" : "",
                          steps.length ? "click" : "",
                        ]
                          .join(" ")
                          .trim() || undefined
                      }
                      onClick={
                        steps.length ? () => toggle(m.machine) : undefined
                      }
                    >
                      <td className="ic">
                        <span
                          className={`dot ${applying && live ? "now" : (dotOf[tone] ?? "")}`}
                          aria-hidden="true"
                        >
                          {tone === "ok" ? (
                            <Icon name="tick" className="i mk" />
                          ) : tone === "crit" || tone === "warn" ? (
                            <Icon name="x" className="i mk" />
                          ) : null}
                        </span>
                      </td>
                      <td className="host">
                        <b data-row>{shown}</b>
                        {shown !== m.machine && (
                          <span className="mono dim" data-row>
                            {m.machine}
                          </span>
                        )}
                        {/* No role in the group's title: said here where the role's column has no room. */}
                        {m.state === "notChosen" && (
                          <span className="rl dim">
                            {m.controlPlane ? "control plane" : "worker"}
                          </span>
                        )}
                      </td>
                      <td className="role">
                        {m.controlPlane ? "control plane" : "worker"}
                      </td>
                      <td className="rsn">
                        <b className={`sw ${tone}`}>{word}</b>
                        {why && (
                          <span
                            className={
                              m.state === "failed" ? "wy crit" : "wy dim"
                            }
                          >
                            {" "}
                            {why}
                          </span>
                        )}
                        {invalid.map((x) => (
                          <span key={x.message} className="moved">
                            <span className="msg">{x.message}</span>
                            {x.moved && (
                              <span className="dim small"> {x.moved}</span>
                            )}
                          </span>
                        ))}
                      </td>
                      <td className="tm">
                        <span data-row>
                          {m.startedAt ? hms(m.startedAt) : "–"}
                        </span>
                      </td>
                      <td className="tm">
                        <span data-row>
                          {m.endedAt
                            ? took(m.startedAt, m.endedAt) || "–"
                            : applying && m.startedAt
                              ? took(m.startedAt, new Date(now).toISOString())
                              : "–"}
                        </span>
                      </td>
                      <td className="stp">
                        {steps.length > 0 && (
                          <button
                            type="button"
                            className="btn icon ghost chev"
                            aria-expanded={isOpenRow}
                            aria-label={`Steps (${steps.length + (m.stepsLeftOut ?? 0)})`}
                            title={
                              isOpenRow ? "Hide the steps" : "Show the steps"
                            }
                            onClick={(e) => {
                              e.stopPropagation();
                              toggle(m.machine);
                            }}
                          >
                            <Icon name="chevron-down" />
                          </button>
                        )}
                      </td>
                    </tr>
                    {isOpenRow && steps.length > 0 && (
                      <tr
                        className={
                          applying && live
                            ? "tlr now"
                            : badRow
                              ? "tlr bad"
                              : "tlr"
                        }
                      >
                        <td colSpan={7}>
                          <StepLog
                            c={c}
                            m={m}
                            canceled={r.cancelRequested}
                            live={live && applying}
                            bad={badRow}
                            now={now}
                            host={(a) =>
                              name(
                                r.machines.find((x) => x.machine === a) ?? {
                                  machine: a,
                                },
                              )
                            }
                          />
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </Fragment>
          ))}
        </tbody>
      </table>
      </div>
    </section>
  );
}

/** A step as a point of the timeline: done, failed, a rollback seen, or something this console does not know. */
function stepClass(s: MachineApplyStep): string {
  const [tone] = stepMark(s);
  return tone === "ok"
    ? "ok"
    : tone === "crit"
      ? "crit"
      : tone === "warn"
        ? "back"
        : "";
}

/**
 * A machine's log: the agent's own steps as a vertical timeline with their times, the try window
 * while the machine is under it, and the command for the agent's log in the cluster. Talos's own
 * text never reaches minosd.
 */
function StepLog({
  c,
  m,
  canceled,
  live,
  bad,
  now,
  host,
}: {
  c: Cluster;
  m: MachineApplyProgress;
  canceled: boolean;
  live: boolean;
  bad: boolean;
  now: number;
  host(addr: string): string;
}) {
  const steps = m.steps ?? [];
  const left = m.stepsLeftOut ?? 0;
  const sent = [...steps].reverse().find((s) => s.step === "sentTry");
  const from = sent ? Date.parse(sent.at) : NaN;
  const win =
    sent?.seconds && live && !Number.isNaN(from)
      ? {
          s: sent.seconds,
          from,
          gone: Math.min(
            sent.seconds,
            Math.max(0, Math.floor((now - from) / 1000)),
          ),
        }
      : null;
  return (
    <div className="tlw">
      <ol className="atl" aria-label={`Steps of ${host(m.machine)}`}>
        {steps.map((s, i) => {
          const [, mark] = stepMark(s);
          const [title, note] = stepParts(s, host, canceled);
          // A step is told when it ends: it took the time since the one before it, or since the machine's turn came.
          const d = i > 0 ? lasted(Date.parse(s.at) - Math.max(Date.parse(steps[i - 1]?.at ?? s.at), Date.parse(m.startedAt ?? "") || 0)) : "";
          return (
            <li key={`${i} ${s.step}`} className={stepClass(s)}>
              {/* The drawn mark is the point's picture; the outcome is its name. */}
              <span className="dot" role="img" aria-label={s.outcome}>
                <Icon name={mark} className="i mk" />
              </span>
              <span className="nm">
                {title}
                {note && <span className="nt dim small">{note}</span>}
              </span>
              <span className="tm" data-row>
                {hms(s.at)}
                {d && ` · ${d}`}
              </span>
            </li>
          );
        })}
      </ol>
      {win && (
        <div className="win" data-row>
          <div className="lbls">
            <b>
              {win.gone} s of the {win.s} s try window
            </b>
            <span>
              Talos takes it back at{" "}
              {hms(new Date(win.from + win.s * 1000).toISOString())} unless kept
            </span>
          </div>
          <div className="bar4" aria-hidden="true">
            <i style={{ width: `${Math.round((100 * win.gone) / win.s)}%` }} />
          </div>
        </div>
      )}
      {left > 0 && (
        <p className="dim small">
          {plural(left, "step")} before the last left out.
        </p>
      )}
      {/* A machine that ended badly gets the way to the agent's own log; the others need none. */}
      {bad && (
        <>
          <p className="fhint">
            Talos&apos;s own messages are not sent to minosd. The agent&apos;s
            log in the cluster:
          </p>
          <ClusterCommand
            c={c}
            command={(ctx) => agentLogCommand(ctx, m.machine)}
          />
        </>
      )}
    </div>
  );
}

/** A step as its title and, beneath, what it carried: the paths of the change, the try's window. */
function stepParts(
  s: MachineApplyStep,
  host: (addr: string) => string,
  canceled: boolean,
): [string, ReactNode] {
  if (s.step === "built" && s.outcome === "done") {
    // A path the change takes back to Talos's default (the settings form) says so.
    const ps = (s.paths ?? []).map(
      (p) =>
        (p.document === "v1alpha1" ? p.path : `${p.document} ${p.path}`) +
        (p.talosDefault ? " (back to Talos's default)" : ""),
    );
    const n = ps.length + (s.pathsLeftOut ?? 0);
    return [
      stepText({ ...s, paths: [], pathsLeftOut: 0 }, host, canceled),
      n > 0 ? (
        <>
          {plural(n, "path")}
          {ps.length > 0 && ": "}
          <span className="mono">
            {ps.join(", ")}
            {s.pathsLeftOut ? ", …" : ""}
          </span>
        </>
      ) : null,
    ];
  }
  if (s.step === "sentTry" && s.outcome === "done" && s.seconds) {
    return [
      stepText({ ...s, seconds: undefined }, host, canceled),
      `Talos takes it back after ${s.seconds} s unless kept`,
    ];
  }
  return [stepText(s, host, canceled), null];
}

/** A step's length: tenths under a second, then seconds, then minutes and seconds. */
function lasted(ms: number): string {
  if (!(ms >= 100)) {
    return "";
  }
  if (ms < 10_000) {
    return `${(ms / 1000).toFixed(1).replace(/\.0$/, "")} s`;
  }
  const t = Math.round(ms / 1000);
  return t < 60 ? `${t} s` : `${Math.floor(t / 60)} min ${t % 60} s`;
}

/** What to do after an end that is not done: the reason's next step, and the commands that check without minosd. */
function whatToDo(
  c: Cluster,
  r: ApplyRequest,
  name: (m: { machine: string; machineId?: string }) => string,
  reports: readonly IntentReport[],
): ReactNode[] {
  // The document a refused path belongs in on the machine's Talos line, when Talos moved it there.
  const movedOf = (m: MachineApplyProgress) => {
    const rep = m.machineId
      ? reports.find(
          (x) =>
            x.machineId === m.machineId && x.intentVersion === r.intentVersion,
        )
      : undefined;
    return (rep?.paths ?? [])
      .map((e) =>
        e.state === "invalid"
          ? movedFor(e.message, rep?.talosVersion)?.field.kind
          : undefined,
      )
      .find(Boolean);
  };
  const events = <ClusterCommand c={c} command={eventsCommand} />;
  const pods = (
    <ClusterCommand
      c={c}
      command={(ctx) =>
        `kubectl --context ${shellWord(ctx)} -n minosd-system get pods`
      }
    />
  );
  if (r.state === "done" || isOpen(r)) {
    return [];
  }
  const bad = stoppedOn(r.machines);
  const check = (m: { machine: string; machineId?: string }) => (
    <>
      Check <span data-row>{name(m)}</span> with talosctl before you apply
      again. Its whole configuration holds the cluster&apos;s keys: read it
      where no one else sees the screen.
    </>
  );
  if (r.state === "canceled") {
    const ms = r.machines;
    const n = (st: string) => ms.filter((m) => m.state === st).length;
    const lost = ms.filter((m) => m.state === "failed");
    const changed =
      n("confirmed") +
      n("rolledBack") +
      lost.length +
      ms.filter((m) => m.state === "refused" && m.reason !== "noChange").length;
    if (!changed) {
      return ["Nothing was changed. Apply again when you are ready."];
    }
    const untouched = n("skipped") + n("pending");
    const said = [
      n("confirmed")
        ? `${plural(n("confirmed"), "machine")} ${n("confirmed") === 1 ? "keeps" : "keep"} version ${r.intentVersion}.`
        : "",
      n("rolledBack")
        ? `${plural(n("rolledBack"), "machine")} that got a try ${n("rolledBack") === 1 ? "runs its" : "run their"} earlier configuration.`
        : "",
      untouched
        ? `${plural(untouched, "machine")} ${untouched === 1 ? "was" : "were"} not touched.`
        : "",
    ].filter(Boolean);
    const out: ReactNode[] = said.length ? [said.join(" ")] : [];
    for (const m of lost) {
      out.push(check(m));
    }
    out.push("Apply again to finish.");
    return out;
  }
  if (r.reason === "agentLost") {
    return [
      "Without the hub, the agent starts no new machine and stops after 2 min. A try not kept is taken back when its window ends.",
      <>Check the agent:{pods}</>,
      "Then read the machine it last reported with talosctl. When the agent reports again, apply again.",
    ];
  }
  if (r.reason === "notTaken") {
    return [
      "Check on the Attachment page that the agent is connected and in the manage mode, then apply again.",
    ];
  }
  if (bad?.state === "failed") {
    return [
      <>
        The agent cannot say what <span data-row>{name(bad)}</span> holds now.{" "}
        {machineWhy(bad.state, bad.reason, calledOffBy(r))}
      </>,
      check(bad),
      "If a try is still active, wait for its window, then apply its own configuration in no-reboot mode.",
    ];
  }
  if (r.reason === "intentChanged" && bad?.reason === "canceled") {
    return [
      <>
        <span data-row>{name(bad)}</span>:{" "}
        {machineWhy(bad.state, bad.reason, calledOffBy(r))}
      </>,
      "Confirmed machines keep that version. Apply the new one: it reaches them all.",
    ];
  }
  if (bad?.state === "rolledBack") {
    return [
      <>
        <span data-row>{name(bad)}</span>:{" "}
        {machineWhy(bad.state, bad.reason, calledOffBy(r))} Confirmed
        machines keep the new version, the others the configuration from before.
      </>,
      bad.reason === "canceled" ? (
        <>
          Read why the run was called off in the agent&apos;s log, both pods
          (add --previous for a pod that restarted):
          <ClusterCommand c={c} command={(ctx) => runLogCommand(ctx, r.id)} />
        </>
      ) : (
        <>Read why in the agent&apos;s Events:{events}</>
      ),
      bad.reason === "canceled"
        ? "Apply again once the agent reports to the hub."
        : "Fix the configuration and apply again; machines that match are passed over.",
    ];
  }
  if (bad?.state === "refused") {
    return [
      <>
        <span data-row>{name(bad)}</span>:{" "}
        {machineWhy(bad.state, bad.reason, calledOffBy(r))} Nothing was sent
        to it.
      </>,
      bad.reason === "fieldNotLive" ? (
        "Set that field with talosctl, or take it out of the configuration."
      ) : bad.reason === "intentInvalid" ? (
        <>
          {movedOf(bad)
            ? `Write it in a ${movedOf(bad)} document, as the row says,`
            : "Fix the path in the configuration"}{" "}
          and apply the new version. The agent&apos;s own record, in the
          cluster:{events}
        </>
      ) : bad.reason === "canceled" && !r.cancelRequested ? (
        <>
          Read why the run was called off in the agent&apos;s log, both pods
          (add --previous for a pod that restarted):
          <ClusterCommand c={c} command={(ctx) => runLogCommand(ctx, r.id)} />
        </>
      ) : (
        <>Read why in the agent&apos;s Events:{events}</>
      ),
    ];
  }
  const [said, next] = requestWhy(r.reason);
  return [said, next].filter(Boolean);
}

// ---------------------------------------------------------------- the list

const FILTERS: { key: string; label: string; states?: ApplyRequestState[] }[] =
  [
    { key: "", label: "All" },
    { key: "open", label: "Open", states: OPEN },
    { key: "done", label: "Done", states: ["done"] },
    { key: "failed", label: "Failed", states: ["failed"] },
    { key: "canceled", label: "Canceled", states: ["canceled"] },
  ];

/** The newest 100 requests the hub keeps, filtered by state on the server; a row opens its request. */
export function ApplyHistory({
  c,
  filter = "",
}: {
  c: Cluster;
  filter?: string;
}) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const now = useNow();
  const f = FILTERS.find((x) => x.key === filter) ?? FILTERS[0];
  const list = useApplyList(c.id, 100, f?.states);
  const items = list.data?.items;
  const seed = (r: ApplyRequest) =>
    client.setQueryData(getGetApplyRequestQueryKey(c.id, r.id), r);
  const open = (r: ApplyRequest) => {
    seed(r);
    navigate(`/clusters/${c.id}/intent/requests/${r.id}`);
  };
  return (
    <section className="panel" aria-labelledby="ah-h">
      <div className="ph">
        <h2 id="ah-h" tabIndex={-1}>
          Newest first
        </h2>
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
              onClick={() =>
                navigate(
                  `/clusters/${c.id}/intent/requests${x.key ? `?state=${x.key}` : ""}`,
                  { replace: true },
                )
              }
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
        <p className="note">
          {f?.key ? "None in this state." : "No apply request yet."}
        </p>
      ) : (
        <table className="t hist" aria-label="Apply requests, newest first">
          <thead>
            <tr>
              <th className="w-ver">Version</th>
              <th className="w-st">State</th>
              <th>Machines</th>
              <th className="opt w-by">Asked by</th>
              <th className="w-at">Asked, UTC</th>
              <th className="opt w-took">Took</th>
            </tr>
          </thead>
          <tbody>
            {items.map((r) => {
              const why =
                r.reason && r.reason !== "canceled"
                  ? requestWhy(r.reason)[0]
                  : "";
              const pr = progress(r.machines);
              const n = chosenOf(r.machines).length;
              return (
                <tr
                  key={r.id}
                  className={r.state === "failed" ? "click bad" : "click"}
                  onClick={(e) => {
                    // A click on the row's link navigates by itself.
                    if (!(
                      e.target instanceof Element && e.target.closest("a")
                    )) {
                      open(r);
                    }
                  }}
                >
                  <td>
                    <Link
                      to={`/clusters/${c.id}/intent/requests/${r.id}`}
                      onClick={() => seed(r)}
                      data-row
                    >
                      {r.intentVersion}
                    </Link>
                  </td>
                  <td>
                    <RequestBadge state={r.state} />
                  </td>
                  <td className="wrap">
                    <span data-row>{n ? tally(r.machines) : "none"}</span>
                    {why && <span className="wy">{why}</span>}
                    {n > 0 && (
                      <span
                        className={pr.bad ? "bar4 err" : "bar4"}
                        aria-hidden="true"
                      >
                        <i
                          style={{
                            width: `${Math.round((100 * pr.ended) / n)}%`,
                          }}
                        />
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

/**
 * The request at the address. Loading until it is known, so that the page is drawn once with it
 * and nothing moves when it arrives.
 */
export function useShownRequest(clusterId: string, rid: string | undefined) {
  const byId = useApplyRequest(clusterId, rid);
  return useMemo(() => {
    const missing = byId.error instanceof ApiError && byId.error.status === 404;
    return {
      r: byId.data,
      missing,
      error: byId.isError && !missing && !byId.data ? failure(byId.error) : "",
      loading: !byId.data && !byId.isError,
    };
  }, [byId.data, byId.error, byId.isError]);
}
