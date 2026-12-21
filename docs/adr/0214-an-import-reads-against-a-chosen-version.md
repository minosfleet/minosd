# 0214. An import reads against a chosen Talos version

Date: 2026-12-21

## Context

An import in the settings form proposes the machines' differences from
Talos's defaults of one version. The agent takes the version the
cluster's configuration is closest to (the fewest lines of settings). A
cluster keeps the defaults of the version it was created on, also after
upgrades, so the closest is usually right. But an owner may want another
one, for example the version the cluster was really created on. The
agent could already read against a named version; nothing asked it to.

## Decision

- A config import may name the version (`contract`, a Talos line this
  hub makes defaults for; another line is refused with 422). The hub
  keeps it with the import, shows it, and offers it to the agent, which
  reads every machine's settings against that version's defaults.
- The hub keeps a machine's settings only when they are of the version
  asked for. Settings of another version (a peer that answers with
  another) are dropped as `unknownContract`, and the settings form is
  not proposed.
- The proposal in the settings form lists each version the agent
  measured, with its lines of settings and whether the settings would
  carry a secret (that version cannot be read against).

## Consequences

- One column more in the config imports table (`contract`, '' for the
  agent's choice), in both stores.
- A wrong choice changes no machine: it only writes more of Talos's
  defaults down as the owner's settings.
