# 0062. Attach takes the join token by value, writes into a directory of its own per run, and reports in one line

Date: 2026-11-25

## Context

An owner attaching by hand failed three times before attach ran: the join
token was taken only as a file, a 0644 file was refused without advice, and
an empty `--out` directory had to be made by hand. The output buried the
line that mattered. Detach needs the owner's record files
([0036](0036-detach-needs-the-owners-record.md)), so they must be easy to
keep and find.

## Decision

- With `--apply`, the join token may be given by value: `--join-token -`
  (standard input, not a terminal), `MINOSD_JOIN_TOKEN`, or on the command
  line with a warning. It reaches the cluster as the same Secret through
  `kubectl apply -f -` on standard input, is never in a file or a child's
  command line or environment, and is always printed "not shown".
- A token file others may read is still refused, now with `chmod 600`
  advice.
- Without `--out`, every run writes into a new 0700 directory
  `~/.local/state/minosd/attach/CLUSTER-ID/<UTC time>`.
- `minosctl detach --cluster-id ID` takes every record file there, only when
  the agent's Deployment names that cluster id and the directories and files
  are the user's alone; a finished run's directory is renamed `.detached`.
- One last line on success or failure; steps only with `--verbose` or on
  failure; colour only on a terminal.

## Consequences

- minosctl now holds a join token in memory when given by value.
- The cluster-id check guards against a mistyped context, not against an
  edited Deployment; records are still compared machine by machine.
- Every minosctl command masks anything that looks like a join token.

Later: 2026-12-22: when the agent is already gone, `--cluster-id` with the
record files named by `--record-file` takes only those, and marks the ones
that are that cluster's own runs once detach has finished.
