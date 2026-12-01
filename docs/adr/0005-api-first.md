# 0005. API first: TypeSpec, a committed OpenAPI 3.1 contract, generated Go

Date: 2026-11-20

## Context

People and tools talk to minosd through one API: the web interface,
`minosctl`, and later a Terraform provider. Terraform is not the main source
of configuration, but a provider should be possible later without changing
the API. The API needs a description that can be linted, checked for
breaking changes and generated from.

TypeSpec (Microsoft, MIT) describes an API and emits OpenAPI. As of November
2026 its compiler and OpenAPI emitter are at 1.18.0 (2026-11-11), it needs
Node.js 22 or later, it has no Go emitter, and its client emitters are
previews.

## Decision

- **Every capability is an API operation before it is anything else.** The
  web interface and `minosctl` are clients of the same public API and can do
  nothing it cannot. The hub grows by adding resources to the same contract,
  each with its screen and its `minosctl` command, never a side channel.
- **Shaped for a Terraform provider:** every object is a resource with a
  stable identifier and full create, read, update and delete; the same
  request sent twice gives the same result; an existing object can be
  adopted; long-running work is a resource with a state, not a call that
  blocks; reading an object never returns a secret.
- **The API is written in TypeSpec.** The generated OpenAPI 3.1 file is
  committed and is the contract that every gate and generator reads.
- **The Go server and client, and the interface's client, are generated
  from the OpenAPI file.**
- **Gates:** contract tests, a breaking-change gate against the last
  release, a check that the committed OpenAPI file matches what TypeSpec
  generates, and one conformance test run against every resource: created
  then read gives back what was sent, the same update twice changes nothing,
  deleted then read is gone, no secret in any read.
- A short trial of the whole chain comes before the first endpoint.

## Consequences

- When a provider is built it talks to minosd only, with one address and
  one token for the whole fleet, and works with Terraform and OpenTofu
  alike.
- A change that breaks a released API needs a new API version.
- The build needs Node.js for the contract tools.

Later: the trial passed, and the tools and gates are in
[ADR-0014](0014-contract-chain.md).
