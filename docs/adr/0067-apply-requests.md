# 0067. Apply requests: the owner asks through the API, the agent in the manage mode takes them over its link

Date: 2026-11-26

Status: accepted. Builds on [ADR-0059](0059-intent-over-the-link.md) and
[ADR-0066](0066-agent-apply-engine.md); refines
[ADR-0033](0033-agent-link-protocol.md).

## Context

[ADR-0066](0066-agent-apply-engine.md) built the apply engine into the
manage image and left open how a rollout is asked for. The paradigm wants
every capability as an API resource a Terraform provider could manage,
long work as a resource with a state, and the cluster deciding what minosd
may do. The agent holds one credential towards the hub, its link
certificate, and dials out; the hub reaches no cluster.

## Decision

- **Two switches.** A cluster's setting `apply` in the API, `report` (the
  default) or `onRequest`, written by an operator of the cluster with the
  cluster's replace; absent in a create or a replace is `report`, so a
  client that does not know the field switches requests off, never on.
  And the agent's mode, which the owner sets in the cluster (ADR-0066) and
  the agent says in every `Hello` (a new field; an agent that says none
  observes). The hub records the mode with the session and shows it as the
  cluster's `attachment.mode`. It cannot set it.
- **An apply request is a resource** under the cluster:
  `/clusters/{clusterId}/apply-requests`, created with the intent version
  to apply (and an `Idempotency-Key`), read, listed, and canceled with
  `POST .../{id}/cancel`. Its state is `pending`, `sent`, `running`,
  `done`, `failed` or `canceled`, with a reason from a closed list; its
  machines carry the engine's closed states and reasons and the agent's
  times; it names who asked and who canceled. No read carries a
  configuration or a text of Talos.
- **Refused with 409 and the rule** (`conflict`): the setting is `report`;
  the agent observes or never said its mode; the version is not the
  cluster's current one; this hub refuses the stored intent; another
  request of the cluster is not finished. A cancel of a request that ended
  otherwise than canceled is refused too.
- **Over the link**: two new unary calls of the agent. `ApplyPoll` returns
  the cluster's request only when the mode said in the session's `Hello`
  is manage, the setting is `onRequest`, and the request names the intent
  the hub holds and serves now (otherwise it fails `intentChanged` or
  `intentRefused`); it is then `sent`, and offered again until the agent
  answers. `ApplyProgress` reports the machines while the run goes and its
  end; it is held whole to the closed lists. Its answer says `stop` when
  the request was canceled or has ended at the hub. A `Session` says
  `apply_requests` when the hub takes the calls.
- **The agent** (manage build, `--mode=manage`) asks every 30 seconds
  while it runs nothing. On an offer it reads the intent again and runs the
  engine only when the version and digest are the offer's, otherwise it
  reports the request refused. The run has its own goroutine under the
  Lease's term; the agent reports each change of a machine at once and at
  least every 15 seconds. `stop`, the loss of the Lease and the end of the
  process end the run's context; the agent reports the end once, within
  five seconds, while its session holds.
- **Lost requests.** A request not taken within ten minutes fails
  `notTaken`; one sent or running that the hub has not heard of for ten
  minutes fails `agentLost`. Reads show it at once; the next write of the
  cluster's requests, of the link or the hub's sweep (every minute) records
  it. A later report is kept for its machines and answered `stop`.
- **Audit and events.** Create and cancel are audited as every call; the
  end of a request is an entry of the hub (`endApplyRequest`, actor
  `system`) in the transaction that ends it. Each change is a
  `applyRequest` event of the stream.
- **Report cancels.** Setting `report` cancels the cluster's open requests
  (a running one is asked to stop). An agent that says observe in a
  `Hello` fails them (`agentObserves`).

## Consequences

- The link has, for the first time, replies that ask the agent to do
  something. They reach only an agent that said the manage mode, which the
  owner set on its Deployment; the observe build has no engine and never
  asks. The protocol model is unchanged: the calls are requests of a
  session, and what they write are rows of the API.
- What a hub restart, a link drop or a Lease handover leaves is the
  engine's own safety in the cluster: a machine under a try that is not
  confirmed returns to its configuration from before when its window ends.
  The hub's record shows `agentLost` when it heard nothing for ten
  minutes, also when the run ended well in the cluster; the machines show
  what the agent last reported.
- A new request can be made after a request failed `agentLost` while the
  run it stood for may still go on in the cluster; the agent takes the new
  one only after its run ended, and its engine refuses a second rollout.
- A request waits up to 30 seconds before the agent takes it, and a
  machine's step is shown within the next report.
- The in-memory server of the tests has no agent: it does not fail
  requests that wait.

Later: 2026-11-26, after two reviews, before the merge. A run stops when
the hub cannot follow it: a final answer of the hub for the agent's
certificate calls it off; without a report the hub took, no new machine
begins, and after two minutes the run is called off; a refused report
carries `stop`, and an end refused three times is dropped. When a term
ends the agent waits at most five seconds for the run, so that its goodbye
and the release of its Lease come first. A cancel of a `sent` request is
like one of a running request. Nothing final changes, except the machines
of a request the hub ended without the agent (`agentLost`), until the
agent's own report of the end. A request is offered in one session only;
asked for from another while it is `sent`, it fails. The intent replaced,
deleted or refused while the run goes is answered `stop`. Deleting a
cluster with an unfinished request is refused (409). The newest 100
requests of a cluster are kept, and the link reads only the open ones. A
request shown lost at a read ends at the moment its bound ran out. After the reads of that round: a canceled
request's bound runs from the cancel and no report moves it; a sent
request canceled ends when the agent asks again in its session; the next
machine begins only after the hub took the report of the one before; the
engine reads back a kept confirmation also when the rollout is called off.

Later: 2026-11-27, [ADR-0074](0074-apply-to-chosen-machines.md): a request may be
limited to chosen machines, given in a reply of its own only to an agent
that says in its Hello that it takes one.

Later: 2026-11-29, [ADR-0080](0080-apply-log-per-machine.md): each machine of a
request carries the agent's log of its steps, which the hub holds to its
closed lists and to the intent's paths.

Later: 2026-11-29, [ADR-0085](0085-rollout-speed.md): a change of node labels and annotations only waits for the Node instead of the settling time; workers may go in batches after the first, control planes always alone.
