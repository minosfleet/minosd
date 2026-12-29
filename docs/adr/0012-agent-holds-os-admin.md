# 0012. The agent holds os:admin inside the cluster; its certificate never leaves the pod

Date: 2026-11-21

## Context

Showing configuration differences ([0009](0009-first-release-observes.md))
needs the machine configuration. Tried on Talos 1.13.12 and 1.14.5 and in
the source: only `os:admin` can read it and no secret-free view exists;
`os:reader` cannot see the kubelet, API server, labels, taints or
registries; the service-account certificate lives 6 hours; Talos has no
revocation.

## Decision

- The agent's Talos credential is `os:admin`, issued by the cluster through
  the stock feature; `os:impersonator` is never asked for.
- The agent reads the configuration inside the cluster and removes secrets
  there; only processed copies and read results leave.
- In the observe mode the agent's code has no write call.
- The tiers are the agent's mode, set by the owner in the cluster.
- The certificate never leaves the agent's pod.

## Consequences

- What the agent may do is held by its code, installed by the owner at a
  pinned version, not by Talos RBAC.
- A leaked copy is a compromise of the cluster: `os:admin` reads the CA keys
  and can mint a year-long `system:masters` certificate; only a CA rotation
  ends it. The agent never calls Kubeconfig.

Later: redaction alone does not remove every secret
([0015](0015-allow-list-and-digests.md)); the role comparison removed
([0051](0051-no-comparison-of-machines-of-a-role.md)); in the manage mode
the agent may take a signed newer image from the hub
([0096](0096-agent-update.md)).

Later: 2026-12-29, on Talos 1.15 the agent is a container Talos runs, with
no credential in Kubernetes ([0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)).
