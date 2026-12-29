# 0261. The agent signs its own short certificate for Kubernetes, and mints a short key for the other machines

Date: 2026-12-29

Status: accepted, not built.

## Context

Reading a machine configuration needs `os:admin`, and on a control plane
that read holds the Kubernetes CA key. On Talos 1.15.0 three ways to
Kubernetes were tried: the administrator's kubeconfig from Talos
(`system:masters`, a year by default), a request the owner approves at every
renewal, and a certificate signed with the CA key.

## Decision

- Kubernetes: the agent signs its own client certificate for 15 minutes with
  the issuing CA key of its machine's configuration, read for the signing
  and dropped. Subject `minosd-agent:<node name>`; group `minosd:observe`,
  and `minosd:manage` in the manage build only; never a `system:` group.
  Renewed at half its life and at a refusal, each time with a new client.
- The observe group lists nodes and kube-system's deployments and
  daemonsets. The manage group has today's manage rights, less those on the
  agent's Deployment and namespace. The owner binds the groups with their
  own kubeconfig; the agent writes no RBAC object about itself. Deleting a
  binding revokes it.
- Attach checks that a signed certificate authenticates, and that the
  observe group cannot read Secrets.
- Talos: one key, `os:admin`, ten minutes, in memory, through the machine's
  own apid for every machine; renewed at half its life, minted once more
  after a TLS refusal, connections dialled again after each renewal.
- Roles and lives are constants of one package, the only caller of the mint
  and the signing. The administrator's kubeconfig is never asked for.
- The digest key is derived with HKDF-SHA256 from the cluster's secret, and
  stored nowhere.
- Keys stay in memory: no swap, no core dump, not dumpable; printed as a
  fixed word; in no log, error, link message or trace.

## Consequences

- The product uses the Kubernetes CA key, and an issue leaves no record in
  Kubernetes; every request is logged under the agent's name.
- Whoever takes over an agent's process holds the cluster, in either mode.
- Untried: a watch past its certificate's end; `rotate-ca` while the agent
  signs; an API server that does not take Talos's CA, which attach refuses.
