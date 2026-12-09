# 0125. The manage mode applies every patch Talos accepts; what is not proven live goes with named warnings the request acknowledges

Date: 2026-12-09

Status: accepted. Amends the apply allow-list of the manage mode.

## Context

An apply changed only a short list of fields that Talos changes on a
running machine. A patch outside it passed the hub's validation and was
refused only after Apply. Many refused changes are safe with a warning.

## Decision

- Every changed path of a patch is classified by the agent's table, per
  Talos line: refused, or applied with zero or more words of a closed
  list: `mayCutNetwork`, `renamesNode`, `restartsKubelet`,
  `restartsContainerd`, `restartsControlPlanePods`, `nextBoot`,
  `nextUpgrade`, `nextEtcdStart`, `notUndone`, `mayBlockImages`,
  `createdOnlyIfMissing`, `noEffect`, `notTriedByMinosd`. A document kind
  or field the table does not know is `notTriedByMinosd`.
- Still refused: secrets and the cluster's identity (CAs, tokens,
  `machine.type`, service-account and encryption keys, the agent's own
  Talos API access, SideroLink and discovery identity), arguments Talos
  sets itself (etcd's too), arguments that would lock the owner or the agent out, and
  on Talos 1.13 the fields it changes only at boot.
- The intent's read and the validation answer say the warnings per Talos
  line and per path. An apply request must carry `acknowledgedWarnings`
  equal to the warnings of the version on its machines' lines; otherwise
  the hub answers 409 and names them. The agent checks again on its own
  and refuses a machine with `warningNotAcknowledged`.
- After a try the agent dials the machine's Talos API and kubelet again
  on fresh connections; a port that answered before and not after fails
  the gate `newConnectionRefused`, and Talos rolls the try back.
- An apply never reboots; a change that waits for a boot says so.

## Consequences

- The code a machine runs (images, static pods, manifests, files,
  extension services, the installer) is applied like any other path. The
  manage mode makes the hub the cluster's management point, with the
  reach of cluster-admin; access to the hub is given accordingly. Taking
  the mode back, or losing the hub, leaves the cluster whole.

- A firewall rule against other traffic passes the gates.
- An agent older than this release refuses the new paths as before.
- `notUndone` changes (kernel modules, volumes, udev) stay after a
  revert; remove them with `talosctl`.
