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
- **Left out, and said:** a setting the hub holds only as a digest or
  withheld (also a map key held as a digest), and the kubelet's image
  (`machine.kubelet.image`: upgrades own it, and an intent that names it
  would differ after each upgrade). Only the settings reach the hub, the
  fields the manage mode may change: the rest of a machine's configuration
  (its type, its installation, the cluster's network) is neither proposed
  nor listed. Each part is checked as a save checks a text; a part a save
  would refuse is left out with its refused parts, and one whose values
  cannot be written as one text is left out as not written.
- **At most 100 layers**, the bound of an intent: past it the layers of the
  machines last by id are not proposed, and counted.
- **Every machine or none.** A cluster whose last report did not read every
  machine's settings, did not read the member list whole, held more
  settings than the hub keeps, or names other machines than the cluster's
  gets 409 with the reason, and so does a cluster that has an intent: the
  import makes the first version. The reason is a closed word in the
  problem (`conflict`, open to new values), beside the detail.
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
  (`notReported`) until the agent reports again.
- The stored settings document grows with the machine of each value: it is
  bounded by 4096 settings, 32,768 machine positions and 1 MiB of values
  in clear, past which the import says `tooMany` and the hub keeps none of
  the facts; the worst report inside the bounds is measured by a test.
- The console reads the proposal afresh at each opening of the page and
  keeps the one it read: once shown the page stays, whatever later reads
  do. After a save that fails part way it says how many parts were saved,
  which part failed and the hub's words; it offers to save again only when
  the hub did not answer or failed itself, and saving again sends the same
  requests with the same idempotency keys, so the parts saved before are
  answered as they were. A 409 before the page saved anything is no
  proposal. The save button names the versions it will take, after the
  newest the cluster ever had; when the versions cannot be read it names
  none ("Save 2 parts").
- Not done: the parts are not run through Talos's validation per line
  (`validateIntentText`), only the checks of a save; the texts of all
  layers together (1 MiB per cluster) are not bounded by the proposal, so
  a save may be refused there; a role whose machines all share a value but
  one gets a layer per machine, not a role layer with one exception.
