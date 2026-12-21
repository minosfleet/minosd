# 0185. A cluster that went back says so

Date: 2026-12-18

## Context

`talosctl upgrade-k8s`, and the hub's Kubernetes upgrade, move the
image fields of each machine's configuration. An apply of an older
file afterwards, by hand or from Git, puts the old control-plane images
back. Talos's own documentation warns of it. Nothing tells the owner: the
cluster stays healthy, and it is simply older than they upgraded it to.

## Decision

- The newest upgrade request of each kind that ended done over every
  machine is the hub's last word on that kind.
- A cluster read, alone or in the list, carries `observed.behind`: the
  kinds in which a version the cluster reports is older than that
  request's. For Kubernetes these are the API servers' and kubelets'
  image tags the hub already reads; for Talos, the machines' versions.
  Each entry names the request, when it ended and who asked for it.
- It is computed at each read and stored nowhere. Only a view observed
  after the request ended counts.
- The console shows it as "went back", with the likely cause and where
  to fix it. Nothing is refused or changed because of it.

## Consequences

- A stale apply is visible on the next report, in the fleet's list and
  on the cluster's page.
- A machine that joined on an older version is shown too: it also runs
  older than the upgrade left the cluster.
- Controller-manager and scheduler images are not named; they move with
  the API server.
- A bell event for it, and refusing an older version in a cluster
  description, are later changes.

Later: 2026-12-18, the bell rings once when a kind first goes back from
an upgrade, in the report that shows it (`wentBack`, naming the
request); not again while it stays back.

Later: 2026-12-22: a machine's Talos version counts only when the machine
was read after the request ended. One that does not answer keeps the
version it was last seen with, and an old sighting is no word of a return.
