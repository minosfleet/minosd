# 0032. Dependency updates: version updates follow rules, security updates are never held back

Date: 2026-11-22

## Context

The dependency bot proposes weekly grouped version updates at least 14 days
old, never a major. gRPC and the COSI runtime are pinned by the Talos
machinery; raised alone they could make the client speak an API the nodes
do not. Found on 2026-11-22: GitHub documents that an `ignore` entry naming a
dependency also stops its security updates; the bot's code applies an
entry's `versions` but not its `update-types` in a security run; an `allow`
list also filters security updates; and the repository had alerts and
security updates switched off.

## Decision

- Dependabot alerts and security updates are on.
- Every `ignore` entry names its `update-types` and none names `versions`;
  gRPC and the COSI runtime are held for all three version-update types, so
  their security updates still come.
- There is no `allow` list.
- `tools/dependabot`, part of `make test`, fails on a breach of these rules.
- `make vulncheck` stays the independent net, failing only on what the code
  calls.

## Consequences

- A security fix reaches a pull request without the cooldown, when an
  advisory has a fixed version.
- The bot does not read everything: the 1.13 generator's module file, the
  tools the Makefile pins, Node.js; `docs/dependencies.md` lists them.

Later (2026-12-02): the hold does not stop a group from raising gRPC when
another module requires it (goose v3.30); groups are taken module by module
after `go mod graph`.
