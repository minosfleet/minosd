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

- A new machine is left alone until it is imported; the console says
  so per machine.
- Requests of the whole form always name their machines, so they need
  an agent that takes chosen machines.
- A whole intent saved before this list covers no machine: import the
  cluster again.
