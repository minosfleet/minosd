# 0060. A quiet agent's cluster is stale after two minutes and disconnected after three; what it reported is shown as last known

Date: 2026-11-25

## Context

A cluster whose agent was removed by hand showed connected for five minutes
([0041](0041-disconnected-from-the-last-report.md)), then kept green health
and "ready" machines with nothing saying the values were minutes old. The
values are right to keep, being what the agent last said, with its time;
replacing them with `unknown` would lose what was known. Missing were a
state between connected and disconnected, a shorter wait, and a way to show
a value is not current.

## Decision

- A new attachment state, `stale`: the last report is older than
  `--agent-stale` (two minutes by default) and younger than
  `--agent-silence`, now three minutes. Both are computed at read; nothing
  is stored when time alone changes the state.
- The hub refuses `--agent-stale` below 20 seconds or not below
  `--agent-silence`.
- Each API process looks every tenth of `--agent-stale` (at most ten
  seconds) for changed states and publishes `updated` events.
- Health, readiness, stages and versions keep their last values with
  `lastSeenAt`; `stale` is an added value of an open enum
  ([0048](0048-open-response-enums.md)).
- The console shows those values in colour only while `connected`;
  otherwise grey, marked "last known" with their age. The cluster list has a
  filter for stale or disconnected clusters; the overview counts only
  current health.

## Consequences

- A gone agent shows stale within two minutes, disconnected within three.
- A rolling agent may show `stale` briefly; agents backing off after a hub
  outage show disconnected until they report.
- Lengthening the agents' period means lengthening both settings.
