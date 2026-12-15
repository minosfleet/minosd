# 0034. The web interface is embedded in the hub binary and served from the API's origin

Date: 2026-11-22

## Context

[0008](0008-web-interface.md) puts the interface into the `minosd` binary;
[0006](0006-one-binary-hub.md) makes the hub one static binary. Open: how
the build gets in without making Node a requirement of every Go build,
which addresses answer with the interface, caching, and headers. Files
beside the binary could drift; a separate web server is a second service;
committing `web/dist` puts generated files into every change.

## Decision

- The production build is embedded with `embed` under the build tag
  `webui`; without the tag the binary carries a page saying the interface
  is not built in, and logs which it has. `build/interface-check.sh` fails
  a release, image or `make build` that holds the page instead.
- The public listener serves the interface on every path outside `/api` and
  `/auth`, judged on the decoded path. The screens' addresses answer 200,
  everything else 404 with the same page; a test compares the list with the
  interface's routes.
- Hashed assets are cached a year, `index.html` never; text is gzipped once
  at start.
- Every interface response carries a content security policy of the own
  origin only, no inline script, Trusted Types required, `nosniff`,
  `no-referrer`, frame denial and same-origin policies. The development
  server uses the same handler, so the smoke test runs under them.

## Consequences

- No Go module is added; a fresh clone builds without Node.
- The release build needs Node; the SBOMs list Go modules only.
- The interface's script runs with the session cookie's authority; the
  policy limits injected script.
- No `Strict-Transport-Security`: a TLS proxy in front decides that.

Later: `index.html` carries a style nonce of each response and is sent
uncompressed ([0169](0169-the-page-carries-a-style-nonce.md)).
