# 0097. The audit log names its users and leaves out calls that change nothing

Date: 2026-12-03

Status: accepted. Amends [ADR-0022](0022-permissions.md).

## Context

The audit log recorded every call that is not a read, so the console's check
of an intent text, sent at every pause in typing, filled it with dozens of
entries a minute that changed nothing, and drowned the changes. Its readers
also saw only a user's id, though the hub already names users on an
intent's versions and on apply requests.

## Decision

- A call whose handler stores and changes nothing on every path leaves no
  entry: the check of an intent text, its format and rewrite proposal, and
  a revert's dry run. The handler says so once it runs; a call refused
  before it (the contract's checks, 400; authorization, 403) never reaches
  it and is recorded as before. The console sends no text over the
  contract's limit, so that typing cannot fill the log with 400s.
- An audit event's actor carries the user's name as the hub holds it when
  the entry is read (`Actor.name`), as on an intent's versions; the id stays
  beside it, since the name is the identity provider's and not verified.

## Consequences

- A new operation that changes nothing is audited unless its handler says
  otherwise: the default stays on the side of recording.
- A user the hub no longer has is shown by id only, as before.
