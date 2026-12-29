# 0261. The agent signs its own short certificate for Kubernetes, and mints a short key for the other machines

Date: 2026-12-29

Status: accepted, not built.

## Context

Reading a machine configuration needs `os:admin`, and on a control plane
that read holds the Kubernetes CA key. On Talos 1.15.0 three ways were
tried: the administrator's kubeconfig (`system:masters`, a year), a request
approved at every renewal, a certificate signed with the CA key.

## Decision

- Kubernetes, never by the administrator's kubeconfig: the agent signs a
  client certificate for itself only, for 15 minutes, with the issuing CA
  key of its machine's configuration. The key, in memory at every read of
  that configuration, never leaves the cluster and is stored nowhere. No
  other use is made of it. Subject `minosd-agent:<node name>`; group
  `minosd:observe`, and `minosd:manage` in the manage build only; never a
  `system:` group. Renewed at half its life and at a refusal, with a new
  client.
- The observe group lists nodes and kube-system's deployments and
  daemonsets. The manage group has today's manage rights, less those on the
  agent's own objects. The owner binds the groups with their own kubeconfig;
  the agent writes no RBAC object about itself. Deleting a binding takes its
  rights away; the certificate still authenticates until its end.
- Attach checks that a signed certificate authenticates, and that the
  observe group cannot read Secrets.
- Talos: one key, `os:admin`, ten minutes, in memory, through the machine's
  own apid for every machine; renewed at half its life and after a TLS
  refusal, connections dialled again.
- One package, the only caller of the mint and the signing, holds roles and
  lives as constants.
- The digest key of 0260 is HKDF-SHA256 of the cluster's secret.
- Keys stay in memory: no swap, no core dump, not dumpable; printed as a
  fixed word; in no log, error, link message or trace.

## Consequences

- An issue leaves no record in Kubernetes; every request is logged under the
  agent's name.
- Whoever takes over an agent's process holds the cluster, either mode. With
  SELinux permissive a root pod with `SYS_PTRACE` reads its memory, though
  not dumpable.
- apid refusing the minted key (a TLS 1.3 reset): no new key, and reads may
  fail until the renewal, about 4.5 minutes.
- Untried: a watch past its certificate's end; `rotate-ca` while the agent
  signs; an API server that does not take Talos's CA, which attach refuses.
