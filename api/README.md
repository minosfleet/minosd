# The minosd API contract

The public API, version `v1alpha1`; every path starts with `/api/v1alpha1`.
The console, `minosctl` and any future Terraform provider are clients of it
and can do nothing it cannot. It changes a cluster only in the manage mode
the owner sets in the cluster, through a request the cluster's agent runs.
An alpha version may still break clients; once a release is tagged, every
break goes through the breaking-change gate.

## How it is made

1. `main.tsp` and the files it imports describe the API in
   [TypeSpec](https://typespec.io).
2. `make api-gen` compiles them to `openapi.yaml` (OpenAPI 3.1). That file
   is the contract, is committed, and is what every check and generator
   reads.
3. The same target generates the Go server (`internal/api/server`) and
   client (`internal/api/client`) with oapi-codegen. Do not edit generated
   files.

## Rules every resource follows

A stable `id`; create, read, update and delete for what you own (versions and the audit log are read-only); lists paged and filtered by
the server (`pageSize`, `cursor`, `sort`, `q`); replaces need `If-Match`;
creates take an optional `Idempotency-Key`; long-running work is a resource
with a state; errors are problem details. No response carries a cluster
secret. Secrets shown once (join tokens, API tokens, attach links) are
answered with `Cache-Control: no-store`.

Enum values in responses are open: a later version may add one. A client
shows a value it does not know as it is.

## Checks

| Target | Fails when |
|---|---|
| `make api-check` | `openapi.yaml` or the generated code differs from what the sources give |
| `make api-lint` | the document breaks the rules above (`lint/minosd-rules.js`) |
| `make api-breaking` | a change breaks the last release's contract, unless listed in `baseline/accepted-breaks.md` |

The conformance test (`internal/api/conformance`) drives the in-memory
server and the real hub through the generated client and validates every
response against `openapi.yaml`.
