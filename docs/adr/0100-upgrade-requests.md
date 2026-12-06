# 0100. Upgrade requests: the hub's side

Date: 2026-12-03

Status: accepted. Builds on [ADR-0067](0067-apply-requests.md) and
[ADR-0096](0096-agent-update.md).

## Context

An owner upgrades Talos on a cluster's machines with `talosctl upgrade`,
machine by machine, watching etcd and the nodes between them. minosd is to
do the same for a cluster in the manage mode: the agent, in the cluster,
installs the version on each machine, drains it, reboots it and checks it,
one at a time, on the owner's request through the API.

The agent's side (its upgrade steps, its rights to drain a node, the
signature of the installer) is critical code and comes in its own changes.
The request itself, what a client sends and reads, can be fixed first, so
that the console and `minosctl` are built on the contract while the agent
is.

## Decision

- **A resource beside apply requests and agent updates:**
  `POST/GET /clusters/{clusterId}/upgrade-requests`, `GET .../{id}`,
  `POST .../{id}/cancel` and `POST .../{id}/resume`. A request names the
  kind (`talos` only, an open enum), `toVersion` (`v` and three numbers;
  a pre-release only with `allowPreRelease`), the machines or all,
  `workersAtOnce` as an apply request takes it, `drain` (on by default)
  with `drainTimeoutSeconds` (600, from 60 to 3600),
  `pauseAfterFirstWorker` and `allowTwoControlPlanes`. A version that is
  not one, or machines that are not the cluster's, get 422 with the rule.
- **States** `pending`, `sent`, `running`, `paused`, `done`, `failed`,
  `canceled`, reasons and per-machine states from closed, open enums; per
  machine the address, its role, its state, a reason word and the version
  it ran. No text of Talos.
- **One request of a cluster at a time, with apply requests and agent
  updates.** A create is refused (409) when the cluster's setting `apply`
  is `report`, its agent observes, its agent has not said in its session
  that it runs upgrade requests (`agentCannotUpgrade`, a field of the
  cluster that the agent's Hello will set), or another upgrade request, an apply
  request or an agent update of the cluster is open; an apply request and
  an agent update are refused while an upgrade request is open
  (`upgradeOpen`), and a cluster is not deleted while one is.
- **Cancel** ends a request no agent took at once (`canceled`); one an
  agent has is marked `cancelRequested`. **Resume** takes a `paused`
  request back to `running`; anything else gets 409 `notPaused`. The
  setting `apply` going to `report` cancels the open requests, as it does
  apply requests; an agent that says it observes fails them
  (`agentObserves`).
- **Operators of the cluster** make, cancel and resume; its viewers read.
  Every call is audited; the end of a request is an entry of the hub
  (`endUpgradeRequest`). Every change is an `upgradeRequest` event. The
  newest 100 of a cluster are kept; a request is never deleted otherwise.
- **The store** keeps them in `upgrade_requests`, marked `minosd-owned`:
  job history, versions and words of closed lists, nothing of a cluster's
  configuration and no secret.

## Consequences

- No agent of this release says that it runs upgrade requests, and
  nothing offers one over the agent link, so the hub refuses every create
  with `agentCannotUpgrade`. A request that nothing would run never holds
  the cluster's one place for apply requests, agent updates and the
  cluster's removal.
- Required of the agent's side, when it is built:
  - the agent's flag (`agent_upgrades`) is written at every Hello, false
    when the agent does not say it, so an agent rolled back to an image
    that does not run upgrades stops new requests at its next session; what
    becomes of open requests then is decided with it;
  - a pending request older than a bound ends before the first offer to
    an agent, with a reason word of its own (such as `notTaken`, which
    needs a migration of the reason's CHECK);
  - a request the agent took and stops speaking of ends `agentLost`, as an
    apply request does;
  - whether `drain: false` or `allowTwoControlPlanes: true` needs more
    than the operator role is decided then.
- The hub checks the form of the version only. Whether Talos supports the
  step from each machine's version, and the installer's signature, are the
  agent's checks when it runs the request (`pathRefused`,
  `signatureRefused`).
- A Terraform provider models a request as a resource whose destroy is a
  cancel, as for apply requests.

Later: 2026-12-04, the hub's side of the agent link. The Hello's
`upgrade_requests` sets `agent_upgrades` at every Hello, false when not
said, and a false one ends the open request `notTaken` (pending) or
`agentLost` (given). The hub offers a request in the reply of the agent's
poll, only to a manage agent that said it, only while no apply request or
agent update is open, and to one session only; the agent reports each
machine with `UpgradeProgress` (states and reasons of the closed lists,
the version it ran, times, the installer's digest, shown as
`installedDigest`; a machine that ran the version already is
`alreadyAt`, and a run is `done` only when every machine of the request is
named done or `alreadyAt`), and a resume reaches a paused agent in the
poll's reply. The agent changes no machine until a report of the request
was taken without stop. The agent's word is bound to the session that
said it, and no apply request or agent update is given while an upgrade
request is open. A request pending for thirty minutes ends `notTaken` (a new reason,
with a migration of the CHECK) before any offer; one the agent says
nothing of for ten minutes ends `agentLost`. No agent of this release says
`upgrade_requests` yet, so creates are still refused with
`agentCannotUpgrade`. Whether `drain: false` or `allowTwoControlPlanes:
true` needs more than the operator role is still open: decided with the
agent's engine.

Later: 2026-12-04, the manage agent of this release says `upgrade_requests` and runs upgrade requests ([ADR-0107](0107-upgrade-wiring.md)); the hub refuses a create with `agentCannotUpgrade` only until the agent has said it.

Later: 2026-12-06, a second kind, `kubernetes`, with its own conflict and rules ([ADR-0111](0111-kubernetes-upgrade-requests.md)).
