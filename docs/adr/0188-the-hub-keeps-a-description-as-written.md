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
- The hub keeps nothing it refuses, and answers 422 in stages:
  - the paths (clean, inside the directory, no hidden element, so a
    pull never writes into `.git`) and the size (101 files, 1 MiB);
  - key material in any file, raw or decoded through YAML's escapes,
    and a machine named by UUID: refused by line and reason before the
    file is read further, so no later problem quotes them;
  - the rest: a field Talos redacts in a layer, a file at the secrets
    bundle's path, a file no layer names, a variable the file does not
    set, more than 100 layers, Talos's validation of each layer (each
    distinct text and roles once). These may quote the owner's text.
- The cheap answers (404, 409, 412) come before Talos's validation.
- A read of a kept description the hub would now refuse gives no text.
- `minosctl describe push` runs the hub's own check first and sends
  nothing it refuses. `pull` judges every path before it writes, and
  replaces files rather than writing through them. Both keep the hub,
  cluster and version in `.minosd-description.json`; a push over a
  newer version is refused unless `--force`. `plan` lists the files a
  push would change (a viewer's token gets the versions only), and with
  `--detailed-exitcode` exits 2 on a change and 1 on wrong usage.
- The description is not applied, and the intent does not change.

## Consequences

- The owner's copy stays the one that leads: the hub's is a copy of
  the last push, lost with the hub's store only until the next push.
- Text the owner writes in a layer is stored as written, as the
  intent's is; only what the hub recognises as a cluster secret is
  refused.
- A description using `--values` must set its variables in the file
  before it is pushed.
