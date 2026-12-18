# 0188. The hub keeps a description as written

Date: 2026-12-18

## Context

A cluster description is a file and the layer files it names, often
kept in Git. A pull must give back the files that were pushed, comments
and order included; tools that keep only a rendered form lose both.

## Decision

- `/clusters/{id}/description` is a resource: create (409 when one
  exists, `Idempotency-Key`), read, replace with `If-Match` (the same
  files keep the version), delete. Files are kept by path, byte for
  byte; a viewer reads the paths only.
- The hub keeps nothing it refuses, and answers 422 in stages:
  - paths (clean, inside the directory, nothing hidden, so a pull never
    writes into `.git`) and size (101 files, 1 MiB);
  - key material in any file, also through YAML's escapes, and a
    machine named by UUID, refused by line before the file is read
    further, so no later problem quotes them; keys are read as written;
  - the rest (a field Talos redacts, the secrets bundle's path, a file
    no layer names, an unset variable, more than 100 layers, Talos's
    validation of each distinct layer), which may quote the text.
- 404, 409 and 412 come before Talos's validation. A kept description
  the hub would now refuse is read without text.
- `minosctl describe push` runs the same check and sends nothing it
  refuses. `pull` judges every path and what is already in the
  directory before it writes, never through a link, and replaces files
  whole. Both keep hub, cluster and version in
  `.minosd-description.json`. `plan --detailed-exitcode` exits 2 on a
  change, 1 on an error or files it could not compare.
- The description is not applied yet; the intent does not change.

## Consequences

- The owner's copy leads: the hub's is the last push, lost with the
  hub's store until the next push.
- Text the owner writes in a layer is stored as written; only what the
  hub recognises as a cluster secret is refused.
- A description using `--values` must set its variables in the file
  before it is pushed.

Later: 0189 makes a saved description the cluster's intent.
