# 0257. The engine never sees the agent's own documents

Date: 2026-12-29

Status: accepted, not built.

## Context

The agent reads and writes whole machine configurations: comparisons,
imports, pulls, exports, digests, applies, upgrades and takeovers. Each
would see the agent's documents
([0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)) as the
owner's, and an apply of the owner's text would remove them. `minosctl` has
readers and a sender of its own, and the agent reads the stored
configuration too. Today's rules never judge a name.

## Decision

- One package holds the closed list: the four names of the agent's
  documents. A document of any kind whose name starts with `minosd-agent`,
  compared without case, is reserved. So is any document that mounts a
  reserved volume or a host path under the agent's directories.
- Every read of a machine configuration, active or stored, in the agent and
  in `minosctl`, returns it split: the owner's part, and ours as a typed
  summary. Consumers get the owner's part only; the whole is not exported
  from the package.
- Every write takes the owner's part only. It reads the machine again,
  refuses a reserved document in that part, joins the agent's documents from
  the fresh read byte for byte, checks they are unchanged, and sends.
- The agent's documents are written only through one function that checks
  the owner's part unchanged, parsed: by `minosctl` for attach, detach and
  the mode, and by the manage build for its update and a new control plane.
  The observing build has neither write.
- The one check of settings that the hub, the agent and `minosctl` share
  refuses a reserved name in every set, merge, `$patch: delete` and
  `!remove`, with a new reason, `agentDocument`.
- What is left out is said, as a count.
- Names under the prefix not ours are never touched, and are reported.

## Consequences

- The hub cannot add, change or remove the agent's documents.
- A managing hub can still run what Talos accepts, another container with
  machined's access included: the names guard our documents only.
- A change of one of our documents replaces it whole: a patch that names a
  list of a `ContainerConfig` appends to it, and Talos refuses the
  duplicate.
