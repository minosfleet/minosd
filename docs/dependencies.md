# Dependencies

Every dependency is listed here with its licence and health before it is
added. A version is at least two weeks old when chosen, except a security
release of a line already in use. Health was read between 2026-11-21 and
2026-12-07.

Nothing here is under the Business Source License or comes from the Omni
repository. `go version -m` on a binary lists every Go module it links.

One named exception is not a module: on Talos 1.15 the agent is a
container that Talos itself runs from the machine configuration
(`ContainerConfig`), a feature new in 1.15 with no product found on it yet
([ADR 0254](adr/0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md)).

## Build tools

Not shipped. Downloaded archives are checked against a pinned sha256.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| Go toolchain | go1.27.5 | BSD-3-Clause | Builds everything | Go team |
| `@typespec/compiler`, `http`, `openapi`, `openapi3`, `json-schema` | 1.18.1, the rest 1.18.0 | MIT | The API in TypeSpec, emitted as OpenAPI 3.1 | Monthly releases; many maintainers, one company (Microsoft) |
| `@typespec/rest`, `versioning`, `streams`, `events`, `sse` | 0.88.0 | MIT | Peer libraries | As above |
| `vscode-languageserver`; `@scalar/json-magic`, `@scalar/openapi-parser` with `undici` | 11.0.0; as the lock file, `undici` 8.12.3 and 8.13.1 | MIT | Brought by TypeSpec; `tsp compile` does not load `undici` | Microsoft; Node.js project |
| `@redocly/cli` | 2.87.0 | MIT | Lints the contract | Six or more committers; vendor sells a hosted platform |
| `oapi-codegen` | v2.8.2 | Apache-2.0 | Generates the Go server and client | Two maintainers, fast security fixes |
| `oasdiff` | v1.36.0 | Apache-2.0 | Breaking-change gate | Weekly releases; **effectively one maintainer** |
| `protoc` | 36.2 | BSD-3-Clause | Compiles the link's protobuf | Google |
| `protoc-gen-go`; `protoc-gen-connect-go` | v1.36.12; v1.21.1 | BSD-3-Clause; Apache-2.0 | Go code of the link | As their runtimes below |
| `govulncheck` (`golang.org/x/vuln`), with `golang.org/x/telemetry` | v1.9.0 | BSD-3-Clause | The vulnerability gate | Go team, monthly releases; telemetry uploads nothing unless Go telemetry is on |
| `sqlc` | v1.31.1 | MIT | Generates the store's queries (committed) | **One author with almost all commits**; quiet |
| TLA+ tools (`tla2tools.jar`) | v1.7.4 | MIT | Model check of the link protocol | 50+ contributors |
| `eclipse-temurin` image | `21.0.13_9-jre-alpine-3.24`, by digest | GPL-2.0 with Classpath Exception | Runs TLC, without network | Eclipse Adoptium; Java 21 LTS |
| npm tools of `api/` | 97 packages | MIT 79, ISC 11, BlueOak-1.0.0 4 (`chownr`, `minipass`, `tar`, `yallist`), BSD-3-Clause 1, Apache-2.0 1, MIT or CC0-1.0 1 | TypeSpec and Redocly | npm registry, integrity hashes |

**Telemetry.** Redocly sends usage telemetry and checks for updates by
default. Both are off: `telemetry: "off"` in `api/redocly.yaml`, which
`make api-lint` requires, and `REDOCLY_TELEMETRY=off` and
`REDOCLY_SUPPRESS_UPDATE_NOTICE=true` in the `Makefile`.

**The vulnerability gate.** `make vulncheck`, part of `make check`, fails
when the code calls a function with a known vulnerability, or when
govulncheck cannot tell. It is the one check that contacts a third party,
`https://vuln.go.dev`; the entries it requests hint at the module versions
in use. Offline: unpack
`https://vuln.go.dev/vulndb.zip`, pass `VULNCHECK_DB=file:///<dir>`, and
fill the module cache once online first. The same commit can fail later as
the database grows.

**The licence gate.** `make licences`, part of `make check`, fails when a
Go module's licence text is not in `tools/licences/texts.txt`, the texts
someone has read, when an npm tool of `api/` declares a licence off its
list, or when a module comes from a place ADR 0001 rules out. `web-check`
holds the interface's packages.

## Continuous integration

Actions are pinned by commit hash. Linters, Node.js, the TLA+ jar and images
pinned by digest are raised by hand, not by Dependabot.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `actions/checkout`, `setup-go`, `setup-node`, `upload-artifact` | v7.0.1, v7.1.0, v7.1.0, v7.0.2 | MIT | Checkout, toolchains, stand log | GitHub |
| `actions/attest-build-provenance` | v4.2.2 | MIT | Provenance of release files, images and chart | GitHub |
| actionlint | 1.7.12 | MIT | Workflow lint | **Effectively one maintainer**; quiet |
| zizmor | 1.32.0 | MIT | Workflow security audit, offline | One main maintainer |
| Node.js | 26.13.0 | MIT | API tools and console build | OpenJS; LTS |

## Go modules linked into what ships

H the hub, A the agent, M the manage agent only, C `minosctl`.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `github.com/siderolabs/talos/pkg/machinery` | v1.15.0 | MPL-2.0 | A, C: Talos client and configuration types | **One vendor**: the named exception, the only supported client. Taken six days after its release, an exception to the two-week rule, to build the agent Talos 1.15 runs on; 1.15 stays unsupported. What it requires came at the versions it names |
| `github.com/cosi-project/runtime` | v1.17.1 | MPL-2.0 | A: Talos resource API, client only | Same vendor; required by the machinery |
| `google.golang.org/grpc` | v1.85.0 | Apache-2.0 | A: Talos transport; H: trace exporter | Google; held with the machinery |
| `google.golang.org/protobuf` | v1.36.12 | BSD-3-Clause | H, A: link messages | Google |
| `github.com/evanphx/json-patch` | v5.9.11+incompatible | BSD-3-Clause | A: the machinery's patcher | Used by Kubernetes |
| `github.com/ghodss/yaml`; `gopkg.in/yaml.v2` | v1.0.0; v2.4.0 | MIT; Apache-2.0, MIT | A: the machinery's patcher | **Unmaintained**: taken under the Talos exception |
| `github.com/neticdk/go-stdlib` | v1.0.1 | MIT | H: the machinery's `textdiff`, a preview's diff | **One vendor**: taken under the Talos exception |
| `go.yaml.in/yaml/v4`; `v3` | v4.0.0; v3.0.6 | Apache-2.0, MIT | H, A; C | YAML organisation |
| `k8s.io/client-go`, `api`, `apimachinery` | v0.37.3 | Apache-2.0 | A: its own Secrets and Lease | Kubernetes project |
| `k8s.io/component-helpers` | v0.37.3 | Apache-2.0 | M: the scheduler's volume node-affinity match and taint toleration check, to find pods only their node can run | Kubernetes project |
| `github.com/pelletier/go-toml/v2` | v2.4.3 | MIT | M: one reviewed key of a CRI fragment | Used by containerd; **mostly one maintainer** |
| `github.com/siderolabs/go-kubernetes` | v0.2.41 | MPL-2.0 | M: the manifests sync of `talosctl upgrade-k8s` | **One vendor**: same exception |
| `github.com/fluxcd/pkg/ssa`, `fluxcd/cli-utils` | v0.77.0, v1.2.2 | Apache-2.0 | M: server-side apply, under go-kubernetes | Flux, CNCF graduated |
| `sigs.k8s.io/controller-runtime`; `k8s.io/klog/v2`; `github.com/go-logr/logr` | v0.24.1; v2.140.0; v1.4.4 | Apache-2.0 | M: apply client; A: logging, silenced | Kubernetes project |
| `github.com/sigstore/sigstore-go`; `protobuf-specs`; `github.com/in-toto/attestation` | v1.4.0; v0.5.2; v1.2.0 | Apache-2.0 | M, H, C: offline check of image signatures | Sigstore (OpenSSF), several companies |
| Sigstore trusted root | of 2025-09-22 | Apache-2.0 | M, H, C: built in, never fetched | Sigstore root-signing |
| `github.com/google/go-containerregistry`; `klauspost/compress` | v0.22.1; v1.20.2 | Apache-2.0; BSD-3-Clause | H, C: reads signatures, anonymous pulls | Widely used |
| `golang.org/x/mod` | v0.43.0 | BSD-3-Clause | M, C: no-downgrade check, release versions | Go team |
| `connectrpc.com/connect` | v1.21.1 | Apache-2.0 | H, A: the agent link | Six maintainers, mostly Buf |
| `github.com/oapi-codegen/runtime`; `nethttp-middleware` | v1.10.0; v1.3.1 | Apache-2.0 | H: generated code, request validation | As oapi-codegen |
| `github.com/getkin/kin-openapi` | v0.153.0 | MIT | H: request validation | **Effectively one maintainer** |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.3 | Apache-2.0 | H: intent text against Talos schemas | **One maintainer**; the validator Talos uses |
| Talos configuration schemas | Talos v1.13.12, v1.14.5 | MPL-2.0 | H: embedded unchanged, with licence | As the machinery |
| `modernc.org/sqlite` | v1.64.0 | BSD-3-Clause | H: SQLite store without cgo | Two main authors, frequent releases |
| `github.com/jackc/pgx/v5` | v5.13.0 | MIT | H: PostgreSQL store | **Mostly its author**; the usual driver |
| `github.com/pressly/goose/v3` | v3.29.0 | MIT | H: migrations | 13 authors, one with half |
| `github.com/coreos/go-oidc/v3`; `go-jose/go-jose/v4` | v3.22.0; v4.1.9 | Apache-2.0 | H: OIDC and ID tokens | Quiet; 10 authors |
| `golang.org/x/oauth2`; `time` | v0.38.0; v0.16.0 | BSD-3-Clause | H: sign-in; rate limit | Go team |
| `golang.org/x/crypto`; `net` | v0.60.0; v0.64.0 | BSD-3-Clause | H, A, C: HTTP/2 and crypto under the modules above; raised for security fixes | Go team |
| `golang.org/x/term`; `sys` | v0.48.0; v0.51.0 | BSD-3-Clause | C: is input a terminal; the link and token asked without echo, what follows them dropped. `sys` also A: the agent that Talos runs makes no core file and is not dumpable (`setrlimit`, `prctl`), and asks whether its directory is writable (`access`) | Go team |
| `github.com/prometheus/client_golang` | v1.25.0 | Apache-2.0 | H: `/metrics` | 19 authors |
| `go.opentelemetry.io/otel`, `sdk`, `trace`, `otlptracehttp` | v1.48.0 | Apache-2.0 | H: traces, off unless an endpoint is set | CNCF |

**Updating the machinery.** The agent renders a machine's settings onto
Talos's generated base, made by the machinery it links. Talos keeps a
base stable per version contract, but a few changes have reached older
contracts (empty lists dropped, documents sorted). The golden bases in
`internal/talosbase/testdata/bases`, one per contract and role, go red
when an update changes one: its pull request and the release notes then
say which paths an owner on that contract will see differ.

Indirect modules, by licence. Versions are those in `go.mod` where none
is given.

- **Hub.**
  BSD-3-Clause: `gorilla/mux` v1.8.1 (barely changes), `google/uuid`
  v1.6.0, `golang.org/x/text` v0.44.0, `golang.org/x/sync`,
  `modernc.org/libc` v1.80.1, `mathutil`, `memory`,
  `remyoudompheng/bigfft`, `munnerz/goautoneg`,
  `grpc-ecosystem/grpc-gateway/v2` v2.34.0, `klauspost/compress` v1.20.3
  (also Apache-2.0).
  MIT: `apapsch/go-jsonmerge/v2` v2.0.0, `dustin/go-humanize`,
  `mattn/go-isatty`, `ncruces/go-strftime`, `mfridman/interpolate`,
  `go.uber.org/multierr`, `beorn7/perks`, `cespare/xxhash/v2`,
  `cenkalti/backoff/v5` and `v7`, `jackc/pgpassfile` v1.0.0, `jackc/pgservicefile`,
  `jackc/puddle/v2` v2.2.3, `docker/docker-credential-helpers`,
  `sirupsen/logrus`.
  Apache-2.0: `go-openapi/jsonpointer` v1.0.2, `sethvargo/go-retry`,
  `prometheus/client_model`, `prometheus/common`, `go-logr/logr`,
  `go-logr/stdr`, `go.opentelemetry.io/auto/sdk`, `otel/log`,
  `otel/metric`, `go.opentelemetry.io/proto/otlp`,
  `google.golang.org/genproto/googleapis/api` and `rpc`, `docker/cli`,
  `opencontainers/image-spec`.
  `go.yaml.in/yaml/v4` and the tools in `go.mod` share the module graph
  (`golang.org/x/tools`, past v0.52.0 for the gRPC gateway, comes from them);
  only what the code imports is linked.
- **Agent** (39 Apache-2.0, 18 BSD-3-Clause, 18 MIT, 10 MPL-2.0, 2 others;
  the named ones):
  Apache-2.0: `cel.dev/cel-go` (the former `google/cel-go`), `containernetworking/cni`,
  `google/go-containerregistry`, `go-openapi/swag` v0.29.2,
  `go-openapi/jsonreference` v1.0.2, `google/gnostic-models`, `k8s.io/klog`,
  `k8s.io/kube-openapi`, `k8s.io/utils`, `sigs.k8s.io/structured-merge-diff`.
  BSD-3-Clause: `ProtonMail/go-crypto`, `cloudflare/circl`,
  `antlr4-go/antlr`, `planetscale/vtprotobuf`, `grpc-gateway`, the
  `golang.org/x` modules (`exp` untagged), `google.golang.org/protobuf`.
  MIT: `ProtonMail/gopenpgp`, `go.uber.org/zap`, `json-iterator/go`,
  `fxamacker/cbor`, `emicklei/go-restful`, `sigs.k8s.io/yaml`.
  MPL-2.0: the machinery, `cosi-project/runtime`, six `siderolabs` helper
  modules, `hashicorp/errwrap`, `hashicorp/go-multierror`.
  BSD-2-Clause: `pkg/browser`. ISC: `davecgh/go-spew`.
- **Through sigstore-go** (M, H, C).
  Apache-2.0 (29): `sigstore/sigstore`, `protobuf-specs`, `rekor`,
  `rekor-tiles`, `timestamp-authority`; `theupdateframework/go-tuf`;
  `in-toto/attestation`, `in-toto-golang`;
  `google/certificate-transparency-go`; `transparency-dev/formats`,
  `merkle`; eight `go-openapi` modules; `cyberphone/json-canonicalization`,
  `oklog/ulid`, `shibumi/go-pathspec`, `go-logr/stdr`; five OpenTelemetry
  modules.
  MIT: `asaskevich/govalidator`, `cenkalti/backoff`, `cespare/xxhash`,
  `digitorus/pkcs7`, `go-viper/mapstructure`,
  `secure-systems-lab/go-securesystemslib`, `youmark/pkcs8`.
  BSD-2-Clause: `digitorus/timestamp`, `pkg/errors`.
- **Through go-kubernetes** (M).
  Apache-2.0: `k8s.io/kubectl`, `cli-runtime`, `component-base` v0.37.2,
  `sigs.k8s.io/kustomize/api`, `kyaml` v0.21.1, `spf13/cobra`,
  `google/btree`, `moby/term`.
  MPL-2.0: `siderolabs/go-retry` v0.3.3.
  BSD-3-Clause: `evanphx/json-patch/v5`, `chai2010/gettext-go`,
  `liggitt/tabwriter`, `spf13/pflag`.
  BSD-2-Clause: `russross/blackfriday/v2`.
  MIT: `MakeNowJust/heredoc`, `exponent-io/jsonpath`, `go-errors/errors`,
  `mitchellh/go-wordwrap`, `monochromegane/go-gitignore`,
  `neticdk/go-stdlib`, `peterbourgon/diskv`, four `tidwall` modules,
  `wI2L/jsondiff`, `xlab/treeprint`.

**Known limit.** connect v1.21.1 keeps expanding a compressed message past
its read limit; the link takes no compressed request and caps every body
itself. goose v3.30 and sigstore-go v1.4.1 are held: each would raise gRPC
apart from the machinery.

## The console

Compiled into `minosd`; installed with `npm ci
--ignore-scripts` from `web/package-lock.json`, all from the npm registry
with integrity hashes; `make web-check` refuses ranges, other sources and
unlisted licences. A release's SBOMs do not list these (see
docs/release.md).

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `react`, `react-dom` | 19.3.1 | MIT | The interface, client only | 48 authors in 90 days; a foundation |
| `react-router` | 8.5.3 | MIT | Screen addresses | 64 authors |
| `@tanstack/react-query` | 5.108.6 | MIT | Server data cache | **One author with most commits** |
| `@tanstack/react-virtual` | 3.14.32 | MIT | Long lists | 30 authors |
| `react-aria-components` | 1.23.0 | Apache-2.0 | Palette and dialogs | Adobe, 54 authors |
| `@codemirror/view`, `state`, `language`, `lang-yaml`, `commands`, `search`, `lint`, `autocomplete`; `@lezer/highlight` | 6.44.2, 6.7.6, 6.13.1, 6.1.3, 6.11.2, 6.7.3, 6.9.8, 6.20.4; 1.2.5 | MIT | The YAML editor of the two screens that edit a text | **One maintainer**, by his own words: a named exception, as the Talos libraries are; used by Grafana, Gitea, Home Assistant and Rancher. `@lezer/yaml` 1.0.4, `@lezer/lr` 1.4.13 and `@lezer/common` 1.5.7 are held by overrides to releases two weeks old |
| `prismjs` | 1.30.0 | MIT | Colour of YAML in the read views: its tokenizer and YAML grammar only, rendered as React elements | 31 committers in 12 months on its next major line; 8 maintainers on npm; 1.30.0 fixed its one advisory (CVE-2024-53382) |

The icons are the Minos set, drawn for minosd by its author, under the
project's licence, Apache-2.0; sources in `web/icons/`. No third-party icon is used.

The runtime part of the lock file: 41 packages, MIT 32 (17 of them the
CodeMirror family), Apache-2.0 8 (the react-aria family, `@swc/helpers`),
0BSD 1 (`tslib`).

### Console build and test tools

Not shipped: 358 packages. MIT 291, Apache-2.0 22, MPL-2.0 14 (`axe-core`,
`@axe-core/playwright`, the `lightningcss` builds), ISC 13, BSD-2-Clause 8,
BSD-3-Clause 4, BlueOak-1.0.0 3, Python-2.0 1 (`argparse`), CC-BY-4.0 1
(`caniuse-lite`), MIT or CC0-1.0 1.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `vite`, `@vitejs/plugin-react` | 8.4.1, 6.3.1 | MIT | Build | 78 and 10 authors |
| `orval` | 8.52.0 | MIT | API client from the contract | 72 authors |
| `typescript` | 6.0.3 | Apache-2.0 | Type checks | Microsoft |
| `vitest`; `jsdom` | 5.1.2; 31.0.1 | MIT | Unit tests | 62; 23 authors |
| `ajv`; `yaml` | 8.20.0; 2.9.1 | MIT; ISC | Unit tests: every answer held to the contract | 4 authors in 12 months; `yaml`: **one maintainer**, in the lock file already as part of `orval` |
| `@testing-library/react`, `dom` | 16.3.3, 10.4.2 | MIT | Unit tests | **Quiet** |
| `@playwright/test` and image `playwright:v1.65.2-noble` | 1.65.2, image by digest | Apache-2.0 | Browser tests | Microsoft |
| `@axe-core/playwright`, `axe-core` | 4.14.1 | MPL-2.0 | Accessibility | Deque, 5 authors |
| `eslint`, `@eslint/js`, `typescript-eslint`, `eslint-plugin-react-hooks`, `globals` | 10.16.0, 10.0.1, 8.74.0, 7.1.1, 17.15.0 | MIT | Lint | Many authors |
| `@types/react`, `react-dom`, `node` | 19.3.3, 19.3.0, 26.6.11 | MIT | Types | DefinitelyTyped |

Overrides hold `minimatch` 11.0.10, `@eslint/config-array` 0.23.6, `ignore`
7.0.14 and `brace-expansion` 5.0.13 until newer releases are two weeks old.
Playwright downloads Chromium from its own host, unchecked by us.

## Packaging and releases

Not shipped.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| Helm | v4.3.1 | Apache-2.0 | Chart lint, package, push | CNCF graduated |
| kubeconform; schemas `yannh/kubernetes-json-schema` | v0.8.0; commit `c416d7b` | Apache-2.0 | Validates rendered manifests; the schemas are kept in `build/chart/schemas` | **Effectively one maintainer**; quiet |
| ko | v0.19.1 | Apache-2.0 | Builds the images | CNCF sandbox |
| distroless `static-debian13:nonroot` | by digest | Apache-2.0 | Base image, no shell | Google |
| goreleaser (open-source) | v2.20.0 | MIT | Binaries, archives, SBOMs | **One maintainer wrote over half**; no paid feature used |
| syft | v1.57.0 | Apache-2.0 | SPDX SBOMs | One vendor (Anchore) |
| cosign | v3.1.4 | Apache-2.0 | Keyless signatures, attestations | Sigstore |
| docker buildx | the runner's | Apache-2.0 | Tags release images | Docker; **not pinned** |

syft runs with its update check off; that it makes no request is untested.

## Tests and stands

Not shipped.

| Name | Version | Licence | Why | Health |
|---|---|---|---|---|
| `talos/pkg/machinery` | v1.13.12; v1.14.7 | MPL-2.0 | Allow-lists of the 1.13 and 1.14 lines | As the machinery |
| `talosctl`; Talos image | v1.13.12, v1.14.5 | MPL-2.0 | Stand tests; checksums checked | As the machinery |
| `kubectl` | v1.37.2 | Apache-2.0 | Stand tests | Kubernetes project |
| `golang.org/x/tools`; `x/crypto/bcrypt` | past v0.52.0; v0.60.0 | BSD-3-Clause | Code checks; Dex passwords (the module ships, above) | Go team |
| `postgres:18.6-trixie` | by digest | PostgreSQL License | PostgreSQL store suite | PostgreSQL project |
| `registry` (distribution); `registry.k8s.io/pause` | 3.1.2; 3.10.1 | Apache-2.0 | Stand registry; stand-in container | CNCF; Kubernetes |
| `busybox` (Docker official image) | 1.37.0 | GPL-2.0 | DNS-down stand test | Docker official image |
| `ghcr.io/dexidp/dex`; `quay.io/keycloak/keycloak` | v2.46.1; 26.8.2 | Apache-2.0 | Test identity providers | CNCF |
| Debian `trixie-20261104-slim` with `systemd`, `systemd-sysv`, `curl`, `sqlite3` | snapshot 2026-11-04 | Packages' own | Install test | Debian |
