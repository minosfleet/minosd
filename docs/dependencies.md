# Dependencies

Every dependency is listed here with its licence and its health before it
is added. A version is at least two weeks old when it is chosen, except a
security release of a line we already use. Health was read on 2026-11-21
from the project's repository, its releases and the package registry.

## Build tools

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| Go toolchain | go1.27.4 (2026-11-10) | BSD-3-Clause | Builds everything; named in `go.mod` | Security release of 1.27 (fixes in the go command, the compiler, the linker and `net/http`), taken before it is two weeks old for that reason. Supported until two newer major releases exist. |
| `github.com/pelletier/go-toml/v2` | v2.4.3 (2026-07-05) | MIT | Parses a CRI configuration fragment of the intent so that the manage mode applies only one of reviewed keys (agent) | Used by containerd itself; 2,000 stars, last push 2026-08; one advisory (unbounded recursion), fixed in this version; fragments are bounded to 4 KiB before parsing. Mostly one maintainer, with regular outside contributors. |
| `@typespec/compiler`, `http`, `openapi`, `openapi3`, `json-schema` | 1.18.0 (2026-11-11) | MIT | Describe the API in TypeSpec and emit the OpenAPI 3.1 document | Monthly releases; many active maintainers, all at one company (Microsoft). No paid tier. Its copies of `undici` and the language server packages are described below the table. |
| `@typespec/rest`, `versioning`, `streams`, `events`, `sse` | 0.88.0 (2026-11-11) | MIT | Optional peer libraries of the emitter (`versioning`, `streams`, `events`, `sse`), pinned so that npm resolves exact versions instead of whatever matches a range. `rest` is a development dependency of the emitter only. The contract imports none of the five: the event stream is described without `sse`, because OpenAPI 3.1 cannot carry its typed events. Pre-1.0 line | Same project and maintainers as above. |
| `@redocly/cli` | 2.77.0 (2026-11-09) | MIT | Lints the OpenAPI document with our own small ruleset | Releases every few days; six or more active committers. The company sells a hosted platform; the command-line linter we use is free and open. **Sends usage telemetry to the vendor by default** (the command, its arguments, the Node version, CI variables, an anonymous id) and checks for a newer version. Both are switched off: `telemetry: "off"` in `api/redocly.yaml`, which `make api-lint` requires, and `REDOCLY_TELEMETRY=off` and `REDOCLY_SUPPRESS_UPDATE_NOTICE=true` in the `Makefile`. |
| `oapi-codegen` | v2.8.2 (2026-10-31) | Apache-2.0 | Generates the Go server (models, standard library router, typed handlers) and client from the OpenAPI document; a `tool` in `go.mod` | Two maintainers, frequent releases, fast security fixes (v2.8.1 and v2.8.2 are security releases). OpenAPI 3.1 support is marked "initial". Used by more than 2,000 modules. |
| `oasdiff` | v1.36.0 (2026-11-07) | Apache-2.0 | Detects breaking changes between two versions of the OpenAPI document; a `tool` in `go.mod` | Weekly releases, used in the CI of several large projects. **Effectively one maintainer**: one person wrote almost all commits of the last three months. |
| `protoc` | 36.2 (2026-09-17) | BSD-3-Clause | Compiles `proto/` for the two Go generators below. A release archive, downloaded by `make proto-gen` and `make proto-check` and checked against the sha256 pinned in the `Makefile` for each platform, then unpacked by `tools/unpackzip`, so that the build needs no `unzip` | The protobuf compiler of Google; a release every few weeks, many maintainers at one company, used everywhere protobuf is. 37.0 is still a release candidate (rc3 of 2026-11-12). The pinned checksums equal the digests GitHub publishes for the four archives (read 2026-11-23). |
| `protoc-gen-go` | v1.36.12 (2026-08-10), part of `google.golang.org/protobuf` | BSD-3-Clause | Generates the Go messages of the agent link; a `tool` in `go.mod` | Same module as the runtime below. |
| `protoc-gen-connect-go` | v1.21.1 (2026-10-14), part of `connectrpc.com/connect` | Apache-2.0 | Generates the Go client and handler of the agent link; a `tool` in `go.mod` | Same module as the runtime below. |
| `govulncheck` (`golang.org/x/vuln`) | v1.9.0 (2026-10-11) | BSD-3-Clause | `make vulncheck`: fails when the code calls a function with a known vulnerability; a `tool` in `go.mod` | Read on 2026-11-22. Maintained by the Go team, a release every month (v1.6.0 to v1.10.0, July to November 2026). The tool itself is quiet: 23 commits in the last twelve months, 16 of them automatic updates of its `golang.org/x` modules, the rest by five people. v1.10.0 (2026-11-17) was too new; it changes only those module versions and would raise `golang.org/x/tools` to v0.53.0. v1.9.0 needs the versions of `golang.org/x/tools`, `mod`, `sync` and `sys` that `go.mod` already has; it adds `golang.org/x/telemetry` (BSD-3-Clause), which it calls without uploading, so counters stay on the machine unless its user has switched Go telemetry on. Neither module is linked into a shipped command. |

`@typespec/openapi3` 1.18.0 depends on `@scalar/json-magic` `^0.17.0`,
which pins the HTTP client `undici` at exactly 8.12.3 (2026-10-19, MIT);
`@scalar/openapi-parser` brings a second copy, `undici` 8.13.1. Neither has
a published advisory (`npm audit`, 2026-11-25). The override that raised
the `undici` 7.24.4 of `@scalar/json-magic` 0.13.5 under 1.17.0 is gone,
because nothing in the tree depends on that copy any more. As before, `tsp
compile` does not load `undici`; only the `tsp-openapi3` converter, which
no target runs, can reach it.

`@typespec/compiler` 1.18.0 asks for `vscode-languageserver` `^11.0.0`. The
lock file holds 11.0.0 (2026-10-22) and the protocol packages it pins,
because 11.0.1 (2026-11-21) was not two weeks old when the compiler was
raised. They implement the editor's language server; the compiler's entry
module imports them, so `tsp compile` loads them without running a server.

### Known vulnerabilities

`make vulncheck`, part of `make check`, runs `govulncheck` on the code. It
exists because the dependency bot does not raise every module: gRPC and the
COSI runtime follow the Talos machinery, and their version updates are
raised only with it (see `.github/dependabot.yml`). The bot's security
updates for them still come ([ADR-0032](adr/0032-dependency-updates.md)), but
only for advisories in GitHub's database; the gate also covers a
vulnerability that waits for a machinery release, and reports only what the
code calls. It covers any other module, and the standard library of the
pinned toolchain, in the same way.

- Three scans, without test files. The code in source mode, `./...` with
  the build tags of what ships (none). The development tools in source
  mode under their own tags: the allow-list generator of the newest Talos
  line (`devtool`) and the interface's development server (`devserver`).
  The allow-list generator of the Talos 1.13 line, which is built with its
  own module file, built and scanned as a binary: source mode cannot take
  `-modfile`. A binary scan reports the vulnerable functions linked in,
  without call traces. That module file names the 1.13 machinery and the
  dependency bot does not read it, so this scan is the only automatic
  watch on its modules.
- It fails only when the code calls a function with a known vulnerability
  (govulncheck exits 3), and on any error (exit 1, or 2 for a usage error),
  because then it could not tell. A vulnerability in a package that is
  imported but whose vulnerable functions are not called, or in a module
  that is only required, is counted in its summary and does not fail. On
  2026-11-22 there were three of the last kind: GO-2026-6866 and
  GO-2026-6860 in `golang.org/x/net` v0.61.0 (its `html` package), and
  GO-2026-5932 in `golang.org/x/crypto` v0.58.0 (its `openpgp` package).
  All three are fixed by `golang.org/x/net` v0.62.0 and `golang.org/x/crypto`
  v0.59.0, in `go.mod` since 2026-12-02.
- Before the scans it checks that it can still fail, in both modes: a
  scratch module in `tmp/_vuln/canary`, outside the module's packages,
  calls `golang.org/x/text/language.Parse` of v0.3.5 (GO-2021-0113, fixed
  in v0.3.7), and the target stops unless govulncheck reports exactly that
  with exit code 3, once on its source and once on the binary built from it.
- It needs the Go vulnerability database at `https://vuln.go.dev`, run by
  the Go team like the module proxy and the checksum database the go
  command already uses. It downloads the database's index and then the
  entries of the vulnerabilities not fixed in the module versions in use: no
  request names a module path, but the set of entries it asks for tells
  `vuln.go.dev` something about which modules and versions those are. It is
  the one check that tells a third party anything. Without network access
  govulncheck exits 1 ("fetching vulnerabilities: ...") and the target
  fails; it does not pass silently. To run it offline, download
  `https://vuln.go.dev/vulndb.zip` (3.6 MB on 2026-11-22) beforehand, unpack
  it, and pass `VULNCHECK_DB=file:///<that directory>`. The database is not
  all it needs: the go command builds govulncheck, the canary (with
  `golang.org/x/text` v0.3.5) and the 1.13 generator from the module cache,
  with the pinned toolchain. Run `make vulncheck` once with network access
  to fill the cache, then offline with `GOPROXY=off` as well; on an empty
  cache it fails with a download error before it reads the database.
- A vulnerability published after a commit is seen on the next run of
  `make check`: the gate reads the database as it is on that day, so the
  same commit can pass one day and fail the next.

## Continuous integration

The GitHub Actions are pinned by full commit hash, with the release in a
comment. The two workflow linters are release archives, downloaded by `make
ci-lint` and checked against the sha256 pinned in the `Makefile` for each
platform; they are not in `go.mod`, because actionlint needs a version of
`go.yaml.in/yaml/v4` that the module graph of the code does not allow.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `actions/checkout` | v7.0.1 (2026-07-20) | MIT | Checks out the repository in CI | Maintained by GitHub; the action every workflow uses. |
| `actions/setup-go` | v7.0.0 (2026-07-16) | MIT | Installs the Go toolchain named in `go.mod`, and caches modules | Maintained by GitHub. v7.1.0 (2026-11-17) was too new when chosen. |
| `actions/setup-node` | v7.1.0 (2026-10-08) | MIT | Installs Node.js for the TypeSpec and Redocly tools and for the interface, which the checks and the release build | Maintained by GitHub. Its package-manager cache is switched off. |
| `actions/upload-artifact` | v7.0.2 (2026-10-07) | MIT | Keeps the log of `make stand-ci` from the workflow `stand`, and nothing else | Maintained by GitHub. v7.0.2 changed only retries on rate limiting. |
| actionlint | 1.7.12 (2026-03-30) | MIT | Checks the syntax, expressions and types of the workflows | Widely used. **Effectively one maintainer**, who wrote most commits of 2026; the last release is of 2026-03-30 and the last commit of 2026-04-19, so it is quiet now. |
| zizmor | 1.32.0 (2026-11-02) | MIT | Audits the workflows and the Dependabot settings for security problems; run offline | Releases every few weeks. One main maintainer with several regular contributors. |

Node.js in CI is pinned to an exact release of the 26 long-term support
line, 26.13.0 (2026-10-28), in `.github/workflows/ci.yml` and
`.github/workflows/release.yml`: the release build compiles the interface
into `minosd`. 26.13.1
(2026-11-10) is a security release; most of its fixes are in the TLS and
HTTP/2 servers and the permission model, which the checks do not use, and
the rest concern TLS session resumption, SNI changes and agent key
isolation, which one `npm ci` from the public registry does not rely on. It
therefore waits until it is two weeks old (2026-11-24). Dependabot updates the actions, the Go
modules and the Node tools; it does not update the linters, whose versions
and checksums are in the `Makefile`, or the Node.js release: those are
raised by hand.

zizmor runs offline, locally and in CI alike, so its online audits do not
run: a version comment that does not match the pinned commit, or a commit
that does not exist in the action's repository, passes `make ci-lint`. A
commit that does not exist fails the CI run when the action is fetched; a
wrong version comment is caught only by reading it.

## Model checking

The protocol model of the agent link
([README-link-protocol.md](design/README-link-protocol.md)) is checked by
`make model-check` and `make model-check-mutants`. Neither tool is linked
into the binary or shipped, and
Java is not installed on the host. Health was read on 2026-11-22.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| TLA+ tools (`tla2tools.jar`: the parser and the TLC model checker) | v1.7.4 (2024-08-05) | MIT | Checks the model exhaustively within its bounds | The latest stable release; the project is active (last commit 2026-11-19, more than 50 contributors). v1.8.0 is a pre-release that every commit rebuilds under the same tag, so it cannot be pinned by tag and is not used. The release has no published checksum: the sha256 pinned in `docs/design/link-protocol.mk` is of the file downloaded on 2026-11-22, and `make model-check` holds the file against it on every run, a cached copy included. Known issues that touch our use: with several workers the reported depth of a search can be too low (issue 45), so depths are indicative; symmetry sets can give false liveness violations (issue 644) and are not used. |
| `eclipse-temurin` container image | `21.0.13_9-jre-alpine-3.24` (image of 2026-11-05; Temurin 21.0.13+9 of 2026-10-20) | GPL-2.0 with the Classpath Exception (the Java runtime); the packages of Alpine Linux 3.24 under their own licences | Runs TLC: the tools need Java 11 or later | A Docker official image, built by the Eclipse Adoptium project; Java 21 is a long-term support line with quarterly security releases. Pinned in `docs/design/link-protocol.mk` by the digest of the multi-platform index (amd64 and arm64). A newer build of the same tag family, 21.0.13.1_2 of 2026-11-20, was two days old when this one was chosen; what it fixes was not read. The container runs without a network and reads only the model. |

Dependabot does not update these two: the version and checksum of the jar
and the digest of the image are in `docs/design/link-protocol.mk`, which
the `Makefile` includes, and are raised by hand.

## Linked into the binary

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `github.com/oapi-codegen/runtime` | v1.9.0 (2026-11-10) | Apache-2.0 | Helpers the generated code calls (parameter binding, body binding) | Same maintainers as oapi-codegen. v1.8.0 or later is needed for the fix of GHSA-q4jc-cx6x-3rqw. v1.9.0 removes the `strictmiddleware` packages, which code from oapi-codegen v2.7.0 or later never imports (ours is v2.8.2), adds a replaceable JSON codec whose default stays `encoding/json`, and fixes label and matrix path parameters that contain the style's delimiter. |
| `github.com/oapi-codegen/nethttp-middleware` | v1.3.1 (2026-10-23) | Apache-2.0 | Validates every request against the OpenAPI document before it reaches a handler | Same maintainers as oapi-codegen. v1.3.1 or later is needed for the same fix. |
| `github.com/getkin/kin-openapi` | v0.153.0 (2026-11-07) | MIT | Loads the OpenAPI document and validates requests (server) and responses (tests) against it | **Effectively one maintainer.** 15 published advisories, mostly crashes and denial of service in request validation; the newest was fixed in v0.150.0. Used by oapi-codegen, oasdiff and many others. Validation of untrusted input runs through it, so it is pinned and watched closely. |
| `connectrpc.com/connect` | v1.21.1 (2026-10-14) | Apache-2.0 | The agent link: typed unary calls from the agent to the hub in the Connect protocol, served by `net/http`. Linked into the hub and into the agent's client | Versions and dates read from the module proxy on 2026-11-23: v1.21.1 is the newest release of the v1 line. The rest was read on 2026-11-22 and not re-read: six maintainers, five of them at one company (Buf) and one elsewhere; one person wrote most commits of the last three months; it is in the module files of Teleport and Zarf, among others (how they use it was not looked at); no published advisory (OSV); the v2 line (v2.0.2, 2026-10-21) is a new Go API over the same protocol, and v1 is stated to stay supported. **Known issue at this version:** after a compressed message passes the read limit the library keeps expanding it, and it keeps reading a Connect unary body that does not end (fixed in v2.0.2 only). The link therefore takes no compressed request, one content type, and cuts every body at a hard cap of its own before the library reads it; `TestTheLinkTakesOneFormOfRequest` holds the form, and `TestABodyIsCutAtTheCapByTheLinkItself` the cap with the library out of the way. |
| `google.golang.org/protobuf` | v1.36.12 (2026-08-10) | BSD-3-Clause | Messages of the agent link. It was linked before, through the trace exporter; the link now imports it directly | The Go protobuf runtime of Google; several maintainers at one company, used by nearly every Go project that speaks protobuf. v1.37.0 is still a release candidate (module proxy, 2026-11-23). No advisory affected this version on 2026-11-22 (OSV; not re-read). |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.3 (2026-08-06) | Apache-2.0 | Was linked already as the request validator's JSON Schema 2020-12 validator; the hub now also calls it to read a text's documents against the configuration schema of a Talos line (the validation of an intent's text) | Read on 2026-11-27: 1,299 stars, ten contributors with one dominant author; the Talos machinery module requires the same version for its own schema test. One maintainer in practice, recorded as for the Talos libraries: it is the validator Talos itself uses on that schema. No published advisory (GitHub). The compiler is given a loader that refuses every reference, so it reads neither files nor the network. |
| Talos configuration schemas, `internal/intent/validate/schemas/` | of Talos v1.13.12 (2026-10-21) and of the machinery module v1.14.5 (2026-10-26) | MPL-2.0 | Embedded in the hub: the schema of each supported line, against which a text's documents are read. Copied unchanged, with the licence and its notice next to them and their digests checked by a test | As the machinery. Byte-identical across the patch releases of a line (read at v1.13.12, v1.13.13, v1.14.5 and v1.14.7). |

Indirect modules linked in, through the first three above: `gorilla/mux` v1.8.1
(BSD-3-Clause; the router of the request validator; its last release is of
2023-10-18, and the project was archived in 2022 and taken over by new
maintainers in 2023, so it is maintained but barely changes), `go-openapi/jsonpointer`
v1.0.2 (Apache-2.0), `google/uuid` v1.6.0 (BSD-3-Clause),
`apapsch/go-jsonmerge/v2` v2.0.0 (MIT), `go.yaml.in/yaml/v4` v4.0.0
(Apache-2.0 and MIT), `golang.org/x/text` v0.44.0 (BSD-3-Clause).

The tools in `go.mod` share one module graph with the code, so they can
raise the version of a shared module (for example `golang.org/x/tools`
v0.51.0 and `golang.org/x/sys` v0.49.0 come from them). Only what the code
imports is linked into the binary.

## The hub: store, sign-in, metrics, traces

Read on 2026-11-22. "Commits" counts those of the three months before that
day and their authors, from the project's repository.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `modernc.org/sqlite` | v1.62.0 (2026-11-07) | BSD-3-Clause; SQLite itself is public domain | The SQLite driver of the store, without cgo | About 100 commits by 8 authors, two of them with almost all. Releases every week or two, a written security policy and threat model. Each release pins one version of `modernc.org/libc` (here v1.80.1) that the importing module must pin too. v1.61.0 changed how a statement waits for a lock (it now stops when its context ends); the next raise of the pin is read against the changelog first. |
| `github.com/pressly/goose/v3` | v3.29.0 (2026-10-11) | MIT | Applies the embedded SQL migrations of the store | 29 commits by 13 authors, more than half by one. v3.30.0 and v3.30.1 (2026-11-10, 2026-11-12) are held although they are old enough: neither fixes a vulnerability, v3.30.1's lock fix does not concern a program that migrates once at start, and both require `google.golang.org/grpc` v1.85.0 and a `golang.org/x/exp` that requires an untagged `golang.org/x/tools`, so taking them would raise gRPC apart from the machinery and put a pseudo-version into `go.mod` (read 2026-12-02 with `go mod graph`). v3.29.0 requires gRPC v1.84.0, which is why `go.mod` has that version. Only its core is linked: the drivers of other databases are in its module graph and not in the binary. |
| `sqlc` | v1.31.1 (2026-04-22) | MIT | Generates the Go code of the store's SQL queries; a build tool, fetched by `make store-gen` and `make store-check` as a release archive checked against a pinned sha256 | 43 commits by 3 authors, **one of them with almost all**; the last release is seven months old. The generated code is committed and compared with the tree, so the tool is not needed to build. Whether it makes a network request while generating has not been tested. |
| `github.com/coreos/go-oidc/v3` | v3.21.0 (2026-09-01) | Apache-2.0 | Discovery of the identity provider and verification of ID tokens | Small and quiet: one commit in three months, no published advisory. The usual library for this in Go. |
| `golang.org/x/oauth2` | v0.38.0 (2026-11-06) | BSD-3-Clause | The authorization code exchange with PKCE | Maintained by the Go team. Its last advisory was fixed in v0.27.0. |
| `golang.org/x/time` (`rate`) | v0.16.0 (2026-08-19) | BSD-3-Clause | Limits fetches of attach links per source address | Maintained by the Go team; the token bucket that `k8s.io/client-go` already linked into the agent (v0.15.0, 2026-02-11, raised with it). `make vulncheck` reports nothing for it. A small, quiet package: two releases in 2026 (read with `go list -m -json`, 2026-11-25). |
| `github.com/go-jose/go-jose/v4` | v4.1.9 (2026-11-05) | Apache-2.0 | Parses and verifies the ID token and the provider's keys, under go-oidc; signs ID tokens in the tests | 32 commits by 10 authors. go-oidc asks for v4.1.4 only; **v4.1.5 and v4.1.6 fix three advisories about parsing untrusted tokens and keys** (GHSA-vvm8-gf78-28g4, GHSA-4w3g-jfj2-cw2q, GHSA-mgcc-cww5-fp2q), which is what the hub does with them, and v4.1.9 fixes a regression of v4.1.5, so v4.1.9 is pinned. |
| `github.com/prometheus/client_golang` | v1.25.0 (2026-10-08) | Apache-2.0 | The metrics and `/metrics` | 100 or more commits by 19 authors. Needs Go 1.26 or later. |
| `go.opentelemetry.io/otel`, `otel/sdk`, `otel/trace`, `otel/exporters/otlp/otlptrace/otlptracehttp` | v1.47.0 (2026-10-02) | Apache-2.0 | Traces over OTLP/HTTP, off unless an endpoint is set | 100 or more commits by 19 authors. v1.47.0 fixes GHSA-q7gw-24fr-5p69. The exporter links `google.golang.org/grpc` and protobuf for its message types, also while traces are off. |
| `github.com/jackc/pgx/v5` (`stdlib`, under `database/sql`) | v5.13.0 (2026-11-11) | MIT | The PostgreSQL driver of the store ([ADR-0049](adr/0049-postgresql-store.md)) | Read 2026-11-22: 141 commits by 36 authors in three months, **87 of them by its author**, who also makes every release; about 14,400 stars; the driver most Go programs that use PostgreSQL import. v5.12.0 fixes GHSA-j38q-h3ph-jjpq (SQL injection in simple-protocol batches; the store sends no batches) and GHSA-95fj-3fxw-g62g (`require_auth` bypass). v5.13.0 (taken 2026-12-02) fixes GHSA-w9rp-vfrh-q8vv (low: `Rows.Values` panics on a malformed reply of the server), in a method that the `database/sql` adapter does not call (it reads `RawValues`). It also stops `database/sql` from repeating a statement after a connection broke mid-reply; the store's writes run in transactions, which are not repeated. Its client certificates set with `sslcert` and `sslkey` are now read again for each new connection; the store sets no `TLSConfig` of its own, so nothing overrides that. |

Indirect modules these link into the binary, with the licence each one's
licence file states: `modernc.org/libc`, `modernc.org/mathutil`,
`modernc.org/memory` (BSD-3-Clause), `github.com/dustin/go-humanize`,
`github.com/mattn/go-isatty`, `github.com/ncruces/go-strftime` (MIT),
`github.com/remyoudompheng/bigfft` (BSD-3-Clause),
`github.com/mfridman/interpolate`, `go.uber.org/multierr` (MIT),
`github.com/sethvargo/go-retry` (Apache-2.0), `github.com/beorn7/perks`,
`github.com/cespare/xxhash/v2` (MIT), `github.com/munnerz/goautoneg`
(BSD-3-Clause), `github.com/prometheus/client_model`,
`github.com/prometheus/common` (Apache-2.0), `github.com/go-logr/logr`,
`github.com/go-logr/stdr`, `go.opentelemetry.io/auto/sdk`,
`go.opentelemetry.io/otel/log`, `go.opentelemetry.io/otel/metric`,
`go.opentelemetry.io/proto/otlp` (Apache-2.0),
`github.com/cenkalti/backoff/v5` (MIT),
`github.com/grpc-ecosystem/grpc-gateway/v2` (BSD-3-Clause),
`google.golang.org/grpc`, `google.golang.org/genproto/googleapis/api` and
`rpc` (Apache-2.0), `google.golang.org/protobuf`, `golang.org/x/net`,
`golang.org/x/sync`, `golang.org/x/sys` (BSD-3-Clause). The whole binary
links 51 modules; `go version -m` on it lists them.

pgx links three more modules of its author, all MIT:
`github.com/jackc/pgpassfile` v1.0.0, `github.com/jackc/pgservicefile`
(a commit of 2024-06-06) and `github.com/jackc/puddle/v2` v2.2.3 (the
connection pool of pgx, linked because the `database/sql` adapter can open
a pool too); with them the binary links 55 modules (2026-11-22).

`make store-postgres-test` (part of `make check`) runs the store's tests
against a server in a container:

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| PostgreSQL, the Docker official image `postgres:18.6-trixie` | 18.6 (2026-08-13), index `sha256:e3d24f6906d0…` (the tag's digest on 2026-11-06) | PostgreSQL License; the Debian packages in it under their own licences | The server the store's suite runs against. Not shipped: the hub runs against the user's own server | The PostgreSQL Global Development Group; a minor release every three months, each major line supported for five years. 18.7 (2026-11-12) was too new; its security fixes concern a server that people other than the test connect to, which this one is not (it listens on 127.0.0.1 for one run). 19.0 (2026-11-19) was too new. Pinned by the digest of its multi-platform index, raised by hand. |

The Node tools, installed with `npm ci` from `api/package-lock.json`, are 98
packages, all from the npm registry with integrity hashes. Their licences,
from the lock file: MIT (80), ISC (11), BlueOak-1.0.0 (4: `chownr`,
`minipass`, `tar`, `yallist`), BSD-3-Clause (1), Apache-2.0 (1), MIT or
CC0-1.0 (1). They are build tools and are not shipped.

## Packaging

Read on 2026-11-22. The three tools are release archives downloaded by the
`Makefile` into `.tools/` and checked against the sha256 of the release's
own checksum file for each of the four platforms; they are not in `go.mod`.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| Helm | v4.3.1 (2026-10-15) | Apache-2.0 | Lints and renders the chart (`make chart-check`), installs it on a stand; packages the chart of a release and pushes it to ghcr.io (`build/release/images.sh`) | CNCF graduated project, many maintainers from several companies. v4.3.2 (2026-11-13) was too new when chosen. Runs with its configuration, cache and data under `.tools/helm-home`, never the user's. |
| kubeconform | v0.8.0 (2026-06-04) | Apache-2.0 | Validates every manifest the chart renders against the Kubernetes schemas, strictly | Widely used. **Effectively one maintainer**, and no commit since 2026-06-13: quiet. |
| Kubernetes JSON schemas (`yannh/kubernetes-json-schema`) | commit `c416d7b` (2026-11-07) | Apache-2.0 | The schemas kubeconform reads, downloaded at that commit only, never from the moving branch | Generated from the Kubernetes OpenAPI by the kubeconform maintainer, updated several times a week. |
| ko | v0.19.1 (2026-06-29) | Apache-2.0 | Builds the hub's image and the agent's two images from the Go source without a Dockerfile or a Docker daemon (`make image-build`), and pushes them in the release (`build/release/images.sh`); chosen by a trial against `docker buildx` ([ADR-0029](adr/0029-image-and-chart.md)) | CNCF sandbox project. Two releases in 2026; seven commit authors since 2026-08-22, most changes by its long-standing maintainers and Dependabot. A fix that serialises concurrent writes to one OCI layout (2026-10-09) is not released yet; the build writes one image at a time. |

The image is built on one base image:

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| distroless `static-debian13:nonroot` (`gcr.io/distroless`) | index `sha256:25ac8f0c3b23…` (the tag's digest on 2026-11-02) | Apache-2.0; the Debian packages in it under their own licences | Base of the image: CA certificates, time zone data, `/etc/passwd` with the user 65532; no shell | Maintained by Google, rebuilt whenever a Debian package in it changes. Pinned by the digest of its multi-platform index, raised by hand. |

The chart test on a stand (`make chart-test-stand`, not in CI) also runs:

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| distribution (the `registry` image) | 3.1.2, index `sha256:82f6ff4a7f98…` (built 2026-11-05) | Apache-2.0 | A registry that lives for the test only, so that the stand's nodes can pull the image without a remote registry: of the hub in `make chart-test-stand`, of the agent in `make stand-e2e`; the registry `make release-images-rehearse` pushes a release's images and chart to | CNCF project, maintained by several companies. |
| BusyBox, the Docker official image `busybox:1.37.0` | 1.37.0 (2024-09-26), index `sha256:a7dbc319b143…` (the tag's digest on 2026-12-07) | GPL-2.0 | `nslookup` in a short-lived pod of `make stand-e2e-dns`, which shows that the cluster's DNS is really down while the test runs; pulled by the stand's nodes, removed from them after the run, never linked or shipped | A long-lived project with releases since 1999; the Docker official image is rebuilt by Docker's official-images team. Pinned by the digest of its multi-platform index, raised by hand. |

## The agent's observation

Health was read on 2026-11-22. No advisory affects any of these versions
(OSV, 2026-11-22).

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `github.com/siderolabs/talos/pkg/machinery` | v1.14.6 (2026-11-11) | MPL-2.0 | The Talos API client and the machine configuration types: the only supported way to talk to a Talos machine, and the source of the agent's allow-list. Linked into the agent | One vendor (Sidero Labs); the named exception to "used beyond a single vendor". Releases every few weeks on two lines. Against v1.14.5 the module changes only the etcd encryption configuration it generates for an AES-CBC key (named `aescbc` instead of `secretbox`), constants (kernel, Go and Flannel versions; the Flannel one now with a `v`), its version files and the `golang.org/x` versions it requires: no configuration type, resource, redaction or sensitivity mark, so the allow-list's entries are the same and only its header names the new version. v1.14.7 (2026-11-24) was less than two weeks old, and its notes name no security fix. |
| `github.com/siderolabs/talos/pkg/machinery` | v1.13.12 (2026-10-21) | MPL-2.0 | Generates the allow-list of the Talos 1.13 line. Named only in `tools/allowlist-gen/talos-v1.13.mod`; a build tool, not linked into anything shipped | The newest release of the 1.13 line. Raised by hand: the dependency bot does not read that file. |
| `github.com/evanphx/json-patch` | v5.9.11+incompatible (2025-01-28) | BSD-3-Clause | Brought in by the machinery's patcher (`configpatcher`), which the agent uses to see whether a machine would take the owner's intent; the version the machinery requires. Linked into the agent | Maintained by its author with outside contributors; used by Kubernetes. Chosen by the machinery, not by us. |
| `github.com/ghodss/yaml` | v1.0.0 (2017-03-27) | MIT, and BSD-3-Clause for its parts from Go | Brought in by the machinery's patcher, as above. Linked into the agent | No release since 2017 and one maintainer; it fails the health test of this page. It is taken under the named exception of the Talos client libraries: the machinery requires it and pins it, and there is no other supported way to patch a Talos configuration. Kubernetes moved to its fork `sigs.k8s.io/yaml`. It reads only YAML the agent built itself from the intent, in memory. |
| `gopkg.in/yaml.v2` | v2.4.0 (2020-11-17) | Apache-2.0 and MIT | Brought in by `github.com/ghodss/yaml`, as above. Linked into the agent | Superseded by v3 and v4 of the same library; taken as the machinery requires it. |
| `github.com/cosi-project/runtime` | v1.16.3 (2026-08-31) | MPL-2.0 | The resource API of Talos (reading members, machine status and the machine configuration). The version the machinery requires; only its client side is used | Same vendor as Talos, and used almost only by it. It is not used as a framework of ours. |
| `google.golang.org/grpc` | v1.84.0 (2026-09-17) | Apache-2.0 | The transport of the Talos client; our code reads the status code of a failed call. The machinery requires v1.83.2; v1.84.0 is what `goose` v3.29.0 requires. v1.85.0 (2026-10-27) is held: it fixes no published vulnerability, and only `goose` v3.30 would require it | Maintained by Google with many contributors; used by most Go projects that speak gRPC. |
| `k8s.io/client-go`, `k8s.io/api`, `k8s.io/apimachinery` | v0.37.2 (2026-10-28) | Apache-2.0 | The agent reads and fills its own digest key Secret and its Secret for the hub, and holds its Lease: the typed clients for the Secrets and the Leases of one namespace are all that is used. Its leader election (`tools/leaderelection`) is not: it would link the informers and listers of every resource, 143 packages, and one more module into the agent ([ADR-0040](adr/0040-agent-process.md)). The tests use its fake clientset. Linked into the agent | The Kubernetes project's own client. The newest release of the 0.37 line; 0.38 is in beta. |
| `go.yaml.in/yaml/v4` | v4.0.0 | Apache-2.0 and MIT | The YAML library of the Talos machinery; our code uses its marshaler interfaces to recognise types that write themselves. Already linked through the API tools | Maintained by the YAML organisation. |
| `golang.org/x/tools` (`go/packages`) | v0.52.0 | BSD-3-Clause | Type-checks the agent's packages in the test that the observe code makes no write call. Test only | Maintained by the Go project. The version was already in the module graph through the API tools. |
| `talosctl` | v1.13.12 (2026-10-21) and v1.14.5 (2026-10-26) | MPL-2.0 | Generates the configurations of the marker test, one binary per supported Talos line, and applies the patch of the stand test. Release binaries downloaded by `make test` and `make race` into `.tools/` and checked against the sha256 of each release's `sha256sum.txt`, pinned in the `Makefile` for four platforms; not shipped | As the machinery. The signatures of the releases are not verified, only the checksums. |
| `kubectl` | v1.37.2 (2026-10-28) | Apache-2.0 | `make stand-ci` waits with it for the nodes of its cluster, and the end-to-end test it runs reads the cluster with it. The release binary, downloaded into `.tools/` and checked against the `.sha256` file of dl.k8s.io, pinned in the `Makefile` for Linux only; not shipped | The Kubernetes project's own client, released with every Kubernetes patch release. |
| Talos image `ghcr.io/siderolabs/talos` | v1.14.5 (2026-10-26), pinned by the digest of its index | MPL-2.0 | The nodes of the cluster `make stand-ci` creates in Docker; not shipped | As the machinery. v1.14.6 (2026-11-11) was less than two weeks old when this was pinned. |

Modules linked into the agent through the ones above, with the licences read
from their licence files (2026-11-22): 39 under Apache-2.0 (among them
`google/cel-go`, `containernetworking/cni`, `google/go-containerregistry`,
`go-openapi/swag`, `google/gnostic-models`, `k8s.io/klog`,
`k8s.io/kube-openapi`, `k8s.io/utils`, `sigs.k8s.io/structured-merge-diff`);
18 under BSD-3-Clause (among them `ProtonMail/go-crypto`,
`cloudflare/circl`, `antlr4-go/antlr`, `planetscale/vtprotobuf`,
`grpc-ecosystem/grpc-gateway`, the `golang.org/x` modules,
`google.golang.org/protobuf`); 18 under MIT (among them
`ProtonMail/gopenpgp`, `go.uber.org/zap`, `json-iterator/go`,
`fxamacker/cbor`, `emicklei/go-restful`, `sigs.k8s.io/yaml`); 10 under
MPL-2.0 (the machinery, `cosi-project/runtime`, six `siderolabs` helper
modules, `hashicorp/errwrap` and `hashicorp/go-multierror`); one under
BSD-2-Clause (`pkg/browser`) and one under ISC (`davecgh/go-spew`). None is
under the Business Source License, and none comes from the Omni repository.
The Talos client pulls in more than the agent calls: OpenPGP for a sign-in
method the agent does not use, and CEL and CNI types for the configuration.

## The manage agent's signature check, and the hub's read of it

Read on 2026-12-03. The agent checks the signature of an image it is asked
to update to ([ADR-0096](adr/0096-agent-update.md)); the hub reads that
signature from the registry and relays it.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `github.com/sigstore/sigstore-go` | v1.4.0 (2026-10-29) | Apache-2.0 | Verifies a Sigstore bundle offline against a trusted root: the certificate chain, the transparency log entry against the checkpoint in the bundle, the timestamps, the DSSE signature, the certificate's identity and the digest. Linked into the manage agent (the observe binary holds none of it: `TestTheObserveBinaryLinksNoWriteCall`), and into the hub, which checks with the agent's own check the signatures of the agent images of its release before it hands them out ([ADR-0110](adr/0110-agent-images-from-the-hubs-version.md)); `tools/trustedroot` (a build tool) uses its TUF client to refresh the trusted root | The Sigstore project's Go verifier (OpenSSF); maintainers from several companies, a team owns the code, commits every week in November 2026. v1.4.1 (2026-11-22) was too new; it changes dependencies, its embedded TUF root and adds interfaces. Three advisories so far (GHSA-cq38-jh5f-37mq, GHSA-9vcr-p3rj-q5q6, GHSA-wqqc-jjcq-vfxm), all fixed by v1.2.1. **Two traps, held by our own code and its tests:** its digest check accepts any subject of the statement and does not look at the predicate type, so an SBOM attestation by the same identity passes it (`notSignature`); and `WithoutStatementPredicate` drops the subject's annotations, so it is not used. It links an HTTP client (its TUF client, the Rekor and CT clients); the verify path calls none of it (`TestTheCheckMakesNoNetworkCall`), and the packages that import `net/http` in the manage build are a stated list (`TestTheManageBuildsHTTPIsStated`). |
| Sigstore trusted root (`internal/agent/signature/trusted_root.json`) | of 2025-09-22, the target `trusted_root.json` of Sigstore's public TUF repository (targets v14), sha256 `6494e21ea73fa7ee…0b66` | Apache-2.0 (sigstore/root-signing) | The keys the agent checks a signature against: Fulcio, Rekor v1 and v2, the CT log and the timestamping authority of the public instance. Built into the manage agent; never fetched at run time. `make agent-trusted-root` refreshes it through sigstore-go's TUF client, which checks the TUF chain, and writes its sha256 next to it; a test holds the file to that sha256 | Changed seven times since 2023, the last on 2025-09-22, none in 2026 up to 2026-12-03. A signature made with a key added after the copy in an agent fails closed: that agent is updated once with `minosctl manage on`. |
| `golang.org/x/mod` (`semver`) | v0.42.0 | BSD-3-Clause | Compares the signed version with the agent's own. Already in the module graph; now linked into the manage agent | Maintained by the Go project. |
| `github.com/sigstore/protobuf-specs` | v0.5.2 (2026-08-21) | Apache-2.0 | The Sigstore bundle's types. Linked already through sigstore-go; imported directly by the manage agent since it checks the Kubernetes images' signatures ([ADR-0116](adr/0116-kubernetes-image-signatures.md)): a layer of cosign's older `.sig` form is made into a bundle of version 0.1 from these types, for sigstore-go to verify. No module is added | The Sigstore project's (OpenSSF) shared specification; v0.5.2 is its newest tag, the last commit 2026-12-03, 28 contributors, 39 stars (GitHub, read 2026-12-07). The version is the one sigstore-go v1.4.0 requires. |
| `github.com/google/go-containerregistry` | v0.22.1 (2026-09-04) | Apache-2.0 | The hub reads the signature of its manage image: the OCI referrers of the digest, falling back to the tag `sha256-<hex>` where the registry has no referrers API (ghcr.io has none), then the bundle's blob, checked against its digest. Anonymous pulls only. Was in the module graph at v0.21.7 (the hub linked its `name` package); sigstore-go v1.4.0 requires v0.22.1, which is the newest release | Started at Google; 4,159 stars, last push 2026-12-02, v0.22.1 the latest release (GitHub, read 2026-12-03); ko, which builds our images, is built on it. Its maintainers were not counted here. The tests serve its in-memory registry with the real referrers of the v0.2.0-alpha.4 manage image. |

Modules newly linked into the manage agent through sigstore-go (and, since ADR 0110, into the hub), with the
licences read from their licence files (2026-12-03): 29 under Apache-2.0
(the Sigstore modules `sigstore`, `protobuf-specs`, `rekor`, `rekor-tiles`,
`timestamp-authority`; `theupdateframework/go-tuf`; `in-toto/attestation`
and `in-toto-golang`; `google/certificate-transparency-go`;
`transparency-dev/formats` and `merkle`; eight `go-openapi` modules;
`cyberphone/json-canonicalization`, `oklog/ulid`, `shibumi/go-pathspec`,
`go-logr/stdr`; five OpenTelemetry modules), 7 under MIT
(`asaskevich/govalidator`, `cenkalti/backoff`, `cespare/xxhash`,
`digitorus/pkcs7`, `go-viper/mapstructure`,
`secure-systems-lab/go-securesystemslib`, `youmark/pkcs8`), 2 under
BSD-2-Clause (`digitorus/timestamp`, `pkg/errors`) and `golang.org/x/mod`
(BSD-3-Clause). Newly linked into the hub through go-containerregistry's
`remote`: `docker/cli` (Apache-2.0; its configuration reader, which the
anonymous pull does not use), `opencontainers/image-spec` (Apache-2.0),
`docker/docker-credential-helpers`, `sirupsen/logrus` (MIT) and
`klauspost/compress` (BSD-3-Clause and Apache-2.0 parts; taken at v1.20.2 of
2026-10-12, above the v1.20.1 the graph asks for, because `make vulncheck`
found GO-2026-6865, a panic on two-block frames, reachable in v1.20.1). None is under the
Business Source License, and none comes from the Omni repository. Raised
with them by the versions sigstore-go requires, each older than two weeks:
`go-openapi/swag` v0.28.0 to v0.29.2 and `go-openapi/jsonreference` v1.0.0
to v1.0.2 (2026-09-04), `grpc-ecosystem/grpc-gateway/v2` v2.30.0 to v2.32.0
(2026-10-14), and the untagged `golang.org/x/exp` and
`google.golang.org/genproto/googleapis/api` of 2026-10-14 and 2026-10-12.
gRPC stays at v1.84.0.

The sync of the bootstrap manifests at the end of a Kubernetes upgrade
([ADR-0115](adr/0115-kubernetes-manifests-sync.md)), linked into the manage
agent only (`TestTheObserveBinaryLinksNoWriteCall` holds the observe binary
free of it):

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `github.com/siderolabs/go-kubernetes` (`kubernetes/manifests`, `kubernetes/ssa`, `kubernetes/upgrade`) | v0.2.41 (2026-07-15) | MPL-2.0 | The code `talosctl upgrade-k8s` itself runs: reads the manifests Talos renders, applies them with server-side apply under the field manager and inventory Talos uses, prunes what Talos no longer renders, waits for readiness; and the checks of a minor step (removed APIs and flags). Using it, not our own copy, is what makes a later `talosctl upgrade-k8s` find nothing to change | Read 2026-12-07: 5 stars, last push 2026-11-26, four committers since June, all at Sidero Labs. **One vendor**: it fails "beyond a single vendor" as the Talos machinery does, and is taken under the same exception, because it is the reference of what Talos's own tool applies. |
| `github.com/fluxcd/pkg/ssa`, `github.com/fluxcd/cli-utils` | v0.77.0, v1.2.2 (2026-06-29) | Apache-2.0 | Server-side apply and the readiness reader under go-kubernetes' `ssa` | Flux (CNCF graduated); `fluxcd/pkg` last push 2026-11-30. |
| `sigs.k8s.io/controller-runtime` | v0.24.1 (2026-05-11) | Apache-2.0 | Its client, under fluxcd's apply; its logger is silenced by the agent | Kubernetes SIG project, 3,004 stars, last push 2026-11-26. |
| `k8s.io/klog/v2` | v2.140.0 (2026-03-03) | Apache-2.0 | Was in the graph through client-go; now named so that the agent sends its output nowhere (it prints request addresses) | Kubernetes project. |

Modules newly linked into the manage agent with them, with the licences read
from their licence files (2026-12-07): `k8s.io/kubectl`, `cli-runtime`,
`component-base` (v0.37.2), `sigs.k8s.io/kustomize/api` and `kyaml`
(v0.21.1), `spf13/cobra`, `google/btree`, `moby/term` (Apache-2.0);
`siderolabs/go-retry` v0.3.3 (MPL-2.0, last release 2023, used by
go-kubernetes for its retries; its error logging is silenced with the
standard logger); `evanphx/json-patch/v5`, `chai2010/gettext-go`,
`liggitt/tabwriter`, `spf13/pflag` (BSD-3-Clause);
`russross/blackfriday/v2` (BSD-2-Clause); `MakeNowJust/heredoc`,
`exponent-io/jsonpath`, `go-errors/errors`, `mitchellh/go-wordwrap`,
`monochromegane/go-gitignore`, `neticdk/go-stdlib`, `peterbourgon/diskv`,
the four `tidwall` modules, `wI2L/jsondiff`, `xlab/treeprint` (MIT). None is
under the Business Source License, and none comes from the Omni repository.

## The web interface

Pinned exactly in `web/package.json`, installed with `npm ci
--ignore-scripts` from `web/package-lock.json`. The lock file was resolved
with `npm install --before=2026-11-08`, so every package in it, direct or
not, was at least two weeks old on 2026-11-22. `make web-check` refuses a
version range, a package from anywhere but the npm registry or without an
integrity hash, a licence outside the lists in `web/scripts/check-deps.mjs`,
and any package or import that renders React on a server. Health was read
on 2026-11-22: commits and commit authors of the last 90 days on the
project's repository.

The packages "in the interface" below are compiled into the `minosd`
binary: the hub embeds the production build with Go's `embed` and serves
it with the standard library (package `web`), which adds no Go module. The
SBOMs of a release do not list them (see [releases](release.md#limits)).

### In the interface

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `react`, `react-dom` | 19.3.1 (2026-10-14) | MIT | The interface, client only | 164 commits by 48 authors; the most active wrote 39. Under a foundation since February 2026. No advisory on these two packages since 2024. |
| `react-router` | 8.5.1 (2026-10-27) | MIT | Addresses of the screens, declarative mode only | 202 commits by 64 authors. 8.5.2 (2026-11-18) was too new. Needs Node.js 22.22.0 or later to build. |
| `@tanstack/react-query` | 5.107.1 (2026-11-06) | MIT | Server data: caching, paging, staleness | 1,114 commits by 55 authors, **917 of them by one person**. 5.108.2 (2026-11-20) was too new. |
| `@tanstack/react-virtual` | 3.14.26 (2026-11-03) | MIT | Keeps at most 60 rows of a long list in the page | 72 commits by 30 authors. |
| `react-aria-components` | 1.22.1 (2026-10-09) | Apache-2.0 | The command palette and the dialogs: combobox, focus, keyboard and screen-reader behaviour | 193 commits by 54 authors, most at one company (Adobe). It adds an inline style element while a dialog is open (see ADR-0031). |

Of the 26 packages in the runtime part of the lock file, only code that the
screens reach is in the build. Their licences: MIT (17), Apache-2.0 (8,
the react-aria family and `@swc/helpers`), 0BSD (1, `tslib`).

The icons are 17 shapes copied unchanged from `lucide-static` 1.70.0
(2026-11-06; ISC, with icons derived from Feather under MIT) into
`web/src/shell/icons.tsx`, with the licence next to them. The package itself
is not a dependency.

The screens of the first release added 13 more shapes from the same release
(`check`, `clock`, `copy`, `eye-off`, `info`, `key-round`, `log-out`,
`plus`, `scroll-text`, `trash-2`, `unplug`, `users`, `x`), 30 in all. On
2026-11-22 each of the 30 was compared, element by element and attribute by
attribute, with `icons/<name>.svg` of the published `lucide-static` 1.70.0
tarball (its registry integrity hash checked first): none differs.

### Build and test tools

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `vite`, `@vitejs/plugin-react` | 8.3.8 (2026-11-11), 6.3.0 (2026-11-09) | MIT | Development server and production build | Vite: 333 commits by 78 authors; the plugin: 78 commits by 10 authors. |
| `orval` | 8.47.0 (2026-11-07) | MIT | Generates the API client, its types and query hooks from `api/openapi.yaml` | 442 commits by 72 authors. It fetches only when its input is an address; ours is a local file. 8.48.0 (2026-11-14) was too new. |
| `typescript` | 6.0.3 (2026-04-16) | Apache-2.0 | Type checks | 507 commits by 71 authors (Microsoft). 7.0.2 exists, but `typescript-eslint` supports TypeScript below 6.1 only. |
| `vitest` | 5.1.0 (2026-11-02) | MIT | Unit tests | 398 commits by 62 authors. |
| `jsdom` | 31.0.0 (2026-11-05) | MIT | The browser stand-in of the unit tests | 154 commits by 23 authors. |
| `@testing-library/react`, `@testing-library/dom` | 16.3.3 (2026-08-27), 10.4.2 (2026-09-13) | MIT | Unit tests of components | Widely used. **Quiet**: one commit in the last 90 days on the React package's repository; not archived. |
| `@playwright/test` | 1.65.0 (2026-11-05) | Apache-2.0 | The smoke test in a real browser | 795 commits by 55 authors (Microsoft). `make web-browser` downloads the headless Chromium build pinned to this version from Playwright's own download host; Playwright does not check it against a checksum we pin. |
| Playwright's container image `mcr.microsoft.com/playwright:v1.65.0-noble` | v1.65.0 (image of 2026-11-11), index `sha256:9beb546099e1…` (the tag's digest on 2026-12-02) | Apache-2.0 (Playwright and its Dockerfile); Ubuntu 24.04, Node.js and the browsers in it under their own licences | CI runs the browser tests (`make web-smoke`, `web-timing`, `web-smoke-hub`) in it when `PLAYWRIGHT_IMAGE` is set: it carries the browsers of v1.65.0 and their system libraries, which `--with-deps` otherwise installs from Ubuntu's mirror (measured on hosted runners: 12 s to 4 min 13 s, the slow ones on one mirror). Not shipped | Built and published by the Playwright project (Microsoft) from `utils/docker` of its repository with each release; the same project as `@playwright/test` above. Its version must be the version of `@playwright/test` in `web/package-lock.json`: both are raised together, by hand. About 1 GB compressed; pulled in 17 to 35 s on hosted runners, while the interface builds. Its Node.js is 26.13.1; the tests' build tools run on the pinned 26.13.0 outside it. Pinned by the digest of its multi-platform index (amd64 and arm64). |
| `@axe-core/playwright` (with `axe-core`) | 4.14.0 (2026-10-15) | MPL-2.0 | Accessibility rules in the smoke test | 43 commits by 5 authors (Deque). A test tool only; MPL-2.0 is allowed for tools, not for what ships. |
| `eslint`, `@eslint/js` | 10.15.0 (2026-11-13), 10.0.1 (2026-02-06) | MIT | Lint | 151 commits by 41 authors. |
| `typescript-eslint` | 8.73.0 (2026-11-16) | MIT | Lint of TypeScript | 220 commits by 49 authors. 8.74.0 (2026-11-23) was too new. |
| `eslint-plugin-react-hooks` | 7.1.1 (2026-04-17) | MIT | Lint of React hooks | Part of the React repository. |
| `globals` | 17.14.0 (2026-11-01) | MIT | Names of browser and Node globals for the lint | 9 commits by 3 authors; a list of names. |
| `@types/react`, `@types/react-dom`, `@types/node` | 19.3.0 (2026-09-09), 19.3.0, 26.6.6 (2026-10-28) | MIT | Types | DefinitelyTyped. |

`minimatch` before 11.0.1 can be made slow by a crafted glob pattern
(GHSA-g3hv-75wg-m249). It reached us through `eslint` and
`typescript-eslint`, which match their own configuration's patterns against
our files. Since 2026-11-30 they are `eslint` 10.15.0 and `typescript-eslint`
8.73.0, which take `minimatch` from its major line 11, held at 11.0.9
(2026-11-16): the line had three advisories of its own in its first three
weeks (GHSA-cf2h-pxjq-68xw, GHSA-hqmv-qgp3-jx75, GHSA-c859-jr93-m5j4), fixed
in 11.0.7 and 11.0.8. `npm audit` reports nothing.

`package.json` holds four `overrides`, each to keep a package that the
updates above pull in at a release at least two weeks old: `minimatch`
11.0.9 for `^11` (11.0.10 is of 2026-11-30), `@eslint/config-array` 0.23.6
(0.23.7 is of 2026-11-27), `ignore` 7.0.14 for `^7` (7.0.17 is of
2026-11-25) and `brace-expansion` 5.0.13 for `^5` (5.1.2 is of 2026-11-30).
Each is dropped when the newer release is two weeks old.

The 370 packages of the lock file are all from the npm registry with
integrity hashes. The build and test tools among them (344) are under MIT
(277), Apache-2.0 (22), MPL-2.0 (14: `axe-core`, `@axe-core/playwright`
and the `lightningcss` builds), ISC (13), BSD-2-Clause (8), BSD-3-Clause
(4), BlueOak-1.0.0 (3), Python-2.0 (1, `argparse`), CC-BY-4.0 (1, the
`caniuse-lite` data) and MIT or CC0-1.0 (1).

## Used by `minosctl attach` and `minosctl detach`

`minosctl` links no Kubernetes or Talos client code. With `--apply`, and
for detach, it runs two tools that the owner of the cluster already has,
with the owner's files. They are not shipped and not pinned by us. The one
library below is linked into `minosctl`; it was in the module graph
before, through the build tools.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `kubectl` | the owner's; tried with v1.37.1 against Kubernetes v1.36.3 and v1.37.1 | Apache-2.0 | Applies the manifests, creates the join token Secret from the owner's file, lists and deletes what attach created | The Kubernetes project's own client. |
| `talosctl` | the owner's, of the cluster's Talos line; tried with v1.13.12 (2026-10-21) and v1.14.5 (2026-10-26) | MPL-2.0 | Reads the Talos version of the nodes, the state of the feature and the machine configuration (for the form in which it holds the feature), and patches the machine configuration | The only supported client of the Talos API; one vendor, as stated for the Talos libraries. v1.14.6 (2026-11-11) was less than two weeks old when this was tried. |
| `go.yaml.in/yaml/v3` (linked into `minosctl`) | v3.0.6 (2026-10-13) | MIT and Apache-2.0 | In `minosctl`: parses the machine configuration that `talosctl` returns, to find the form in which it holds the Talos feature; nothing else of the configuration is kept. In tests: reads every value back from the manifests `minosctl attach` writes, and reads `.github/dependabot.yml` for `tools/dependabot` | The YAML organisation's continuation of `gopkg.in/yaml.v3`, already in the module graph through the tools. Commits every week in November 2026; one person wrote most of the last thirty, with a few others. v4.0.0 (2026-11-04) is the line under development and was too new. |

## Used by tests only

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| `registry.k8s.io/pause` | 3.10.1, by digest `sha256:278fb9db…67d24c` | Apache-2.0 | Stands in for the agent in `make stand-check` until the agent has an image: a container that runs as any user and does nothing | The Kubernetes project's own image. |
| Dex, the image `ghcr.io/dexidp/dex:v2.46.1` | v2.46.1 (2026-10-21), index `sha256:65b72ca0f4b0…` (the tag's digest on 2026-11-24) | Apache-2.0; the Alpine packages in it under their own licences | The identity provider `make auth-dex-test` (part of `make check`) signs people in at. Not shipped: the hub works with the owner's own provider | Read 2026-11-24: 178 commits by 43 authors in three months, 52 of them by the dependency bot and 58 by one maintainer; about 11,300 stars; a CNCF project. v2.46.1 changes only the image's trusted roots. Its last advisory, GHSA-7qjx-gp9h-65qj (2026-05-20, the token-exchange endpoint), concerns a grant the test does not use. Its sign-out endpoint (`end_session_endpoint`) is behind the experimental flag `DEX_SESSIONS_ENABLED`, which the test sets. Pinned by the digest of its multi-platform index, raised by hand. |
| Debian, the image `docker.io/library/debian:trixie-20261104-slim`, with `systemd`, `systemd-sysv`, `curl` and `sqlite3` from snapshot.debian.org at 2026-11-04 | Debian 13 (image of 2026-11-04), index `sha256:a72b4433de1c…` | The packages' own licences: systemd LGPL-2.1-or-later, curl the curl licence, SQLite public domain | The machine `make vm-test` installs the hub on: systemd as the container's first process runs `deploy/systemd/minosd.service`; curl asks `/readyz`; sqlite3 makes the backup of the docs. Not shipped | The Docker official image of the Debian project. The packages come from Debian's archive snapshot at one date, so that every build installs the same versions; apt checks Debian's signatures over them. Pinned by the digest of the image's multi-platform index and by the snapshot's date, raised by hand together. |
| `golang.org/x/crypto/bcrypt` | v0.59.0, already in the module graph | BSD-3-Clause | Hashes the passwords, made for each run, of the people in Dex's test configuration | Maintained by the Go team. Imported by a test only, so it is not linked into the binary. |
| Keycloak, the image `quay.io/keycloak/keycloak:26.8.2` | 26.8.2 (2026-11-05), index `sha256:723b1d6e254c…` (the tag's digest of 2026-11-09) | Apache-2.0; the packages of its Red Hat UBI base under their own licences | The identity provider `make auth-keycloak-test` signs people in at, by hand and before a release (not part of `make check`). Not shipped: the hub works with the owner's own provider | Read 2026-11-24: 992 commits by 160 authors in three months, 204 of them by one maintainer; about 38,000 stars; a CNCF project. 26.8.2 is a security release (among its fixes, a session takeover through a sign-out with an injected `id_token_hint`). The newest advisory, GHSA-6qm4-x97f-55fh (2026-11-19), concerns lines before 26.7.2. The tag is rebuilt when its base image changes (2026-11-12, 2026-11-19); the oldest digest still served that is two weeks old is pinned, raised by hand. |

## Releases

Read on 2026-11-22. "Commits" counts those since 2026-08-22 on the project's
repository, bots included. The three tools are release archives or binaries
downloaded by the `Makefile` into `.tools/` and checked against the sha256
of the release's own checksum file, which matched the digest GitHub reports
for each file; they are not in `go.mod`. None of them is linked into
anything shipped.

| Name | Version (released) | Licence | Why | Health |
|---|---|---|---|---|
| goreleaser (open-source edition) | v2.20.0 (2026-11-04) | MIT | Builds the binaries, archives, checksums and SBOMs of a release and uploads them (`make release-snapshot`, `make release-reproducible`, the release workflow) | 272 commits by about 40 authors; **one maintainer wrote more than half**. Sells a paid edition; nothing used here depends on it (conditional signing is paid, so a run skips signing as a whole instead). v2.20.1 to v2.20.3 (2026-11-11 to 2026-11-20) were too new; their advisories concern logs written with `--verbose`, credentials in a Git remote, secrets in hooks, Linux, Homebrew and AUR packages, and credentials in SBOM arguments, none of which the release build uses. |
| syft | v1.57.0 (2026-11-05) | Apache-2.0 | Writes the SPDX SBOM of each archive, through `build/release/sbom.sh`, and of each image for each platform (`build/release/images.sh`) | 203 commits by 50 authors (81 of the commits by Dependabot); one vendor (Anchore), used by goreleaser and many others. Run with its update check off and without `--enrich`, so that it is not told to fetch anything; that it makes no request has not been tested. v1.57.1 (2026-11-09) fixes advisories in `golang.org/x/net` and `brotli`; syft reads only our own archives here, so it waits until it is two weeks old. |
| cosign | v3.1.4 (2026-10-20) | Apache-2.0 | Keyless signature of `checksums.txt`, of each image and of the chart by digest, and the SBOM attestations of the images, in the release workflow, while the repository is public | 98 commits by 21 authors; a Sigstore project of the OpenSSF with maintainers from several companies. |
| docker buildx (`imagetools`) | the runner's: 0.30.1 on the project's runner (Ubuntu's package, 2026-12-01); GitHub's Ubuntu image ships its own | Apache-2.0 | Puts the release tags on the images the release staged and checked, and reads a tag's digest (`build/release/images.sh`) | A Docker project with many maintainers. Not pinned or checked against a checksum: it comes with Docker on the runner, a stated limit in [releases](release.md#limits). |
| `actions/attest-build-provenance` | v4.2.2 (2026-08-06) | MIT | Stores a provenance attestation of every file in `checksums.txt`, and of each image and the chart, kept in GitHub's attestation store (not pushed to the registry), while the repository is public | Maintained by GitHub. Pinned by commit like the other actions. |
