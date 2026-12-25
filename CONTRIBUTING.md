# Contributing

Bug reports, questions and pull requests are welcome.

## Reporting

- **Bugs:** open an issue with the bug report form. Include the minosd
  version (`minosd --version`, `minosctl version`), the Talos and
  Kubernetes versions of the cluster, how the hub runs (binary, container,
  Helm chart; SQLite or PostgreSQL), and what the hub's and the agent's
  logs say. Leave out tokens, keys, kubeconfigs, talosconfigs and machine
  configurations.
- **Security issues:** do not open a public issue. Use **Security → Report
  a vulnerability** on GitHub, which reaches the maintainers privately; see
  [SECURITY.md](SECURITY.md).

## Changes

- Branch from `main`, keep the change small, and open a pull request. One
  change per pull request: a fix, or one feature, with its tests and its
  documentation.
- Pull requests are merged by rebase, so that `main` stays linear and every
  commit on it is one you wrote. Keep each commit whole: it builds and its
  checks pass.
- Every capability is an API operation first. A change to the API is a
  change to the TypeSpec sources in `api/`, with the generated
  `api/openapi.yaml` and the code generated from it (`make api-gen`,
  `make web-gen`) committed beside it; the web interface and `minosctl`
  call only what that file describes ([the API contract](api/README.md)).
- Add a line to the **Unreleased** section of [CHANGELOG.md](CHANGELOG.md).
  If people have to do anything when they upgrade, say so under its
  **Upgrade notes**.
- Every release upgrades in place from the previous one.
- A limit is written into the documentation, in
  [docs/limits.md](docs/limits.md) and on the page it concerns, not left
  in a TODO comment.

## Checks

Everything runs through `make`. `make check` runs every check that CI runs
on a pull request. It works on Linux and macOS, on x86_64 and arm64. It
needs:

- GNU Make, and Go: the go command fetches the exact toolchain that
  `go.mod` names;
- Node.js 22.22.2 or a later 22.x, 24.15.0 or a later 24.x, or 26.0.0 or
  later, with npm;
- curl, tar, and `sha256sum` or `shasum`;
- a C compiler, for the tests with the race detector;
- Docker, for the store's tests against PostgreSQL and the sign-in tests
  against Dex.

The first run downloads the pinned tools into `.tools/`, each checked
against its checksum, the interface's packages from
`web/package-lock.json`, and the headless Chromium that Playwright pins.

`make check` is five groups, each a target that also runs alone:
`check-contract` (the API contract and its gates, the lint of the
workflows, the links of the docs, the chart), `check-go` (format, vet, the
tests under the race detector and `make test-norace`, the generated code,
govulncheck), `check-stores` (PostgreSQL and Dex in containers),
`check-web` (the interface) and `check-hub` (the hub binary with the
interface embedded). CI runs them as parallel jobs, only the groups a pull
request's changed paths need (`tools/ci-changes.sh`, tested by
`make ci-changes-test`), and reports one result, "checks passed". In CI,
`check-go` is itself split: `check-go-static` in one job and its tests in
shards, `make check-go-shard SHARD=I/N`, which `tools/go-shard.sh` fills
from the package times in `tools/go-shard-weights.txt` (`make go-shard-test`
proves that every package runs in exactly one shard). CI runs
on pull requests and on the entries of the merge queue, which rebases a
branch on `main` and checks the tree that merges; the race shards run
there only, unless the change is of `go.mod` or `go.sum`, and `make
check-stores` and `make release-reproducible` too unless the change is about
them. The tests run once, under the race detector;
`make test-norace` runs, without it, the tests behind a build tag and the
tests whose bounds of memory or time hold only without it.

The parts you will run most often:

```sh
make check                          # everything CI runs
make check-go                       # one group of it (also check-contract, check-stores, check-web, check-hub)
make check-go-shard SHARD=2/5       # one shard of check-go's tests, as a CI job runs it
make test                           # go test ./... and the tagged test packages, without the race detector (not part of check)
make test-one PKG=./internal/x RUN=TestName    # one test by its exact name
make test-pkg PKG=./internal/x      # every test of one package
make build                          # the hub without cgo, with the interface embedded
make fmt-check vet race             # gofmt, go vet, the tests with the race detector
make api-gen                        # regenerate the OpenAPI file and the Go server and client from api/*.tsp
make web-gen                        # regenerate the interface's typed client from the OpenAPI file
make api-check api-lint api-breaking    # the contract matches TypeSpec, lints, has no breaking change
make store-gen store-check          # the store's generated code
make web-check web-build            # the interface: types, lint, unit tests; the production build
make web-budget web-smoke           # the interface's size budget; the screens in a headless browser
make chart-check                    # the Helm chart, rendered and checked
make docs-links                     # every relative link and #anchor in the Markdown files
make vulncheck                      # govulncheck on the code
make release-snapshot               # the binaries, archives, checksums and SBOMs into dist/, nothing published
```

The stand tests run attach, detach and the manage mode on real Talos
clusters made for the purpose. They are not part of `make check`; the
targets `stand-check`, `stand-e2e` and `stand-e2e-apply` in the
[Makefile](Makefile) say what each needs.
CI runs `stand-e2e` every night on a cluster in Docker of each supported
Talos line (`build/stand/ci.sh`), and longer runs of it once a week; any of
them can be started by hand on a branch. A cluster in Docker reboots no
machine and has no link to cut, so upgrades of Talos and a change that is
rolled back because its machine is cut off are run on virtual machines only.

- **Tests for every change.** A change in behaviour comes with a test that
  fails without it.
- **Make sure a new check can fail.** Break the code it guards, see it go
  red, then trust it.
- **The expected value comes from outside the code under test:** from the
  requirement, from what Talos or Kubernetes does, or counted by hand.
- **An existing test is not weakened silently.** Removing or skipping one,
  or making it ask less, needs its reason in the pull request.

## Commit messages

- In English. The subject says what is true after the change, as a
  statement, not an instruction: "The hub refuses an intent with key
  material in a comment", not "Fix intent check".
- The body says why: what was wrong or missing, and what was weighed.
- No trailers that credit tools or generated content.

## Decisions

A decision that shapes minosd gets a short record in
[docs/adr](docs/adr/README.md), in the same pull request as the change it
governs. A record is named `NNNN-short-title.md` and holds:

- `# NNNN. Title` and a line `Date:` with the day it was decided;
- **Context**, **Decision** and **Consequences**, each short.

A later decision does not edit an earlier record silently: it adds a
`Later:` paragraph to the earlier one, or a new record that supersedes it,
and the table in `docs/adr/README.md`, which holds each record's status,
says so.

## Documentation

| Path | What |
|---|---|
| [README.md](README.md) | What minosd is, its status and its main limits |
| [docs/](docs/) | The documentation for the people who run the clusters |
| [docs/limits.md](docs/limits.md) | Every stated limit, in one place |
| [docs/adr](docs/adr/README.md) | Why minosd is built the way it is |
| [docs/dependencies.md](docs/dependencies.md) | Every dependency, with its licence and health |
| [api/README.md](api/README.md) | The API contract and its gates |
| [web/README.md](web/README.md) | The web interface and its checks |
| [CHANGELOG.md](CHANGELOG.md) | Changes and upgrade notes of every release |
| [SECURITY.md](SECURITY.md) | How to report a vulnerability, and what the design relies on |

The pages are plain Markdown so that a site can render them from a
release tag as they are: the first line is the page's `# ` title, there is
no front matter, links between pages are relative, and images are files in
the repository. The order of the pages is the table in the README. Every
page has a word cap (`make docs-words`); the quickstart is run as written
by `make quickstart-test`.

## Dependencies

A new dependency is proposed in its pull request with its licence and its
health (releases and commits in the last months, use beyond one vendor,
more than one maintainer, no paid tier the feature depends on), recorded in
[docs/dependencies.md](docs/dependencies.md). The version chosen is at
least two weeks old, except a security release of a line already in use.
Every version is pinned.

## Licence

minosd is licensed under the [Apache License 2.0](LICENSE). There is no
contributor licence agreement: by contributing you agree that your work is
licensed under the same licence, and it stays open under it.
