# 0100. Upgrade requests: the hub's side

Date: 2026-12-03

## Context

An owner upgrades Talos machine by machine with `talosctl upgrade`, watching
etcd and the nodes between. minosd is to do the same for a manage cluster:
the agent installs, drains, reboots and checks each machine on the owner's
request. The agent's side is critical and comes separately; the request's
contract can be fixed first.

## Decision

- `POST/GET /clusters/{clusterId}/upgrade-requests`, `GET .../{id}`,
  `POST .../{id}/cancel` and `.../resume`. A request names the kind
  (`talos`, an open enum), `toVersion` (a pre-release only with
  `allowPreRelease`), the machines or all, `workersAtOnce`, `drain` (on by
  default) with its timeout, `pauseAfterFirstWorker` and
  `allowTwoControlPlanes`.
- States `pending`, `sent`, `running`, `paused`, `done`, `failed`,
  `canceled`; per machine its address, role, state, reason word and version.
  No text of Talos.
- One request of a cluster at a time across apply requests, agent updates
  and upgrade requests (409 `upgradeOpen`). A create is refused when the
  setting is `report`, the agent observes or has not said it runs upgrades
  (`agentCannotUpgrade`).
- Cancel ends an untaken request at once, else marks `cancelRequested`;
  resume takes `paused` back to `running`.
- Operators make, cancel and resume; viewers read. Every call and end is
  audited and evented; the newest 100 per cluster are kept, minosd-owned.

## Consequences

- The hub checks only the version's form; the upgrade path and the
  installer's signature are the agent's checks.
- A Terraform provider models a request as a resource whose destroy is a
  cancel.

Later: 2026-12-04, the hub's side of the link: the Hello's
`upgrade_requests` sets the agent's word at every session; the hub offers a
request in the poll's reply to one manage session; the agent reports each
machine with `UpgradeProgress` and changes nothing until a report was taken.
A request pending 30 minutes ends `notTaken`; one the agent is silent on for
ten minutes ends `agentLost`.

Later: 2026-12-04, [0107](0107-upgrade-wiring.md): the manage agent runs
upgrade requests.

Later: 2026-12-06, [0111](0111-kubernetes-upgrade-requests.md): a second
kind, `kubernetes`.
