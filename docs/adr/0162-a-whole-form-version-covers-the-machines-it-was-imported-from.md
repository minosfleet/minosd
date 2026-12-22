# 0162. A whole-form version covers the machines it was imported from

Date: 2026-12-15

## Context

The whole form renders a machine from the text and the layers that
reach it. A machine that joined after the import has no layer of its
own, so an apply to every machine would take away everything that
machine holds of its own (its addresses, hostname, disk settings), with
warnings, though its configuration was never read or shown.

## Decision

- A version of the whole form records the machines it covers
  (`machineIds`, read-only): the machines of the config import it was
  saved from. Every later version keeps the list; only another import
  replaces it.
- A whole-form request of every machine is stored as the covered
  machines that are in the cluster now, so a machine that joins during
  the run is not taken.
- A request that chooses a machine the version does not cover, or a
  version that covers none of the cluster's machines, gets 409
  `machineNotImported`.

## Consequences

- A new machine is left alone until the cluster is imported again
  (which replaces the text and every layer); the Apply dialog counts
  the machines it leaves.
- A machine's id comes from its cluster and address: a replacement
  that takes a covered machine's address is covered, and takes the old
  machine's layer. Where reads are allowed the preview shows it; where
  they are forbidden only the warnings do.
- Requests of the whole form always name their machines, so they need
  an agent that takes chosen machines, and a covered machine gone
  when the agent starts the run refuses it `chosenMachineGone`, before
  any machine changes.
- A whole-form request stored without a list (made before this
  change) is given to no agent.
- A whole intent saved before this list covers no machine: import the
  cluster again.

Later: one machine can be added from its read, in the whole form and in
settings ([0228](0228-a-machine-that-joined-is-added-to-the-settings.md)).
