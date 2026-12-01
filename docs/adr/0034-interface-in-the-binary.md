# 0034. The web interface is embedded in the hub binary and served from the API's origin

Date: 2026-11-22

Status: accepted.

## Context

[ADR-0008](0008-web-interface.md) puts the interface into the `minosd`
binary, and [ADR-0006](0006-one-binary-hub.md) makes the hub one static
binary. Until now the interface ran only against a development server, and
a successful sign-in ended on a 404. What remained open: how the build gets
into the binary without making Node a requirement of every Go build, which
addresses the hub answers with the interface, how it is cached, and under
which headers.

Weighed:

- **Embedding.** Go's `embed` of `web/dist`, against serving files from a
  directory beside the binary (a second artefact that can drift from the
  binary, and nothing for a static image to mount) and against a separate
  web server or container (a second service, which ADR-0006 rules out).
- **A fresh clone without Node.** `embed` fails to compile when the
  embedded directory is missing, and `web/dist` is not committed. Committing
  the build would put generated, hashed files into every change. Instead a
  build tag chooses: with `webui` the build is embedded, without it a
  committed page that says the interface is not built in. A placeholder
  replaced in place before the release build was set aside: it would change
  a tracked file during the build and make the tree dirty.
- **Unknown addresses.** Answering `index.html` with 200 for every address
  is the usual single-page setup, but it would answer `/metrics` or a typo
  as a page with success. The hub answers 200 for the addresses of the
  screens and 404 with the same page for everything else; the screens'
  first segments are listed in the handler and a test compares them with
  the routes of the interface.
- **Compression.** The standard library's gzip, applied once to each text
  file at start, rather than a compression module or Brotli, which the
  standard library does not have.

## Decision

- The production build is embedded with `embed` in package `web` under the
  build tag `webui`; without the tag the binary carries a page that says the
  interface is not built in. The hub logs at start which of the two it has.
  `make build`, the release build and the image build the interface first
  and pass the tag; a check of the binary
  (`build/interface-check.sh`) fails each of them when it holds the page
  instead of the interface it was meant to carry.
- The public listener serves the interface on every path outside `/api` and
  `/auth`, from the API's own origin. Paths under `/api` and `/auth` keep
  their answers, judged by the decoded path (a slash sent as `%2F` too): an
  unknown one is problem details, never a page.
- Hashed assets are cached for a year, `index.html` never, other files with
  revalidation. Text files are sent with gzip when the browser accepts it.
- Every response of the interface carries a content security policy of the
  hub's own origin only, with no inline script, no remote origin and
  Trusted Types required, plus `nosniff`, `no-referrer`, frame denial and
  same-origin opener and resource policies. `nosniff` is set by the hub on
  every response of the public listener, the API's and sign-in's too,
  since the origin now runs script. The development server sends
  the same headers through the same handler, so the smoke test runs under
  them; a second smoke test runs against the binary itself.

## Consequences

- No Go module is added. `go build ./...` on a fresh clone works without
  Node, and the hub it builds says it has no interface.
- The release build and `make release-reproducible` need Node, and the
  embedded interface is part of what is proven reproducible. The SBOMs list
  the Go modules only; the JavaScript packages compiled into the interface
  are not in them.
- Serving from the API's origin means the interface's script runs with the
  session cookie's authority. The content security policy is what limits
  injected script; the cross-site protection of requests that change
  something applies to the interface's paths as to every other.
- The interface has no sign-in button and cannot tell "not signed in" from
  "not allowed": the contract has no operation that says who is signed in.
- The hub sets no `Strict-Transport-Security`: TLS often ends in a proxy in
  front of it, which decides that.
