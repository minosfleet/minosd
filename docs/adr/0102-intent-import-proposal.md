# 0102. The intent's first version is proposed from what the hub already holds of the cluster

Date: 2026-12-04

Status: accepted. Builds on [ADR-0084](0084-cluster-settings.md),
[ADR-0057](0057-cluster-intent.md) and [ADR-0101](0101-owner-text.md).

## Context

An owner who attaches a running cluster starts with an empty intent and
writes every field again by hand. The hub already holds, from the agent's
reports, which fields of the manage mode's lists each machine has set: the
value in clear where it is safe by type, and a keyed digest otherwise.
Reading more of the configuration out of the cluster for an import (the
values behind the digests) would be a new outflow of configuration values,
which the agent does not send today.

## Decision

- **A read, not a write.** `GET /clusters/{clusterId}/intent/import-proposal`
  answers a proposal and stores nothing. The owner saves the parts they
  keep with the existing `createClusterIntent` and `createIntentLayer`, so
  every rule of a save applies.
- **From the last report only.** The proposal is made from the agent's last
  report of the cluster's settings. The hub keeps, beside the settings view,
  which machine has which value (the view itself names at most 16 machines
  per value); nothing new leaves the cluster.
- **The split.** A value in clear equal on every machine goes to the
  intent's text; equal on every machine of a role but not on all, to a
  layer of that role; any other value in clear, to a layer of its machine.
  Together the parts give each machine its own values and no value of
  another machine; a test holds this with the agent's own merge of parts.
- **Left out, and said:** a field the hub holds only as a digest or
  withheld (also a map key held as a digest), images (upgrades own them; an
  intent that names them would differ after each upgrade), the installer
  (`machine.install`) and the machine's type. Each part is checked as a save
  checks a text; a part a save would refuse is left out with its refused
  parts.
- **Every machine or none.** A cluster whose last report did not read every
  machine's settings, did not read the member list whole, held more
  settings than the hub keeps, or names other machines than the cluster's
  gets 409 with the reason, and so does a cluster that has an intent: the
  import makes the first version.
- **Who reads it.** The answer holds the cluster's values in clear as an
  intent's text does: operators and admins of the cluster read it.

## Consequences

- The proposal holds only the fields the manage mode may change, and of
  them only values safe by type: free text (extra arguments, files,
  environments), lists and host names stay with the owner.
- The console's page saves the base first, then each ticked layer: each
  save is one version, and a failure part way leaves the parts saved before
  it (the page says how many).
- A value that differs on one machine of a role puts that value in a layer
  of every machine of the role, not a role layer with one exception.
- A hub that has not received a report since this release answers 409
  until the agent reports again (within minutes).
