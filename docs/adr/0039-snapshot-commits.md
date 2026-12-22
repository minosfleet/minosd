# 0039. A snapshot is assembled in memory and published in one commit; what a chunk may carry is checked by the hub

Date: 2026-11-23

## Context

An agent sends its view as a snapshot in chunks
([0033](0033-agent-link-protocol.md)). Committing each chunk durably costs
one disk sync per chunk ([0020](0020-storage.md)) and leaves partial
snapshots nobody may read.

## Decision

- Chunks are assembled in the hub's memory; the last chunk publishes the
  snapshot in one transaction. Only the last chunk's answer follows a
  commit; a crash costs the agent one more snapshot, never an acknowledged
  commit.
- Bounds: 1 MiB, 4,096 objects and 65,536 fields a chunk; 256 chunks and
  16 MiB a snapshot; 40 MiB of decoded assemblies in all, so the worst
  measured publication stays at 114 of the chart's 256 MiB. A view holds at
  most 256 machines.
- The hub checks every chunk against the same lists as the agent: a value
  is exactly clear, digest or withheld, clear only where and as a list
  allows; unknown paths are refused. [0024](0024-agent-reports-are-checked.md)
  stays as a second net, letting through only `adUserPortKey`.
- The hub checks form, not truth: a compromised agent can carry material
  out in well-formed values, to the hub's store.
- The view is derived outside the write transaction, through one gate, and
  belongs to the binding whose agent published it.

## Consequences

- An agent knowing a path the hub does not is refused: hubs upgrade first.
- Under load the wait for the gate is the first capacity limit (about 1 s at
  the 95th percentile with 200 clusters).

Later: late copies of older snapshots acknowledged without effect; role
differences removed ([0051](0051-no-comparison-of-machines-of-a-role.md));
numbered snapshots ([0056](0056-numbered-snapshots.md)); gap markers kept to
the newest 1,000 per cluster.

Later: 2026-12-22: the old view a snapshot is compared with is read inside
the gate, so waiting snapshots hold only themselves.
