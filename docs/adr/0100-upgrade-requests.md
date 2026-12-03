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
  is `report`, its agent observes, or another upgrade request, an apply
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

- No agent takes an upgrade request yet, and nothing offers one over the
  agent link: a request stays `pending`, with no machines, until it is
  canceled, and holds the cluster's one place meanwhile. Nothing ends a
  pending request by time, since there is no agent to wait for; when the
  agent's side is built, a request it does not take will fail as an apply
  request does.
- The hub checks the form of the version only. Whether Talos supports the
  step from each machine's version, and the installer's signature, are the
  agent's checks when it runs the request (`pathRefused`,
  `signatureRefused`).
- A Terraform provider models a request as a resource whose destroy is a
  cancel, as for apply requests.
