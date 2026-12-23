# 0082. The revert of an apply: the earlier version again, with field removals only the hub writes

Date: 2026-11-29

## Context

Owners asked for a way back from an apply. Comparable tools apply an old
version as a new one. With Talos's
merge that is not enough: a field the reverted version added stays unless
it is deleted with `$patch: delete`, which the intent refuses in any client
text. Whether a version added a field or changed one the machine had depends
on the machines, not on the two texts.

## Decision

- `POST /clusters/{clusterId}/intent/reverts` takes the latest apply that
  confirmed on a machine and whose version is the current one (409
  `notConfirmed`, `notLatest`), and makes a new version from the one before:
  its text and layers plus a removal for each path the reverted version
  added where no machine had the field. `dryRun` says per path what it does
  and makes nothing. Operator role, `If-Match`.
- When an apply request is made, the hub keeps per path whether some machine
  had the field, from current reports (states, never values). A path is
  removed only when its value is a scalar, the record is complete and no
  machine had it. Otherwise it is unknown, and the request chooses: leave,
  remove or write a value. The hub never guesses.
- Removals sit beside a part's text, in a column only this operation writes;
  any write of that part drops them. A removal names one field, never a
  document or a list element.
- The agent applies a removal with Talos's patcher only where the field is
  a scalar on the machine. An
  agent that does not say `intent_removals` gets no such intent.

## Consequences

- The manage mode can delete scalar fields, only through a version the hub
  wrote. A revert covers only what the intent named; a hand change since is
  not brought back.

Later (2026-11-30): a report's age is that of its last receipt.
Later (2026-12-10): a client text may remove a node label or taint with
`$patch: delete` itself ([0128](0128-remove-a-node-label-or-taint.md)).
Later (2026-12-13): it starts from the version last applied before;
(2026-12-23) or imported.
Later (2026-12-22): it refuses to go back to a version of another form.
Later (2026-12-22): settings are reverted too, whole ([0227](0227-a-revert-of-settings-brings-them-back-whole.md)).
