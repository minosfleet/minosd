# 0221. A dependency's licence is a text someone has read

Date: 2026-12-22

## Context

ADR 0001 promises a scan that refuses the Business Source License, any
unlisted licence and any module of the Omni repository. Licences were
recorded by hand and no check ran. The Go tools that name a licence from
its text rest on a classifier archived in February 2026, or do not know
the Business Source License and report it as unknown.

## Decision

- `make licences`, part of `make check`, holds every licence file that
  covers a package built here (every platform, build tag, test and tool)
  against a list of texts someone has read. A text is known by its words,
  less the lines that name a holder; any other word makes another text.
- A text not on the list fails, whatever it says. The list can only name
  licences this project takes.
- A module path under the Omni repository, its providers, the discovery
  service or the image factory's enterprise folder fails in any module,
  checksum or npm lock file of the tree, built or not.
- npm packages are held to the licence they declare: `api/` here, the
  interface in `web-check`.

## Consequences

- A module that changes its licence is seen at the update that brings the
  change; an unusual wording costs one reading and one line.
- No classifier and no new dependency.
- An npm declaration is the publisher's word, not the text in the package.
- The generator for Talos 1.13, a development tool with a module file of
  its own, is held by path only.
