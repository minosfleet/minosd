# 0192. Who leads a cluster's configuration

Date: 2026-12-18

## Context

An owner who keeps a cluster's description in Git wants the pipeline
to be its only writer, and a person's push from a laptop to be refused
loudly rather than undone by the next pipeline run. Tools that share a
resource between writers choose one writer per resource and refuse the
others by name. Handing the lead over without losing what the hub holds
needs proof that both sides say the same thing.

## Decision

- Each cluster has a lead, `GET/PUT /clusters/{id}/lead`: the hub (the
  default; any operator's push is taken) or an external writer, named
  by a free-text source and a token.
- The writer's token is an operator token of that one cluster with the
  `description` limit: it reads the cluster, its intent, its
  description and its export, and creates or replaces the description;
  every other operation is refused (403). Only its creator, or a fleet
  admin, may name it as a writer.
- A move to an external writer is `pending` until the token pushes a
  description equal to the reference: the kept description, or the
  export of the intent when there is none (409 when the export would
  leave anything out). Equal means the same versions and the same
  rendered layers in the same order, byte for byte; names, file layout
  and comments do not count. A differing push is refused (409,
  `lead-not-equal`) with at most ten differences, and nothing is saved.
  The equal push is saved and makes the lead `active`.
- While an external writer leads, any other create, replace or delete
  of the description is refused (409, `led-elsewhere`) naming the
  source.
- Only a person who signed in changes the lead, never a token. Moving
  it back to the hub always works; any change that leaves a writer's
  token deletes that token in the same transaction. A lead whose token expired or
  was deleted says so (`writerLive: false`) and still refuses others.

## Consequences

- No writer can take a cluster over by pushing first: the lead moves
  only on a person's PUT, and only on proof of equality.
- The lead is minosd-owned data. Deleting the hub's store loses it, and
  with it nothing the cluster needs.
- An operator of the cluster may take the lead back, and so deletes the
  writer's token whoever created it: the token serves only that lead.
- Choosing what to do when the two sides differ ("take it") and the
  console's cards come later.
