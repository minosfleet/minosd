# 0212. The machine list says how each machine stands against the intent

Date: 2026-12-21

## Context

Which machines differ from the configuration was told on the
configuration page only. People who look for a machine open the machine
list, and a machine's page did not say what an apply would do to a path
that only the machine holds.

## Decision

- A cluster with an intent has a column "Configuration" in its machine
  list, after Kubelet: "version N" when every path matches, the worst
  state and how many paths are in it otherwise ("differs · 2 settings"),
  "older version N" while the machine is compared against an earlier
  version, and "not compared".
- The column reads the machines' reports through the list of reports,
  filtered by machine id, a hundred at a time, for the rows loaded only:
  a list of a thousand machines asks for what the viewer scrolled to. A
  cluster without an intent has no column and asks for no report.
- On a machine's page, a path only the machine holds and that no setting
  names, where Talos has a default, says that the next apply puts
  Talos's default back; the Apply plan names such paths, each with how
  many machines, as what deleting a line means.

## Consequences

- The column cannot be sorted or filtered: the machine list's sort and
  filters are the server's, and its machines carry no state against the
  intent. Sorting by it would need that state on the machine resource.
- A page of reports is asked for each hundred machines loaded, besides
  the page of machines.
