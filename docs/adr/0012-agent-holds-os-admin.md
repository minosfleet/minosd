# 0012. The agent holds os:admin inside the cluster; its certificate never leaves the pod

Date: 2026-11-21

## Context

The first release must show configuration differences
([ADR-0009](0009-first-release-observes.md)). On local Talos clusters in
Docker (v1.13.12 and v1.14.5), and in the Talos source:
- only `os:admin` can read the machine configuration, and no secret-free
  view of it exists;
- `os:reader` cannot see the kubelet, the API server, node labels and
  taints, links or registries;
- the Talos certificate of a Kubernetes service account lives 6 hours and
  is renewed when about 1 hour is left; both figures are fixed in the code;
- Talos has no revocation: a copy of the certificate works from anywhere
  that reaches the node until it expires, also after detach. Only a CA
  rotation ends it earlier.

## Decision

- **The agent's Talos credential is `os:admin`**, issued by the cluster
  through the stock feature.
- **The agent reads the full configuration inside the cluster and removes
  secrets there.** Only the processed copy and read results leave the
  cluster.
- **In the observe mode the agent's code has no write call at all.**
- **The two tiers are the agent's mode**, which the owner sets in the
  cluster, not two Talos roles. minosd cannot change the agent's image or
  its mode.
- **The certificate never leaves the agent's pod**; only results do.
- `os:impersonator` is never requested: in the code it is admin by another
  name.

## Consequences

- The cluster grants admin to the agent. What the agent may do is held by
  its code, which the owner installs at a pinned version, not by Talos
  RBAC.
- A leaked copy of the certificate is an admin credential for up to six
  hours; the documentation is to say so.
- Decided, not built yet: the agent, with a test that no outbound message
  of the agent carries key material or the certificate, and a test that
  the observe mode makes no write call to Talos or Kubernetes.

Later: the Talos machinery's redaction alone was found not to remove every
secret. An allow-list for what the agent sends is decided in [ADR-0015](0015-allow-list-and-digests.md).

Later (2026-11-24): the differences between machines of a role were
removed ([ADR-0051](0051-no-comparison-of-machines-of-a-role.md)). The agent keeps `os:admin`: it reads the whole
configuration for the versions and the changes over time.

Later (2026-11-25): "a leaked copy works for up to six hours" bounds the
certificate, not what it can do. `os:admin` reads the cluster's CA keys in
the machine configuration and can ask Talos's Kubeconfig call for a
Kubernetes client certificate in `system:masters`, a year by default, not
revocable. The documentation now treats a leaked copy as a compromise of
the cluster that a CA rotation ends. The agent reads only the cluster
members, the machine status and the machine configuration, and never calls
Kubeconfig.

Later (2026-12-03, [ADR-0096](0096-agent-update.md)): "minosd cannot change
the agent's image" holds in the observe mode. In the manage mode the hub can
ask the agent to change its own image to the hub's manage image, and the
agent takes only an image whose signature it checks itself: this project's
release of the manage agent, of a higher version than its own. The mode
stays the owner's.
