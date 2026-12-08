# 0005. API first: TypeSpec, a committed OpenAPI 3.1 contract, generated Go

Date: 2026-11-20

## Context

The web interface, `minosctl` and later a Terraform provider all talk to
minosd through one API, which must be linted, checked for breaking changes
and generated from. TypeSpec (MIT, 1.18.0 of 2026-11-11, Node.js 22+)
emits OpenAPI; it has no Go emitter and its client emitters are previews.

## Decision

- Every capability is an API operation first; the interface and `minosctl`
  can do nothing the API cannot. The hub grows by resources in the same
  contract, never a side channel.
- Shaped for a Terraform provider: resources with stable ids and full CRUD;
  the same request twice gives the same result; existing objects can be
  adopted; long work is a resource with a state; no read returns a secret.
- The API is written in TypeSpec; the generated OpenAPI 3.1 file is
  committed and is the contract every gate and generator reads. The Go
  server and client and the interface's client are generated from it.
- Gates: contract tests, a breaking-change gate against the last release, a
  check that the committed file matches TypeSpec's output, and one
  conformance test over every resource.

## Consequences

- A future provider needs one address and one token for the fleet and works
  with Terraform and OpenTofu.
- A break of a released API needs a new version. The build needs Node.js.

Later: the chain's trial and tools in [0014](0014-contract-chain.md).
