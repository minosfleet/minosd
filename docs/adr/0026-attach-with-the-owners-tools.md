# 0026. Attach and detach run with the owner's own tools and files, and never read the join token

Date: 2026-11-22

## Context

Attach adds an agent and one Talos configuration change
([0002](0002-agent-in-the-cluster.md)); detach removes them
([0013](0013-what-detach-leaves.md)). The hub holds no cluster credential,
so whatever applies the change runs on the owner's side. Found on Talos
1.14.5: Talos never re-creates an object on its own record, so a hand-deleted
`serviceaccounts.talos.dev` leaves the feature unusable.

## Decision

- `minosctl attach` writes files (the patch, its undo, two manifests, the
  steps) and applies nothing without `--apply`; detach by hand is two
  commands.
- Every call names the owner's files and contexts; defaults are never used.
  The two files are checked to be of one cluster first.
- `minosctl` never opens the join token: `kubectl` makes the Secret.
- The inventory is data in code; `docs/attach.md` is generated from it and
  tests hold both.
- Fail closed: attach refuses a cluster it cannot place and never edits a
  feature someone else configured.
- Detach deletes by kind and name from the inventory, with attach's mark;
  it trusts nothing one object says about another, reads the namespace's
  label before every change, and is not stopped by an unreadable machine.

## Consequences

- The agent's Role allows `get` and `update` on its named objects only.
- `make stand-check` compares a snapshot before attach with the cluster
  after detach on real clusters.
- Stated limit: an object named and labelled exactly like attach's is
  deleted.

Later: the feature's prior form recorded
([0030](0030-attach-records-what-the-feature-was.md)); the token by value
([0062](0062-attach-token-by-value-and-a-directory-per-run.md)); the
components Role ([0063](0063-system-components.md)); minosctl calls the
APIs itself ([0072](0072-minosctl-talks-to-the-apis-itself.md)); an attach
that changes the cluster checks the token file's form before it reads the
cluster, and reads and checks the value it applies in one open
([0129](0129-the-join-token-is-checked-before-it-leaves.md)).
2026-12-22: which machine is a control plane is asked of the machine, not
of its Node's label alone: detach goes past an old Node only when the
machine there says it is a worker's and has the feature off, and asks a
machine the record names whose label is gone.
