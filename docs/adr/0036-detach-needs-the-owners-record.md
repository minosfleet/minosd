# 0036. Detach acts on the record in the cluster only where the owner's own copy agrees

Date: 2026-11-22

## Context

[0030](0030-attach-records-what-the-feature-was.md) made detach put every
machine back to the record attach keeps in a ConfigMap, and stated that
whoever may update ConfigMaps in `minosd-system` can change it. A review
reproduced it: an edited record made detach write lists the machine never
held, or leave the feature on and report success. Nothing in the cluster
tells an edited record from a real one; attach always wrote a copy,
`attach-record.yaml`, on the owner's machine. Signing the record and a
second label were refused.

## Decision

- `minosctl detach` takes the owner's copies with `--record-file`; two
  files that disagree about a machine are refused before the cluster is
  read.
- Attach writes into its file only machines on which it did not already
  find attach's form; nothing the cluster says enters an owner's file.
- For each control plane, detach acts on the cluster's record only where
  the file says the same. Otherwise it changes nothing on that machine,
  prints the patch that removes attach's form, keeps the record and the
  namespace, and exits 1.
- Removing attach's Kubernetes objects, and a machine already as it was,
  need no file.

## Consequences

- An edited record makes detach stop and leave the machine to the owner.
- The owner keeps every `attach-record.yaml`; without them the Talos side of
  detach is by hand, and an owner's own `enabled: false` or lists are shown
  as text to write back.

Later: the agent reads its own Deployment to say goodbye
([0047](0047-agent-goodbye.md)); one directory per run, found by
`--cluster-id` ([0062](0062-attach-token-by-value-and-a-directory-per-run.md)).
2026-12-25: attach and detach write nothing to a machine that runs another
configuration than it keeps. Talos ends a try with any configuration applied
for good, so a detach during an apply or an upgrade kept the change on trial,
unhealthy or not. After a boot Talos shows no kept configuration, so a machine
anything was applied to since is refused too, unless an apply kept one.
Waiting inside the command was left out: a try lasts up to half an hour, a
change that waits for a reboot has no end, and the record in the cluster lets
detach run again.

Later: 2026-12-29, on Talos 1.15 detach compares the owner's part of every
control plane, parsed, before and after
([0262](0262-attach-and-detach-write-the-agents-documents.md)).
