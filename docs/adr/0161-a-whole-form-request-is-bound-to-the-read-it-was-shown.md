# 0161. A whole-form request is bound to the read it was shown

Date: 2026-12-15

## Context

A request of the whole form is bound to the differences its comparison
named (ADR 0159), not to values. A value changed by hand at a path
already named differing, after the preview (ADR 0160), would be applied
unshown.

## Decision

- With each machine of a config import's read the agent sends a digest
  of the read text, keyed with the cluster's digest key (which never
  leaves the cluster) and naming the machine's address.
- `ApplyRequestCreate.configImportId` binds the request to that read.
  The hub takes it only when the import is ready, of the cluster, read
  every machine of the request with its digest (409 `importNotUsable`
  otherwise), and the agent said in its session that it checks reads
  (`apply_reads`; 409 `agentCannotCheckReads` otherwise). The offer
  carries each machine's digest.
- Right before it changes a machine, the agent reads it again the same
  way and refuses it (`changedSinceShown`) when the digest differs, the
  key changed, or the machine has no digest. Nothing is sent to it. A
  machine that already holds the rendering needs no change: so a new
  session taking the request over finds the request's own change.
- The hub gives a bound request only to a session that checks reads
  (`agentCannotCheckReads` otherwise).
- The console sends the import whose previews it showed, and waits for
  a ready read where the cluster allows imports.

## Consequences

- With an import, a machine changes only while it is as the preview
  showed it.
- Without one (imports forbidden, or an API client that leaves it out)
  a request stays bound to its comparison only, as the contract says.
- The hub keeps a keyed digest per machine with the request. It cannot
  check a guess against it.
- An upgrade between the read and the apply changes the read: the
  machine is refused, and the owner reads again.

Later (2026-12-15): an upgrade leaves the read as it was (image fields
are not in it); the apply takes those images from the machine. A request
also names its previews:
[0166](0166-a-request-names-the-previews-it-was-shown.md).
