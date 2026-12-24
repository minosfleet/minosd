# 0196. An upgrade asked for by a description waits for a person

Date: 2026-12-18

## Context

A description pushed from Git may raise the Talos or Kubernetes
version. The push was saved and `plan` said "an upgrade", but nothing
said that no upgrade would start, nor where to start one. An upgrade
drains and reboots machines; a commit alone should not do that.

## Decision

- A push starts no upgrade. The hub keeps no upgrade request for it.
- When a saved description names a version newer than a machine runs,
  the bell rings (`upgradeWaits`), once per description version.
- The description's card says "waits for a person" beside that version
  and, to operators, links to the upgrade wizard at its version step
  with that version picked.
- `describe plan` and `describe push` say the upgrade waits, and where
  it is started.

## Consequences

- Upgrades keep one way to start, with its checks and confirmation.
- A CI that wants unattended upgrades calls `createUpgradeRequest`
  itself; the hub does not chain it to a push.
- The bell's kind is a new value of an open enumeration.

Later: 2026-12-24, the bell names the upgrade and rings once for its versions, not
once per description version; the list of clusters, the alerts and the Upgrades page
name it too ([0248](0248-out-of-sync-is-said-where-people-look.md)).
