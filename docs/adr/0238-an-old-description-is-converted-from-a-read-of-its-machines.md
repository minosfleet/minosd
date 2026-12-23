# 0238. An old description is converted from a read of its machines

Date: 2026-12-23

## Context

`base: imported` ends in the next release. A description over it holds
patches only: what each machine's own configuration says beside them is
in the machines and in no file. So the files alone cannot be rewritten
over `base: generated`, which needs every difference from Talos's
defaults, and an edit of the word `base` would return the rest to those
defaults at the next apply. The hub already proposes that difference as
settings, from a config import; but it refuses to save an import of a
described cluster, whose description alone writes its intent.

## Decision

- A read, `GET /clusters/{id}/config-imports/{id}/description`, gives an
  import's settings as description files, by the same code as the export
  of an intent. Nothing is stored. Operators and admins read it. A read
  without settings, or refused ones, answers 409.
- `minosctl describe convert` asks for the import, waits, and writes the
  files to a new directory, judged again after the wait. It never writes
  over files the owner has, and saves nothing on the hub, where it deletes
  the import it made: the owner reviews and pushes. Files that lack a part
  are written, but the command fails and names what is missing. The push
  replaces the version of the description read at the start and no later
  one.
- The new files hold what the machines run, not what the old description
  asked. The command names each machine that differs from the intent or
  was not compared with it, each one not read, and what applying the
  files would change.
- `plan` and `push` warn of a description over `base: imported`.

## Consequences

- A converted description renders what the old one gave, machine by
  machine, where the old one was applied. A test holds this.
- Groups, variables, comments and the owner's division into files are
  lost: the layers are those the import finds. The old directory stays to
  copy them from.
- A cluster whose owner forbids config imports allows them for the
  conversion, or its description is written by hand.
- A machine that cannot be read is not in the new files.
