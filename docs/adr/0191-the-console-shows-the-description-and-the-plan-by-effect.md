# 0191. The console shows the description and the plan by effect

Date: 2026-12-18

## Context

A described cluster's files lead, and the console must say so where
the configuration is read. Before an apply, the first question owners
ask is which machines restart something; a list of paths by machine
does not answer it at a glance.

## Decision

- A described cluster's Configuration page shows a card for its
  description: its version, the versions it names against what the
  machines run, its machines and its layers in the file's order, and
  the `minosctl describe pull` and `push` commands. The card reads the
  description's `machines` and `layers` fields; the browser parses no
  YAML.
- The page's own edits are closed there and say why: change the files
  and push, or delete the description.
- "Download as files" gives an operator the description's files, or
  the hub's export of the intent when there is no description, as one
  tar archive built in the browser.
- The Apply confirmation of the patches form groups the machines by
  effect: cannot take the version, restarts a service, takes effect
  later, changes in place, no change, not compared yet. A machine goes
  to the heaviest group one of its changed paths gives, from the
  agent's comparison of the version and the hub's warnings of each path
  on the machine's Talos line. No new read.
- There is no "reboots" group: minosd never reboots a machine. What
  needs a reboot is in "takes effect later".

## Consequences

- The plan is as current as the agent's comparisons. A machine not
  compared on the version is said, not guessed.
- The whole form keeps its own per-machine diff from a read of the
  machines.
- `minosctl describe plan` and this plan are not yet one shape: plan
  compares versions, the console compares paths.

Later: 2026-12-22. A machine whose agent counted fields it did not name is
in "not compared yet" too, with their number: the hub refuses its apply.
