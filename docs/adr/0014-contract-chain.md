# 0014. The contract chain: tools and gates

Date: 2026-11-21

## Context

[ADR-0005](0005-api-first.md) asked for a trial of the whole chain, from
TypeSpec to generated Go, before the first endpoint. The trial ran on one
toy resource.

## Decision

- **The chain** (versions at least two weeks old when chosen, so TypeSpec
  1.17.0 rather than 1.18.0):
  - TypeSpec 1.17.0 emits OpenAPI 3.1.0 into `api/openapi.yaml`;
  - oapi-codegen v2.8.2 generates the standard-library `net/http` server
    with strict handlers, and the client;
  - kin-openapi v0.153.0 validates requests in the server and responses in
    the tests;
  - Go 1.27.4.
- **The gates**, each a `make` target that CI also runs:
  - `api-check`: regenerate the spec and the Go code and compare them with
    the tree;
  - `api-lint`: Redocly CLI 2.76.0 with our own ruleset, telemetry off;
  - `api-breaking`: oasdiff v1.36.0 against the last release (until the
    first release, against a committed baseline file), failing on warnings
    as well as errors;
  - `test`: the conformance test through the generated client, with every
    response validated against the contract.
- **An action is a sub-resource path** (`POST /clusters/{id}/refresh`), not
  a `:verb` suffix: the standard-library router cannot serve the colon
  form.
- **Create and replace use separate request models**, because 3.1
  validators do not enforce `readOnly`.

## Consequences

- Each gate was seen failing on a planted fault before it was trusted.
- `nullable` loses the difference between an absent field and a null one;
  how to express that is decided when the real API needs it.
- oasdiff and kin-openapi are effectively single-maintainer projects. This
  is written in [the dependency record](../dependencies.md), and both are
  pinned and watched.
- The chain and the gates are in place on the toy resource; it is to be
  replaced by the resources of the first release.
