# 0192. Who leads a cluster's configuration

Date: 2026-12-18

## Context

An owner who keeps a cluster's description in Git wants the pipeline
to be its only writer, and a push from a laptop refused loudly rather
than undone by the next run. Tools shared by writers choose one writer
per resource and refuse the others by name. Handing the lead over
without loss needs proof that both sides say the same thing.

## Decision

- Each cluster has a lead, `GET/PUT /clusters/{id}/lead`: the hub (the
  default) or an external writer, named by a free-text source and a
  token.
- The writer's token is an operator token of one cluster with the
  `description` limit: it reads the cluster, its intent, description
  and export, and creates or replaces the description; nothing else.
  Only its creator, or a fleet admin, may name it.
- A move to a writer is `pending` until the token pushes a description
  equal to the kept one, or to the export when there is none (409 when
  the export leaves anything out). Equal: the same versions and the
  same rendered layers in order, byte for byte; names, files and
  comments do not count. A differing push is refused (409,
  `lead-not-equal`) and nothing is saved; the equal one is saved and
  makes the lead `active`.
- Then every other write of the description is refused (409,
  `led-elsewhere`, naming the source).
- Only a signed-in person changes the lead. Back to the hub always
  works; a change that leaves a writer's token deletes it in the same
  transaction. A lead whose token is gone says so (`writerLive`) and
  still refuses others.

## Consequences

- No writer takes a cluster by pushing first.
- The lead is minosd-owned; losing it loses nothing a cluster needs.
- An operator who takes the lead back deletes the writer's token,
  whoever created it.
- What to do when the sides differ, and the console, come later.

Later: a person may take the writer's differing version ([0193](0193-take-the-writers-version.md));
the console shows the lead ([0194](0194-the-lead-in-the-console.md)).
Later: 2026-12-22: equal is also the same `base` and, when it is
`generated`, the same machines by key and role: they decide the
intent's form and what it covers.
