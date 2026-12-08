# 0014. The contract chain: tools and gates

Date: 2026-11-21

## Context

[0005](0005-api-first.md) asked for a trial of the chain from TypeSpec to
generated Go before the first endpoint. It ran on one toy resource.

## Decision

- The chain, each version at least two weeks old: TypeSpec 1.17.0 emits
  OpenAPI 3.1.0 into `api/openapi.yaml`; oapi-codegen v2.8.2 generates a
  standard-library `net/http` server with strict handlers and the client;
  kin-openapi v0.153.0 validates requests in the server and responses in
  tests; Go 1.27.4.
- The gates, each a `make` target CI runs: `api-check` (regenerated spec and
  code equal the tree), `api-lint` (Redocly CLI with our ruleset, telemetry
  off), `api-breaking` (oasdiff against the last release, failing on
  warnings too), and the conformance test through the generated client with
  every response validated.
- An action is a sub-resource path (`POST /clusters/{id}/refresh`), not a
  `:verb` suffix, which the standard router cannot serve.
- Create and replace use separate request models: 3.1 validators do not
  enforce `readOnly`.

## Consequences

- Each gate was seen failing on a planted fault before it was trusted.
- `nullable` loses absent versus null; decided when needed.
- oasdiff and kin-openapi have effectively one maintainer each: recorded in
  [the dependency record](../dependencies.md), pinned and watched.
