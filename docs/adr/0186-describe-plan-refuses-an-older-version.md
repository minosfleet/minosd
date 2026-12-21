# 0186. describe plan refuses an older version

Date: 2026-12-18

## Context

A cluster description in Git names the Talos and Kubernetes versions.
After an upgrade done in the hub or with `talosctl`, a file nobody
updated still names the old ones. Applied, it puts the old images back
(ADR 0185 shows it afterwards). It should fail before it is applied.

## Decision

- `versions.allowDowngrade` (default false) says that an older version
  is meant.
- `minosctl describe plan -f FILE --cluster-id ID` reads the cluster
  through the API. It compares each version with the newest the
  machines report, or with the hub's last finished upgrade when that is
  newer (`observed.behind`). It says "as the cluster runs", "an upgrade"
  or "older". Older exits 1 unless `allowDowngrade` is true.
- It sends nothing of the description and starts nothing. An upgrade
  is started from the console or the API.

## Consequences

- CI can run `plan` on every change to the file, with a viewer's token.
- The hub does not move a cluster back. With `allowDowngrade` the plan
  names `talosctl` for it.
- Starting the upgrade from the file waits for the description as an
  API resource.

Later: 2026-12-22: a version equal to the newest while a machine still
runs an older one is "an upgrade", from the oldest version, and no
longer "as the cluster runs".
