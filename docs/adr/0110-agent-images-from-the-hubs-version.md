# 0110. The hub's agent images follow the hub's version: the tag is the hub's, the digest is resolved and its signature checked by the hub; the settings override

Date: 2026-12-06

## Context

The agent images a hub hands out were settings. A hub upgraded by binary,
or a chart upgraded with `--reuse-values`, kept the earlier release's images
silently. Comparable projects name their components by their own version;
none links a digest into the binary (the images build after it). A tag alone is not enough: a registry could move it.

## Decision

- The tag is the hub's version: a hub of release vX knows `minosd-agent` and
  `minosd-agent-manage` under `ghcr.io/minosfleet`, or a mirror named by
  `agent-registry`.
- At start, in the background, the hub resolves `<name>:vX` to a digest,
  reads its cosign signature and checks it with the agent's own check: this
  repository's release workflow at vX, that digest, the image's signed name
  and version. Only then is `<registry>/<name>:vX@<digest>` handed out;
  until then no attach link or update is offered, and it retries with
  backoff.
- `agent-image` and `agent-manage-image` override, for unreachable
  registries and own images. An override signed as the other agent image is
  not handed out; one older than the hub is warned about in the log and on
  the Agent card (`olderSettings` of `GET /agent-images`).
- The release chart names no agent image and gains `hub.agentRegistry`.
- A build of no release version has no images of its own.

## Consequences

- Upgrading the hub alone makes it hand out its own release's agents,
  checked as an agent would.
- A release hub needs its registry or a mirror at start; offline owners set
  both overrides (stated in the limits).
- A signature under a key Sigstore adds later fails closed until a newer
  hub.
