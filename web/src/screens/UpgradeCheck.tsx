// The agent's check of the chosen version in the wizard's Checks step: it
// is asked when the step opens, for every machine, and shown in the rows of
// the same table, each finding under the check it belongs to.

import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";

import { createUpgradeCheck, getGetUpgradeCheckQueryOptions } from "../api/gen/minosd";
import type { UpgradeCheckRequest, UpgradeFinding, UpgradeKind } from "../api/gen/minosd.schemas";
import { failure } from "../lib/applyStart";
import { agentRowName, agentRows, findingWords, manifestName, manifestsCount, noCheckWords, type Row } from "../lib/upgradecheck";

/** What a person confirmed in the Checks step, for one version. */
export interface Confirmed {
  to: string;
  names: string[];
  leave: boolean;
}

export const NOTHING: Confirmed = { to: "", names: [], leave: false };

export interface AgentCheck {
  /** off: this agent answers none. */
  state: "off" | "running" | "ready" | "none";
  answer?: UpgradeCheckRequest;
  /** Why there is no answer. */
  why?: string;
  again(): void;
}

const POLL_MS = 1500;

/**
 * Asks for a check of version once while on, and follows it. It is kept
 * while the wizard is open, so that going back a step asks for no other;
 * again asks anew, and so does an answer that expired.
 */
export function useAgentCheck(clusterId: string, kind: UpgradeKind, version: string, on: boolean): AgentCheck {
  const wizard = useId();
  const [round, setRound] = useState(0);
  const [keys] = useState(() => new Map<string, string>());
  const asked = useQuery({
    queryKey: ["upgrade-check", wizard, clusterId, kind, version, round],
    queryFn: () => {
      // The same check asked again after a lost answer is not made twice.
      const choice = `${clusterId} ${kind} ${version} ${round}`;
      const key = keys.get(choice) ?? crypto.randomUUID();
      keys.set(choice, key);
      return createUpgradeCheck(clusterId, { kind, toVersion: version }, { headers: { "Idempotency-Key": key } });
    },
    enabled: on && version !== "",
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const id = asked.data?.id ?? "";
  const read = useQuery({
    ...getGetUpgradeCheckQueryOptions(clusterId, id),
    enabled: on && id !== "",
    retry: 2,
    refetchInterval: (q) => (q.state.data && q.state.data.state !== "pending" && q.state.data.state !== "checking" ? false : POLL_MS),
  });
  const again = () => setRound((r) => r + 1);
  if (!on) {
    return { state: "off", again };
  }
  if (asked.isError) {
    return { state: "none", why: `The check did not start: ${failure(asked.error)}.`, again };
  }
  const c = read.data;
  if (!c && read.isError) {
    return { state: "none", why: `The check was not read: ${failure(read.error)}.`, again };
  }
  switch (c?.state) {
    case "ready":
      return { state: "ready", answer: c, again };
    case "expired":
      return { state: "none", why: "The answer is an hour old. Run the checks again.", again };
    case "failed":
      return { state: "none", why: noCheckWords(c.failure), again };
    default:
      return { state: "running", again };
  }
}

/** The rows of a check that has no answer: running, or none. */
export function WaitingRows({ kind, check }: { kind: UpgradeKind; check: AgentCheck }) {
  return agentRows(kind).map((k) => (
    <tr key={k}>
      {check.state === "running" ? (
        <td className="res run">
          <span className="spin" aria-hidden="true" />
          CHECKING
        </td>
      ) : (
        <td className="res off">AGENT</td>
      )}
      <th scope="row">{agentRowName(k)}</th>
      <td className="wrap">{check.state === "running" ? "The agent is checking the cluster." : "The agent checks this before any machine changes."}</td>
    </tr>
  ));
}

function Finding({ f, minor, host, on, set }: { f: UpgradeFinding; minor: string; host(m: { machine: string; machineId?: string }): string; on: boolean; set(on: boolean): void }) {
  const w = findingWords(f, minor, host);
  return (
    <label>
      <input type="checkbox" checked={on} onChange={(e) => set(e.target.checked)} />
      <span>
        <span className="mono" data-row>
          {w.what}
        </span>
        <small>{w.why}</small>
      </span>
    </label>
  );
}

/** A check's rows, with a tick by name for each finding and one for the manifests. */
export function AnswerRows({ rows, more, version, host, confirmed, confirm }: { rows: Row[]; more: boolean; version: string; host(m: { machine: string; machineId?: string }): string; confirmed: Confirmed; confirm(c: Confirmed): void }) {
  const minor = /^v?(\d+\.\d+)/.exec(version)?.[1] ?? version;
  const tick = (name: string, on: boolean) => confirm({ ...confirmed, to: version, names: on ? [...confirmed.names.filter((n) => n !== name), name] : confirmed.names.filter((n) => n !== name) });
  return rows.map((r) => {
    const mayLeave = r.key === "bootstrapManifests" && (r.manifests.length > 0 || r.mark[0] !== "PASS") && r.mark[0] !== "NOT REACHED";
    return (
      <tr key={r.key}>
        <td className={`res ${r.mark[1]}`}>{r.mark[0]}</td>
        <th scope="row">{r.name}</th>
        <td className="wrap">
          {r.says}
          {r.findings.length > 0 && (
            <div className="fnd" role="group" aria-label={`${r.name} to confirm`}>
              {r.findings.map((f) => (
                <Finding key={f.name} f={f} minor={minor} host={host} on={confirmed.names.includes(f.name)} set={(on) => tick(f.name, on)} />
              ))}
            </div>
          )}
          {r.manifests.length > 0 && (
            <details className="fold">
              <summary>{manifestsCount(r.manifests, more)}</summary>
              <ul className="mfs">
                {r.manifests.map((m, i) => (
                  <li key={i} data-row>
                    <span className="dim">{m.action}</span> <span className="mono">{manifestName(m)}</span>
                  </li>
                ))}
              </ul>
            </details>
          )}
          {mayLeave && (
            <div className="fnd">
              <label>
                <input type="checkbox" checked={confirmed.leave} onChange={(e) => confirm({ ...confirmed, to: version, leave: e.target.checked })} />
                <span>
                  Leave bootstrap manifests as they are
                  <small>{confirmed.leave ? "The upgrade does not write them." : "The sync writes the manifests over the objects: a change made by hand is lost."}</small>
                </span>
              </label>
            </div>
          )}
        </td>
      </tr>
    );
  });
}
