# 0188. The hub keeps a description as written

Date: 2026-12-18

## Context

A cluster description is a file and the layer files it names, often
kept in Git. To act on it the hub needs it; to keep Git's review and
history useful, a pull must give back the files that were pushed,
comments and order included. Tools that store only a rendered form and
regenerate the files lose both.

## Decision

- `/clusters/{id}/description` is a resource: create (409 when one
  exists, `Idempotency-Key`), read, replace with `If-Match` (412 when
  stale; the same files keep the version), delete. It keeps the files
  by path, byte for byte, and gives a viewer the paths only.
- The hub keeps nothing it refuses, and answers 422 with every
  problem: key material in any file, a field Talos redacts in a layer,
  a machine named by UUID, a file at the secrets bundle's path, a file
  no layer names, a variable the file does not set, Talos's validation
  of each layer, more than 100 layers or 1 MiB of text. A refusal names
  a line and a reason, never a value.
- A read of a kept description the hub would now refuse gives no text.
- `minosctl describe push` and `pull` send and write the files, with
  the version kept in `.minosd-description.json`; a push over a newer
  version is refused unless `--force`. `plan` lists the files a push
  would change, and with `--detailed-exitcode` exits 2 on a change.
- The description is not applied, and the intent does not change.

## Consequences

- The owner's copy stays the one that leads: the hub's is a copy of
  the last push, lost with the hub's store only until the next push.
- Text the owner writes in a layer is stored as written, as the
  intent's is; only what the hub recognises as a cluster secret is
  refused.
- A description using `--values` must set its variables in the file
  before it is pushed.
