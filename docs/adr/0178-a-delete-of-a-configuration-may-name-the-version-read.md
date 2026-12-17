# 0178. A delete of a configuration may name the version its caller read

Date: 2026-12-17

## Context

A replace of a cluster's intent, or of one of its layers, carries
`If-Match` and is refused when another version was saved since the read.
A delete carried nothing. A confirmation left open in one tab deleted the
version another person had saved meanwhile: the console's dialog still
showed the old one. The text stayed in the history; the configuration and
its comparison were gone.

## Decision

- `deleteClusterIntent` and `deleteIntentLayer` take an optional
  `If-Match`, read as on a replace. A tag that is no longer the object's
  gets 412 and nothing is deleted.
- Without the header a delete is of whatever is there, as before: a
  client that manages the object as a resource deletes it by its
  address, and a second delete still gets 404.
- The console always sends the tag of what it read. On 412 it says that
  what it read was changed and stays, and keeps the page: the editor
  offers to load the current version, a patch's panel says to open it
  again. A 404 is a delete already done.

## Consequences

- The contract gains a header and a 412 on two operations; nothing a
  released client sends is refused.
- A script that wants the guard sends the header; one that does not is
  unchanged.
- The other deletes of the API (clusters, users, bindings, tokens) stay
  unconditional: none of them has a text that another person edits.
