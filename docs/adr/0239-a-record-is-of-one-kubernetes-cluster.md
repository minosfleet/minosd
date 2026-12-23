# 0239. A record is of one Kubernetes cluster

Date: 2026-12-23

## Context

A detached cluster can be attached to its own record again. Nothing told the
hub whether the agent that came was in the same cluster. With a wrong
context, or after the cluster was made anew, another cluster took over the
record's settings, history and access, and an apply could have been asked
for it. The binding of the agent that was there ended without a word.

Other hubs either refuse an identity that differs (Azure Arc, Karmada) or
take what comes (Rancher).

## Decision

- An agent names its cluster by the SHA-256 of the CA certificates Kubernetes
  puts into every pod, as a set. One certificate in common is the same
  cluster. It needs no right and is no secret.
- It says so when it enrols and at every session, and asks for a session when
  the certificates in its pod are replaced. The hub keeps the last word with
  the record, so an owner who rotates the CA keeps the record.
- An enrolment from another cluster is refused (`otherCluster`). The join
  token is not spent, the agent that was there keeps its binding, and the
  refused agent stops and says why in its log.
- `minosctl attach --wizard` reads the same certificate with the owner's
  kubeconfig and stops before it changes anything, also when it cannot read it.
  The other ways to attach have no such check: the agent is put in, and refused.
- An agent that does not say its cluster is taken as before.

The UID of the namespace `kube-system` never changes, but an agent has no
right to read it: that would be one more right in every attached cluster.

## Consequences

- It guards against a mistake, not against a holder of a join token who lies.
- A cluster whose CA was replaced while it was detached is taken for another
  one, and needs a record of its own. One made again with the same CA is taken
  for the same.
- A record whose agent never said its cluster is held from the first agent
  that says it.
