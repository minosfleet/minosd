# minosd: every check is a make target, and CI runs the same targets.
#
#   make api-gen       regenerate api/openapi.yaml from api/main.tsp, then the Go code
#   make api-check     fail if the generated spec or Go code differs from the tree
#   make api-lint      lint api/openapi.yaml with the project ruleset
#   make api-breaking  fail on breaking changes against the last release
#   make test          go test ./..., and the tests behind build tags; not part
#                      of check, where race runs the same tests
#   make test-norace   the tagged tests, and the tests whose bounds hold only
#                      without the race detector, by name (part of check)
#   make test-one PKG=./internal/auth RUN=TestName
#                      one test of one package by its exact name (a subtest as
#                      TestName/sub); fails when no test of that name ran, so a
#                      typo cannot pass. Not part of check.
#   make test-pkg PKG=./internal/auth
#                      every test of one package (COUNT=n repeats it); fails
#                      when no test ran. Not part of check.
#   make web-test-one FILE=src/a.test.tsx[,src/b.test.tsx]
#                      the interface's unit tests of the files, each run a new
#                      process (COUNT=n repeats it, NAME=text keeps the tests
#                      whose name holds it); fails when no test ran. Not part
#                      of check.
#   make ci-lint       lint the GitHub workflows and the Dependabot settings
#   make ship-check    fail if a command other than the shipped ones builds without
#                      a tag, or the built interface carries the development server
#   make docs-links    fail if a relative link or #anchor in a Markdown file of the
#                      repository does not resolve
#   make docs-words    fail if a Markdown file is over its word cap or has none
#   make docs-tests    fail if a page shows a minosctl command, a setting, a default
#                      or an example that the programs do not take, or says another
#                      inventory of the attach than the code's
#   make ci-changes-test
#                      the table test of tools/ci-changes.sh, which says which
#                      groups of check a change needs
#   make check         all of the above, except api-gen and the test targets
#                      that say "not part of check", in five groups
#                      that CI runs as parallel jobs (see below): check-contract,
#                      check-go, check-stores, check-web, check-hub; each runs
#                      alone too
#
# The targets of the hub (build, vet, race, store-gen, store-check) are further
# down in this file; make check runs them too, except store-gen.

#   make stand-check   attach and detach on real Talos clusters; not part of check
#   make stand-upgrade attach, upgrade Talos 1.13 to 1.14, detach; not part of check
#   make stand-apply   the agent's manage mode on the QEMU stands; not part of check
#   make stand-e2e-apply
#                      the end-to-end run with apply requests through the API;
#                      not part of check
#   make stand-ci      the end-to-end stand test on a Talos cluster in Docker made
#                      for the run and destroyed after it (Linux; CI)
#   make stand-upgrade-after-detach
#                      attach and detach, then upgrade 1.13 to 1.14 with talosctl
#                      alone; not part of check

# Not part of "make check", because they take long; CI runs them in a
# workflow of their own when the model or its tools change. The targets and
# the pinned tools are in docs/design/link-protocol.mk:
#
#   make model-check          check the protocol model of the agent link with TLC
#   make model-check-mutants  prove that each property and rule of that model can fail
#   make model-check-run      check the model of the agent's request run, and its broken variants

# Recipes stop on errors explicitly (&&, || exit 1): GNU Make 3.81, the one
# macOS ships, ignores .SHELLFLAGS, so "set -e" cannot be relied on.
SHELL := /bin/bash
.DEFAULT_GOAL := check

# The exact Go toolchain; go.mod names the same one. The go command fetches it
# from the module proxy and verifies its checksum.
export GOTOOLCHAIN := go1.27.5

# Checks send nothing to third parties. Redocly CLI reports usage to its
# vendor and looks for a newer version unless told not to; api/redocly.yaml
# switches the telemetry off as well.
# One check tells a third party something: make vulncheck asks the Go
# vulnerability database for the entries that affect the module versions in
# use (see its section at the end of this file).
export REDOCLY_TELEMETRY := off
export REDOCLY_SUPPRESS_UPDATE_NOTICE := true

API_DIR      := api
SPEC         := $(API_DIR)/openapi.yaml
BASELINE     := $(API_DIR)/baseline/openapi.yaml
# Breaking changes accepted on review, one per line, read by oasdiff for both
# errors and warnings (see the file for the format).
ACCEPTED     := $(API_DIR)/baseline/accepted-breaks.md
# Enums in responses are open (README: "Enum values"): a value added to one
# is information, not a break. Removing a value stays a break. oasdiff's
# file takes no comments, so the reason lives here.
LEVELS       := $(API_DIR)/baseline/severity-levels.txt
NODE_STAMP   := $(API_DIR)/node_modules/.package-lock.json
TSP          := $(API_DIR)/node_modules/.bin/tsp
REDOCLY      := $(API_DIR)/node_modules/.bin/redocly
OAPI_CODEGEN := go tool oapi-codegen
OASDIFF      := go tool oasdiff
SERVER_GEN   := internal/api/server/server.gen.go
CLIENT_GEN   := internal/api/client/client.gen.go
# Scratch output of the checks: ignored by git (tmp/) and by the go tool (_),
# and overwritten on each run.
WORK         := tmp/_api

# Workflow linters, downloaded once from their releases into .tools/ (ignored
# by git) and checked against the pinned sha256 of the build for this
# platform. actionlint is not a tool in go.mod: it needs a version of
# go.yaml.in/yaml/v4 that the module graph of the code does not allow.
ACTIONLINT_VERSION := 1.7.12
ZIZMOR_VERSION     := 1.32.0
UNAME_SM           := $(shell uname -s)-$(shell uname -m)
ifeq ($(UNAME_SM),Linux-x86_64)
  ACTIONLINT_OSARCH := linux_amd64
  ACTIONLINT_SHA256 := 8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8
  ZIZMOR_TARGET     := x86_64-unknown-linux-gnu
  ZIZMOR_SHA256     := bb110cc765eca9cd7efb2e284a956be5974c60027b0970f16397d86208a9957b
else ifeq ($(UNAME_SM),Linux-aarch64)
  ACTIONLINT_OSARCH := linux_arm64
  ACTIONLINT_SHA256 := 325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6
  ZIZMOR_TARGET     := aarch64-unknown-linux-gnu
  ZIZMOR_SHA256     := cb152b207f815116d7fa1c1ee4614f61578803351395052908095e79adfd9fd0
else ifeq ($(UNAME_SM),Darwin-arm64)
  ACTIONLINT_OSARCH := darwin_arm64
  ACTIONLINT_SHA256 := aba9ced2dee8d27fecca3dc7feb1a7f9a52caefa1eb46f3271ea66b6e0e6953f
  ZIZMOR_TARGET     := aarch64-apple-darwin
  ZIZMOR_SHA256     := 6efed18c4539a663fd3c851a2be9533fd8456c4e646d9416206da059154a0d3c
else ifeq ($(UNAME_SM),Darwin-x86_64)
  ACTIONLINT_OSARCH := darwin_amd64
  ACTIONLINT_SHA256 := 5b44c3bc2255115c9b69e30efc0fecdf498fdb63c5d58e17084fd5f16324c644
  ZIZMOR_TARGET     := x86_64-apple-darwin
  ZIZMOR_SHA256     := 6983143c719ada6845a69cc4dd2bacc215f971662fecd8bbd2678388e5ce5969
endif
ACTIONLINT_URL := https://github.com/rhysd/actionlint/releases/download/v$(ACTIONLINT_VERSION)/actionlint_$(ACTIONLINT_VERSION)_$(ACTIONLINT_OSARCH).tar.gz
ACTIONLINT     := .tools/actionlint-$(ACTIONLINT_VERSION)/actionlint
ZIZMOR_URL     := https://github.com/zizmorcore/zizmor/releases/download/v$(ZIZMOR_VERSION)/zizmor-$(ZIZMOR_TARGET).tar.gz
ZIZMOR         := .tools/zizmor-$(ZIZMOR_VERSION)/zizmor
SHA256SUM      := $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo shasum -a 256)

# $(call sha256-is,FILE,SHA256): a shell condition, true only when the sha256
# of FILE is the pin SHA256, compared as text. "sha256sum -c" is not used: the
# "shasum -c" of macOS only warns about a malformed checksum line, such as a
# pin that is too short, and reports success.
sha256-is = { got=$$($(SHA256SUM) < $(1) | cut -d' ' -f1); [ -n "$$got" ] && [ "$$got" = "$(2)" ]; }

# Downloads of pinned tools. curl's --retry alone retries only what it rates
# transient (a timeout, 408, 429, 5xx); a release host also answers other
# errors now and then (a 618 from GitHub's release storage was seen in CI),
# so every failure is tried again, three times, two seconds apart. The
# checksum check after the download stays what decides.
FETCH_CURL := curl -fsSL --retry 3 --retry-all-errors --retry-delay 2

# $(call fetch-tool,URL,SHA256): download the release archive URL, refuse it
# unless its sha256 is SHA256, and unpack the binary named like the target
# ($@) into the target's directory. A download that does not match is
# deleted, never run.
define fetch-tool
@[ -n "$(2)" ] || { echo "no pinned build of $(@F) for $(UNAME_SM)"; exit 1; }
mkdir -p $(@D)
$(FETCH_CURL) -o $(@D)/download.tar.gz $(1) || exit 1; \
if ! $(call sha256-is,$(@D)/download.tar.gz,$(2)); then \
  rm -f $(@D)/download.tar.gz; echo "checksum mismatch for $(1)"; exit 1; fi; \
tar -xzf $(@D)/download.tar.gz -C $(@D) $(@F) || exit 1; \
rm -f $(@D)/download.tar.gz
endef

.PHONY: check api-gen api-check api-lint api-breaking test test-tagged test-norace test-one test-pkg ci-lint docs-links docs-words docs-tests quick quick-api

# make check is the whole set, in five groups. CI runs each group as a job
# of its own, in parallel, and tools/ci-changes.sh says which groups a change
# needs (check-contract runs on every change):
#
#   check-contract  the API contract and its gates, the lint of the workflows,
#                   the links and word caps of the docs, their commands
#                   and settings, the chart, the tables of
#                   tools/ci-changes.sh and tools/go-shard.sh, the
#                   release's references
#   check-go        check-go-static and check-go-tests:
#     check-go-static   format, vet, the generated store and protocol code,
#                       the allow-list, govulncheck
#     check-go-tests    every test under the race detector (race) and the
#                       tests the race run cannot hold (test-norace); CI
#                       runs them as shards, make check-go-shard SHARD=I/N
#   check-stores    the PostgreSQL store and sign-in at Dex, in containers
#   check-web       the interface: lint, types, unit tests, build, size
#                   budget, smoke (check-web-main) and timing (web-timing)
#                   in a browser
#   check-hub       the hub binary with the interface embedded: its build,
#                   its Go tests and browser smoke, what ships, the attach
#                   inventory of the interface
#
# Each section below adds its targets to its group. make runs the
# prerequisites of a target in the order written, one at a time.
CHECK_GROUPS := check-contract check-go check-stores check-web check-hub
.PHONY: $(CHECK_GROUPS) ci-changes-test go-shard-test check-go-static check-go-tests check-go-shard print-go-shard-targets
check: $(CHECK_GROUPS)

check-contract: api-check api-lint api-breaking ci-lint docs-links docs-words docs-tests ci-changes-test go-shard-test

# Node tools come from the committed lock file only, without install scripts.
$(NODE_STAMP): $(API_DIR)/package.json $(API_DIR)/package-lock.json
	cd $(API_DIR) && npm ci --ignore-scripts --no-audit --no-fund
	touch $@

api-gen: $(NODE_STAMP)
	mkdir -p $(WORK)/gen
	$(TSP) compile $(API_DIR) --output-dir $(WORK)/gen >/dev/null
	cp $(WORK)/gen/openapi.yaml $(SPEC)
	$(OAPI_CODEGEN) -config $(API_DIR)/codegen/server.yaml -o $(SERVER_GEN) $(SPEC)
	$(OAPI_CODEGEN) -config $(API_DIR)/codegen/client.yaml -o $(CLIENT_GEN) $(SPEC)
	@echo "api-gen: $(SPEC), $(SERVER_GEN), $(CLIENT_GEN) regenerated"

# Regenerate into $(WORK)/check and compare with the tree. The Go code is
# generated from the committed spec, so a stale spec and stale Go code are
# reported separately.
api-check: $(NODE_STAMP)
	mkdir -p $(WORK)/check
	fail=0; \
	$(TSP) compile $(API_DIR) --output-dir $(WORK)/check >/dev/null || exit 1; \
	if ! diff -u $(SPEC) $(WORK)/check/openapi.yaml; then \
	  echo "api-check: $(SPEC) differs from what $(API_DIR)/main.tsp generates; run make api-gen"; fail=1; fi; \
	$(OAPI_CODEGEN) -config $(API_DIR)/codegen/server.yaml -o $(WORK)/check/server.gen.go $(SPEC) || exit 1; \
	$(OAPI_CODEGEN) -config $(API_DIR)/codegen/client.yaml -o $(WORK)/check/client.gen.go $(SPEC) || exit 1; \
	if ! diff -u $(SERVER_GEN) $(WORK)/check/server.gen.go; then \
	  echo "api-check: $(SERVER_GEN) differs from what $(SPEC) generates; run make api-gen"; fail=1; fi; \
	if ! diff -u $(CLIENT_GEN) $(WORK)/check/client.gen.go; then \
	  echo "api-check: $(CLIENT_GEN) differs from what $(SPEC) generates; run make api-gen"; fail=1; fi; \
	if [ "$$fail" -ne 0 ]; then exit 1; fi; \
	echo "api-check: generated spec and Go code match the tree"

# The lint runs only with every rule of the contract switched on as an error
# and with telemetry off: check-config.js refuses anything else.
api-lint: $(NODE_STAMP)
	@node $(API_DIR)/lint/check-config.js
	$(REDOCLY) lint --config $(API_DIR)/redocly.yaml $(SPEC)

# Compare with the spec at the last release tag; warnings fail as well as
# errors. Before the first release there is no tag, and the committed
# baseline file stands in for it. The gate refuses to guess: a shallow clone
# or tags that exist but are not reachable fail, and once a release tag
# exists the baseline file must be gone.
api-breaking:
	mkdir -p $(WORK)
	if [ "$$(git rev-parse --is-shallow-repository 2>/dev/null)" = true ]; then \
	  echo "api-breaking: shallow clone; fetch the full history and tags (git fetch --unshallow --tags)"; exit 1; fi; \
	tag=$$(git describe --tags --abbrev=0 --match 'v*' 2>/dev/null || true); \
	if [ -n "$$tag" ]; then \
	  if [ -e $(BASELINE) ]; then \
	    echo "api-breaking: release tag $$tag exists; delete $(BASELINE), the gate compares with the tag"; exit 1; fi; \
	  echo "api-breaking: comparing $(SPEC) with the spec at release tag $$tag"; \
	  git show "$$tag:$(SPEC)" > $(WORK)/base.yaml || exit 1; \
	else \
	  if [ -n "$$(git tag --list 'v*' 2>/dev/null)" ]; then \
	    echo "api-breaking: release tags exist but none is reachable from HEAD; refusing to fall back to $(BASELINE)"; exit 1; fi; \
	  echo "api-breaking: no release tag yet; comparing $(SPEC) with the committed baseline $(BASELINE)"; \
	  cp $(BASELINE) $(WORK)/base.yaml || exit 1; \
	fi; \
	if ! $(OASDIFF) breaking $(WORK)/base.yaml $(SPEC) --fail-on WARN --severity-levels $(LEVELS) \
	    --err-ignore $(ACCEPTED) --warn-ignore $(ACCEPTED); then \
	  echo "api-breaking: breaking changes found (errors or warnings); a change accepted on review goes into $(ACCEPTED)"; exit 1; fi; \
	echo "api-breaking: no breaking change"

# Every test without the race detector. Not part of check: race runs the
# same tests, and test-norace what the race run cannot hold.
test: test-tagged
	go test -count=1 ./...

# The tests behind a build tag, which go test ./... does not see: the
# development server of the interface, which exists only under its tag (see
# ship-check); the development commands under theirs (the reader of the
# chart's NetworkPolicy that chart-check runs, the unpacker, and the check of
# the agent's image); the agent's manage mode, and the groups its access
# signs for in that mode.
test-tagged:
	go test -count=1 -tags devserver ./web/devserver
	go test -count=1 -tags devtool ./build/chart/netpol ./tools/unpackzip ./build/image/agentcheck ./build/image/clientscheck ./build/release/draftcheck ./tools/licences
	go test -count=1 -tags manage ./cmd/minosd-agent/ ./internal/agent/talosaccess/

# What the race run of check cannot hold: the tagged tests, and the tests
# whose bounds of memory or time hold only without the race detector (it
# allocates for itself and slows the hub several times), run here without
# it, each by name. A name that no longer runs fails, so a renamed test is
# not lost. A test that learns to skip or loosen under the race detector
# (raceDetector in internal/hub/apiserver, raceBuild in
# internal/api/conformance) is named here.
#   TestAWideSnapshotIsDerivedInItsOwnSize   the 32 MiB allocation bound
#   TestTheWorstViewFitsTheHub               skipped under race: the memory of the worst view
#   TestASearchOfAThousandMachines           the 50 ms budget of a search
#   TestASnapshotOfTheLinkIsWhatTheAPIShows  the 2 s bound (10 s under race)
#   TestReadImportNearTheBoundStaysWithinItWithReasons, TestReadImportHoldsTheRenderingsToTheReadsBound
#                                            skipped under race: reads of a whole import's size
NORACE_TESTS := \
  ./internal/hub/apiserver:TestAWideSnapshotIsDerivedInItsOwnSize \
  ./internal/hub/apiserver:TestTheWorstViewFitsTheHub \
  ./internal/api/conformance:TestASearchOfAThousandMachines \
  ./internal/api/conformance:TestASnapshotOfTheLinkIsWhatTheAPIShows \
  ./internal/agent/compare:TestReadImportNearTheBoundStaysWithinItWithReasons \
  ./internal/agent/compare:TestReadImportHoldsTheRenderingsToTheReadsBound
test-norace: test-tagged test-norace-named
.PHONY: test-norace-named
test-norace-named:
	@for t in $(NORACE_TESTS); do \
	  pkg=$${t%%:*}; name=$${t#*:}; echo "go test -count=1 -v -run '^$$name\$$' $$pkg"; \
	  out=$$(go test -count=1 -v -run "^$$name\$$" $$pkg 2>&1); rc=$$?; \
	  printf '%s\n' "$$out"; \
	  if [ $$rc -ne 0 ]; then exit $$rc; fi; \
	  printf '%s\n' "$$out" | grep -q -- "^--- PASS: $$name " || { echo "test-norace: $$name did not run in $$pkg"; exit 1; }; \
	done

# The table of tools/ci-changes.sh: which groups of check a change needs.
ci-changes-test:
	tools/ci-changes-test.sh

# The Go tests of check-go-tests as shards (tools/go-shard.sh), for CI's
# parallel jobs: make check-go-shard SHARD=I/N runs shard I of N, and the
# shards 1..N together run every package of "go list ./..." under the race
# detector and every target of GO_SHARD_TARGETS, each exactly once
# (go-shard-test proves it). The units are weighed by
# tools/go-shard-weights.txt. Every unit runs even when an earlier one
# failed, so that one job reports every failure of its shard. A part of a
# package split by tools/go-shard-split.txt runs beside the race run, as a
# go test of its own over the tests named at its place in the package's
# sorted list; its output follows the race run's, with the time it took.
GO_SHARD_TARGETS := test-tagged test-norace-named
# go test's own bound per package is 10 minutes; internal/link,
# internal/api/conformance and internal/hub/apiserver under -race take
# 720-800 s on the runners, and two of them were timed out at 15 minutes.
# The bound stays a bound under the job's own 30 minutes: a package that
# hangs still fails, and says where.
GO_SHARD_TIMEOUT := 25m
# The race runs collect their garbage less often than Go does by itself
# (100). In the longest test of internal/agent/apply more than half of the
# processor time was the collector's, over a heap of some 80 MiB; at 400 it
# took a third less time and 40 MiB more (measured without the race
# detector). The tests that hold a figure of memory count what was
# allocated, or collect the garbage themselves before they read the heap:
# this changes neither.
GO_SHARD_GOGC := 400
check-go-shard:
	@[ -n "$(SHARD)" ] || { echo "check-go-shard: give SHARD=I/N"; exit 2; }
	@units=$$(tools/go-shard.sh $(SHARD) $(GO_SHARD_TARGETS)) || exit 1; \
	pkgs=$$(printf '%s\n' "$$units" | grep -v -e '^make:' -e '#' || true); \
	parts=$$(printf '%s\n' "$$units" | grep '#' || true); \
	targets=$$(printf '%s\n' "$$units" | sed -n 's/^make://p'); \
	echo "check-go-shard $(SHARD):" $$pkgs $$parts $$(printf 'make:%s ' $$targets); \
	rc=0; out=$$(mktemp -d) || exit 1; pids=; \
	for u in $$parts; do \
	  ( pkg=$${u%%#*}; part=$${u#*#}; i=$${part%/*}; k=$${part#*/}; start=$$(date +%s); \
	    names=$$(CGO_ENABLED=1 go test -race -list '.*' $$pkg | grep -E '^(Test|Example|Fuzz)' | sort | awk -v i=$$i -v k=$$k '(NR - 1) % k == i - 1' | paste -sd '|' -); \
	    r=0; if [ -n "$$names" ]; then GOGC=$(GO_SHARD_GOGC) CGO_ENABLED=1 go test -count=1 -race -timeout $(GO_SHARD_TIMEOUT) -run "^($$names)\$$" $$pkg || r=1; \
	    else echo "check-go-shard: $$u has no tests"; fi; \
	    echo "check-go-shard: $$u took $$(( $$(date +%s) - start ))s"; exit $$r ) >"$$out/part-$$(echo $$u | tr './#' '___')" 2>&1 & \
	  pids="$$pids $$!"; \
	done; \
	if [ -n "$$pkgs" ]; then GOGC=$(GO_SHARD_GOGC) CGO_ENABLED=1 go test -count=1 -race -timeout $(GO_SHARD_TIMEOUT) $$pkgs || rc=1; fi; \
	for p in $$pids; do wait $$p || rc=1; done; \
	echo "check-go-shard: the race run ended"; \
	for u in $$parts; do f="$$out/part-$$(echo $$u | tr './#' '___')"; \
	  if [ -s "$$f" ]; then cat "$$f"; else echo "check-go-shard: $$u wrote nothing"; rc=1; fi; \
	done; rm -r -- "$${out:?}"; \
	for t in $$targets; do \
	  start=$$(date +%s); $(MAKE) --no-print-directory $$t || rc=1; \
	  echo "check-go-shard: make:$$t took $$(( $$(date +%s) - start ))s"; \
	done; \
	exit $$rc

print-go-shard-targets:
	@echo $(GO_SHARD_TARGETS)

go-shard-test:
	tools/go-shard-test.sh

# One test by its exact name, for runs on the project's runner that need a
# single test (a mutation seen red, a flaky test repeated): the runner passes
# make arguments only. -v so that the test's "--- PASS" or "--- FAIL" line is
# in the log; a name that matches nothing fails instead of passing.
test-one:
	@[ -n "$(PKG)" ] && [ -n "$(RUN)" ] || { echo "test-one: give PKG=./path and RUN=TestName"; exit 2; }
	@out=$$(go test -count=$(or $(COUNT),1) -v -run '^$(subst /,$$/^,$(RUN))$$' $(PKG) 2>&1); rc=$$?; \
	printf '%s\n' "$$out"; \
	if [ $$rc -ne 0 ]; then exit $$rc; fi; \
	printf '%s\n' "$$out" | grep -q -- '^--- PASS: $(firstword $(subst /, ,$(RUN))) ' || { echo "test-one: no test named $(RUN) ran in $(PKG)"; exit 1; }

# Every test of one package, for runs on the project's runner (test-one
# needs a name, and an empty or pattern RUN is refused there). A package
# with no test fails instead of passing.
test-pkg:
	@[ -n "$(PKG)" ] || { echo "test-pkg: give PKG=./path"; exit 2; }
	@out=$$(go test -count=$(or $(COUNT),1) -v $(PKG) 2>&1); rc=$$?; \
	printf '%s\n' "$$out"; \
	if [ $$rc -ne 0 ]; then exit $$rc; fi; \
	printf '%s\n' "$$out" | grep -q -- '^--- PASS: ' || { echo "test-pkg: no test ran in $(PKG)"; exit 1; }

# Every relative link and #anchor in the Markdown files (README.md, docs/,
# api/README.md, web/README.md and the rest; not test data or installed
# packages) must name a file and a heading that exist. The test of
# tools/doclinks reads them; links to other sites are not followed. go test
# ./... runs it too.
docs-links:
	go test -count=1 ./tools/doclinks

# docs-words: fail when a Markdown file of the repository is over its word
# cap or has none (tools/docwords/caps.go; every ADR: 360 words).
# The generated attach inventory and CHANGELOG.md are not counted.
docs-words:
	go test -count=1 ./tools/docwords

# docs-tests: the pages held to the programs: every minosctl command they
# show, the description's example, the hub's settings and the log lines they
# name, the inventory of an attach and the bound of a detach, the headers of
# the interface. The tests are the TestDocs... of the three packages: a test
# that reads a page takes that name, and runs here also when only a page
# changed.
docs-tests:
	go test -count=1 -run '^TestDocs' ./cmd/minosctl ./internal/hub ./internal/attach

$(ACTIONLINT):
	$(call fetch-tool,$(ACTIONLINT_URL),$(ACTIONLINT_SHA256))

$(ZIZMOR):
	$(call fetch-tool,$(ZIZMOR_URL),$(ZIZMOR_SHA256))

# actionlint runs without shellcheck and pyflakes, so that the result is the
# same on every machine. zizmor runs offline: it audits the files only and
# calls no API. Its default policy requires every action pinned by commit.
ci-lint: $(ACTIONLINT) $(ZIZMOR)
	$(ACTIONLINT) -shellcheck= -pyflakes=
	$(ZIZMOR) --offline --no-progress .github

# ---------------------------------------------------------------------------
# The hub: the binary and its store.
#
#   make build         build cmd/minosd without cgo and with the web interface
#                      embedded, as releases do, and fail unless the binary
#                      carries the interface of web/dist
#   make fmt-check     every tracked Go file is gofmt-clean
#   make vet           go vet ./...
#   make race          go test -race ./...
#   make store-gen     regenerate the Go code of the store's SQL queries
#   make store-check   fail if that code differs from what the SQL generates

# sqlc turns the SQL of the store into Go. Like the workflow linters it is a
# release archive checked against a pinned sha256, not a tool in go.mod: its
# module graph is large and would raise versions the code is built with.
SQLC_VERSION := 1.31.1
ifeq ($(UNAME_SM),Linux-x86_64)
  SQLC_OSARCH := linux_amd64
  SQLC_SHA256 := 497ae4fcdfa64c5b0c311ffe4c2bd991e43991e82e5367792ed78bc2dca27354
else ifeq ($(UNAME_SM),Linux-aarch64)
  SQLC_OSARCH := linux_arm64
  SQLC_SHA256 := b7cae247740d0c51a1e657479e5b2d21e6fef428f596682a01bc55bf4ab8a23d
else ifeq ($(UNAME_SM),Darwin-arm64)
  SQLC_OSARCH := darwin_arm64
  SQLC_SHA256 := 21602158c99eb1f2bae197a66abfb1941d1e9e50b23125bb193349c6b1acc71e
else ifeq ($(UNAME_SM),Darwin-x86_64)
  SQLC_OSARCH := darwin_amd64
  SQLC_SHA256 := c5af76772e3785d21663a62697056b383f07629979b1bd25b93872e73dbd519b
endif
SQLC_URL     := https://github.com/sqlc-dev/sqlc/releases/download/v$(SQLC_VERSION)/sqlc_$(SQLC_VERSION)_$(SQLC_OSARCH).tar.gz
SQLC         := .tools/sqlc-$(SQLC_VERSION)/sqlc
STORE_SQLITE := internal/store/sqlite
STORE_WORK   := tmp/_store

.PHONY: build fmt-check vet race store-gen store-check

check-go: check-go-static check-go-tests
check-go-static: fmt-check vet store-check
check-go-tests: race test-norace
check-hub: build

# The binary must build without cgo: it is shipped static. The tag webui
# embeds the production build of the interface (web/embed_built.go); without
# it the binary carries a page that says the interface is not built in, so
# that "go build ./..." works without Node.
build: web-build
	mkdir -p $(STORE_WORK)
	CGO_ENABLED=0 go build -tags webui -o $(STORE_WORK)/minosd ./cmd/minosd
	build/interface-check.sh $(WEB_DIR)/dist $(STORE_WORK)/minosd
	@echo "build: cmd/minosd builds without cgo, with the interface"

# gofmt of the Go toolchain that builds the tree: another gofmt on the
# PATH (a package manager's, of another Go version) formats otherwise.
GOFMT := $(shell go env GOROOT)/bin/gofmt

# quick: what a push runs first (the pre-push hook of the workspace runs
# `make quick` when the target exists), each check a few seconds and safe
# on a laptop: Go formatting, the word caps of the docs, and, when the
# branch changes api/ against origin/main, the contract's lint and its
# generated files. The rest is CI's. No $(MAKE) in a recipe: the hook
# asks `make -n quick` first, and make -n runs a recipe line that holds
# $(MAKE).
quick: fmt-check docs-words quick-api
	@echo "quick: passed"

quick-api:
	@if git diff --quiet origin/main...HEAD -- api/ 2>/dev/null; then \
	  echo "quick-api: api/ unchanged against origin/main"; \
	else \
	  make --no-print-directory api-lint api-check; \
	fi

# Every Go file git tracks is as gofmt writes it. The list comes from git so
# that node_modules and downloaded tools are not read; a failure of git or of
# gofmt itself fails the target, not only a file that differs.
fmt-check:
	@files=$$(git ls-files '*.go') || { echo "fmt-check: git ls-files failed"; exit 1; }; \
	[ -n "$$files" ] || { echo "fmt-check: git lists no Go files"; exit 1; }; \
	bad=$$($(GOFMT) -l $$files) || { echo "fmt-check: gofmt failed"; exit 1; }; \
	if [ -n "$$bad" ]; then echo "fmt-check: not formatted (run gofmt -w):"; echo "$$bad"; exit 1; fi; \
	echo "fmt-check: every tracked Go file is gofmt-clean"

# The stand tests are behind a build tag and no check runs them: they are
# compiled and vetted here, so that they do not rot between stand runs.
vet:
	go vet ./...
	go vet -tags stand ./internal/attach/
	go vet -tags stand ./internal/agent/apply/
	go vet -tags manage ./cmd/minosd-agent/ ./internal/agent/talosaccess/

# The hub answers many requests at once, elects a leader and streams events:
# the tests run once more with the race detector, which needs cgo. PKG names
# one package pattern. The bound is the shards': the largest packages take
# more than go test's ten minutes on a busy machine.
race:
	CGO_ENABLED=1 go test -count=1 -race -timeout $(GO_SHARD_TIMEOUT) $(or $(PKG),./...)

# The stateful fuzzer of the agent link (internal/link/link_fuzz_test.go).
# Its seeds run in every "go test"; this target searches beyond them for
# FUZZTIME: the default 60s is a smoke run, a search is FUZZTIME=30m or
# more on a machine with many cores. An input that looks new is
# minimized with at most 20 runs: coverage through the store is noisy, and
# the default minute of minimizing per input would take most of the run. A
# failing input is written to internal/link/testdata/fuzz/FuzzTheLink/ and
# printed here, so that a remote run brings it back in its log.
FUZZTIME ?= 60s
FUZZ_LINK_CORPUS := internal/link/testdata/fuzz/FuzzTheLink
.PHONY: fuzz-link
fuzz-link:
	@go test -count=1 -run '^$$' -fuzz '^FuzzTheLink$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 20x ./internal/link/ || { \
	  status=$$?; for f in $(FUZZ_LINK_CORPUS)/*; do [ -f "$$f" ] && { echo "== $$f"; cat "$$f"; }; done; exit $$status; }

# Every fuzz target of the module, FUZZTIME each, one after another: what
# the hub and the agent take from others (an owner's intent, a machine's
# configuration, a description, the agent link). All run even when one
# fails, and each failing input is printed: committed under the package's
# testdata/fuzz/ with the fix, it runs in every "go test" from then on.
# The targets are found in the sources, so a new one is never left out.
# "go test" builds each package once; FUZZ=REGEX picks targets by "package name".
FUZZ ?= .
.PHONY: fuzz
fuzz:
	@targets=$$(grep -rnoE '^func Fuzz[A-Za-z0-9_]+' --include='*_test.go' internal cmd web/*.go web/devserver \
	  | sed -E 's#^(.*)/[^/]+:[0-9]+:func (Fuzz.*)$$#./\1 \2#' | grep -E -- '$(FUZZ)' | sort); \
	[ -n "$$targets" ] || { echo "fuzz: no target matches FUZZ=$(FUZZ)"; exit 1; }; \
	echo "$$targets" | { rc=0; n=0; while read -r pkg name; do n=$$((n + 1)); \
	  echo "fuzz: $$name in $$pkg for $(FUZZTIME)"; \
	  before=$$(ls "$$pkg/testdata/fuzz/$$name" 2>/dev/null | sort); \
	  go test -count=1 -run '^$$' -fuzz "^$$name\$$" -fuzztime $(FUZZTIME) -fuzzminimizetime 20x "$$pkg" </dev/null || { rc=1; \
	    echo "fuzz: $$name FAILED"; \
	    for f in $$(ls "$$pkg/testdata/fuzz/$$name" 2>/dev/null); do \
	      echo "$$before" | grep -qxF "$$f" || { echo "== $$pkg/testdata/fuzz/$$name/$$f"; cat "$$pkg/testdata/fuzz/$$name/$$f"; }; done; }; \
	done; echo "fuzz: $$n targets"; exit $$rc; }

# A measurement, not a check: what a commit of the store costs on the disk
# under MINOSD_COMMIT_COST_DIR (default: the temporary directory), and what
# the hub takes to publish the snapshot of a cluster of 200 machines there.
# The line of df says which file system that is.
.PHONY: commit-cost
commit-cost:
	@df -T "$${MINOSD_COMMIT_COST_DIR:-$${TMPDIR:-/tmp}}" 2>/dev/null || df "$${MINOSD_COMMIT_COST_DIR:-$${TMPDIR:-/tmp}}"
	MINOSD_COMMIT_COST=1 go test -count=1 -v -run '^TestCommitCost$$' ./internal/store/sqlite
	MINOSD_COMMIT_COST=1 go test -count=1 -v -run '^TestPublicationCost$$' ./internal/hub

# A measurement, not a check: many clusters publishing snapshots at once into
# one store under MINOSD_COMMIT_COST_DIR, the hub's capacity.
.PHONY: publish-load
publish-load:
	@df -T "$${MINOSD_COMMIT_COST_DIR:-$${TMPDIR:-/tmp}}" 2>/dev/null || df "$${MINOSD_COMMIT_COST_DIR:-$${TMPDIR:-/tmp}}"
	MINOSD_PUBLISH_LOAD=1 go test -count=1 -v -timeout 30m -run '^TestPublishLoad$$' ./internal/hub

$(SQLC):
	$(call fetch-tool,$(SQLC_URL),$(SQLC_SHA256))

store-gen: $(SQLC)
	cd $(STORE_SQLITE) && $(CURDIR)/$(SQLC) generate
	@echo "store-gen: $(STORE_SQLITE)/db regenerated"

# Generate into a copy and compare with the tree, so that a query or a
# migration cannot change without the Go code that runs it.
store-check: $(SQLC)
	rm -rf $(STORE_WORK)/sqlite && mkdir -p $(STORE_WORK)/sqlite
	cp -R $(STORE_SQLITE)/migrations $(STORE_SQLITE)/queries $(STORE_SQLITE)/sqlc.yaml $(STORE_WORK)/sqlite/
	cd $(STORE_WORK)/sqlite && $(CURDIR)/$(SQLC) generate || exit 1; cd $(CURDIR); \
	if ! diff -ru $(STORE_SQLITE)/db $(STORE_WORK)/sqlite/db; then \
	  echo "store-check: $(STORE_SQLITE)/db differs from what the SQL generates; run make store-gen"; exit 1; fi; \
	echo "store-check: the generated store code matches the tree"

# The PostgreSQL dialect of the store.
#
#   make store-gen             also regenerates its code (store-gen-postgres)
#   make store-check           also compares its code with the tree (store-check-postgres)
#   make store-postgres-test   the store's suite against PostgreSQL in a container,
#                              the link's tests named OnBothStores, then the API
#                              conformance tests on a hub whose store is that
#                              server (needs Docker; part of make check)
#
# The suite runs against a real server. The container is started from an image
# pinned by the digest of its multi-platform index, publishes its port on
# 127.0.0.1 only, has a password made for the run, and is removed when the target ends, also
# when it fails. The tests connect as a role that is no superuser and owns only
# the database of each test. Run inside a container (the project's CI runner
# runs each job in one, with the host's Docker socket), the port published on
# the host's loopback cannot be reached, so the tests connect to the server's
# address on its Docker network instead.
STORE_POSTGRES := internal/store/postgres
# PostgreSQL 18.6 (2026-08-13), Debian trixie; the tag's digest on 2026-11-06.
POSTGRES_IMAGE := postgres:18.6-trixie@sha256:e3d24f6906d0760bf4da0dae872415391ededefad23fd471c47dc53b0ddf3c42
POSTGRES_WORK  := $(STORE_WORK)/postgres-test

.PHONY: store-gen-postgres store-check-postgres store-postgres-test
store-gen: store-gen-postgres
store-check: store-check-postgres
check-stores: store-postgres-test

store-gen-postgres: $(SQLC)
	cd $(STORE_POSTGRES) && $(CURDIR)/$(SQLC) generate
	@echo "store-gen: $(STORE_POSTGRES)/db regenerated"

store-check-postgres: $(SQLC)
	rm -rf $(STORE_WORK)/postgres && mkdir -p $(STORE_WORK)/postgres
	cp -R $(STORE_POSTGRES)/migrations $(STORE_POSTGRES)/queries $(STORE_POSTGRES)/sqlc.yaml $(STORE_WORK)/postgres/
	cd $(STORE_WORK)/postgres && $(CURDIR)/$(SQLC) generate || exit 1; cd $(CURDIR); \
	if ! diff -ru $(STORE_POSTGRES)/db $(STORE_WORK)/postgres/db; then \
	  echo "store-check: $(STORE_POSTGRES)/db differs from what the SQL generates; run make store-gen"; exit 1; fi; \
	echo "store-check: the generated PostgreSQL store code matches the tree"

store-postgres-test:
	@command -v docker >/dev/null 2>&1 || { echo "store-postgres-test: docker is not on PATH: the PostgreSQL store is tested against a server in a container"; exit 1; }
	@docker info >/dev/null 2>&1 || { echo "store-postgres-test: docker is on PATH but does not answer"; exit 1; }
	rm -rf $(POSTGRES_WORK) && mkdir -p $(POSTGRES_WORK) && chmod 700 $(POSTGRES_WORK)
	@name=minosd-store-pg-$$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n'); work=$(CURDIR)/$(POSTGRES_WORK); \
	trap 'docker rm -f -v $$name >/dev/null 2>&1; rm -rf $$work' EXIT; \
	umask 077; password=$$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n'); \
	[ $${#password} -eq 32 ] || { echo "store-postgres-test: no password could be made"; exit 1; }; \
	printf 'POSTGRES_PASSWORD=%s\n' "$$password" > $$work/env; \
	echo "store-postgres-test: starting $$name from $(POSTGRES_IMAGE)"; \
	docker run -d --name $$name --label minosd=store-postgres-test --env-file $$work/env \
	  -p 127.0.0.1::5432 $(POSTGRES_IMAGE) >/dev/null || exit 1; \
	port=$$(docker port $$name 5432/tcp | sed -n 's/^127\.0\.0\.1:\([0-9][0-9]*\)$$/\1/p' | head -n 1); \
	[ -n "$$port" ] || { echo "store-postgres-test: the container publishes no port on 127.0.0.1"; exit 1; }; \
	ready=0; for i in $$(seq 1 60); do \
	  if docker exec $$name pg_isready -q -h 127.0.0.1 -U postgres; then ready=1; break; fi; sleep 1; done; \
	[ $$ready -eq 1 ] || { docker logs $$name 2>&1 | tail -n 20; echo "store-postgres-test: the server did not answer within 60 s"; exit 1; }; \
	host=127.0.0.1; \
	if [ -e /.dockerenv ]; then \
	  host=$$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' $$name | awk '{print $$1}'); port=5432; \
	  [ -n "$$host" ] || { echo "store-postgres-test: the container has no address on its network"; exit 1; }; \
	  echo "store-postgres-test: in a container: the server is reached at its address on its network, $$host"; fi; \
	printf 'postgres://postgres:%s@%s:%s/postgres?sslmode=disable\n' "$$password" "$$host" "$$port" > $$work/admin.dsn; \
	MINOSD_TEST_POSTGRES_DSN_FILE=$$work/admin.dsn MINOSD_REQUIRE_POSTGRES=1 CGO_ENABLED=1 \
	  go test -count=1 -race ./$(STORE_POSTGRES)/... || exit 1; \
	echo "store-postgres-test: the store passes its suite on PostgreSQL 18.6"; \
	MINOSD_TEST_POSTGRES_DSN_FILE=$$work/admin.dsn MINOSD_REQUIRE_POSTGRES=1 CGO_ENABLED=1 \
	  go test -count=1 -race -run 'OnBothStores' ./internal/link/ || exit 1; \
	echo "store-postgres-test: the link's decisions that run on both stores pass on PostgreSQL 18.6"; \
	MINOSD_TEST_POSTGRES_DSN_FILE=$$work/admin.dsn MINOSD_REQUIRE_POSTGRES=1 MINOSD_TEST_STORE=postgres CGO_ENABLED=1 \
	  go test -count=1 -race ./internal/api/conformance/ || exit 1; \
	echo "store-postgres-test: the API conformance tests pass on a hub whose store is PostgreSQL 18.6"

# Sign-in against a real identity provider.
#
#   make auth-dex-test   the hub's sign-in, groups, a role binding to a group
#                        and sign-out against Dex in a container (needs Docker;
#                        part of make check)
#
# Dex is started from an image pinned by the digest of its multi-platform
# index, publishes its port on 127.0.0.1 only, and is removed when the target
# ends, also when it fails. The container waits for its configuration, which
# the test writes once the address Dex is reached at is known: Dex's issuer
# must be that address, and its TLS certificate is made for it. The client
# secret is made for the run and reaches Dex in its environment and the hub as
# a file; the people's passwords are made by the test. Run inside a container
# (the project's CI runner), Dex is reached at its address on its Docker
# network, as the PostgreSQL server is. DEX_SESSIONS_ENABLED makes Dex
# advertise its end_session_endpoint, so that sign-out at the provider is
# tested; without it Dex 2.46 advertises none and the hub's sign-out stays
# local.
# Dex v2.46.1 (2026-10-21), the image's default (Alpine) variant; the tag's
# digest on 2026-11-24.
DEX_IMAGE := ghcr.io/dexidp/dex:v2.46.1@sha256:65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab
DEX_WORK  := tmp/_auth/dex-test

.PHONY: auth-dex-test
check-stores: auth-dex-test

auth-dex-test:
	@command -v docker >/dev/null 2>&1 || { echo "auth-dex-test: docker is not on PATH: sign-in is tested against Dex in a container"; exit 1; }
	@docker info >/dev/null 2>&1 || { echo "auth-dex-test: docker is on PATH but does not answer"; exit 1; }
	rm -rf $(DEX_WORK) && mkdir -p $(DEX_WORK) && chmod 700 $(DEX_WORK)
	@name=minosd-auth-dex-$$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n'); work=$(CURDIR)/$(DEX_WORK); \
	trap 'docker rm -f -v $$name >/dev/null 2>&1; rm -rf $$work' EXIT; \
	umask 077; secret=$$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n'); \
	[ $${#secret} -eq 64 ] || { echo "auth-dex-test: no client secret could be made"; exit 1; }; \
	printf 'MINOSD_DEX_CLIENT_SECRET=%s\n' "$$secret" > $$work/env; \
	printf '%s\n' "$$secret" > $$work/client-secret; \
	echo "auth-dex-test: building the test first, so that Dex's wait for its configuration does not include the build"; \
	CGO_ENABLED=1 go test -count=1 -race -run '^$$' ./internal/auth/ >/dev/null || exit 1; \
	echo "auth-dex-test: starting $$name from $(DEX_IMAGE)"; \
	docker run -d --name $$name --label minosd=auth-dex-test --env-file $$work/env -e DEX_SESSIONS_ENABLED=true \
	  -p 127.0.0.1::5556 --entrypoint /bin/sh $(DEX_IMAGE) \
	  -c 'i=0; until [ -e /tmp/minosd-ready ]; do i=$$((i+1)); [ $$i -le 600 ] || exit 1; sleep 0.2; done; exec dex serve /tmp/minosd/config.yaml' >/dev/null || exit 1; \
	port=$$(docker port $$name 5556/tcp | sed -n 's/^127\.0\.0\.1:\([0-9][0-9]*\)$$/\1/p' | head -n 1); \
	[ -n "$$port" ] || { echo "auth-dex-test: the container publishes no port on 127.0.0.1"; exit 1; }; \
	host=127.0.0.1; \
	if [ -e /.dockerenv ]; then \
	  host=$$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' $$name | awk '{print $$1}'); port=5556; \
	  [ -n "$$host" ] || { echo "auth-dex-test: the container has no address on its network"; exit 1; }; \
	  echo "auth-dex-test: in a container: Dex is reached at its address on its network, $$host"; fi; \
	MINOSD_TEST_DEX_ADDR=$$host:$$port MINOSD_TEST_DEX_CONTAINER=$$name MINOSD_TEST_DEX_SECRET_FILE=$$work/client-secret \
	  MINOSD_REQUIRE_DEX=1 CGO_ENABLED=1 go test -count=1 -race -run '^TestDex' -v ./internal/auth/ > $$work/test.log 2>&1; \
	rc=$$?; cat $$work/test.log; \
	[ $$rc -eq 0 ] || { echo "auth-dex-test: the last lines of Dex's log:"; docker logs $$name 2>&1 | tail -n 30; exit 1; }; \
	grep -q '^--- PASS: TestDexSignIn ' $$work/test.log || { echo "auth-dex-test: go test passed, but TestDexSignIn did not run and pass"; exit 1; }; \
	echo "auth-dex-test: the hub signs people in at Dex v2.46.1, with their groups, a role binding to a group and sign-out at Dex"

# Keycloak, by hand and before a release (not part of make check: it starts
# slowly and is heavy).
#
#   make auth-keycloak-test  the hub's sign-in against Keycloak in a container:
#                        groups from a Group Membership mapper with and without
#                        the full path, no mapper, a groups scope Keycloak does
#                        not know, sign-out with and without the ID token as a
#                        hint, and whether Keycloak issues refresh and offline
#                        tokens; what it finds is printed on "keycloak:" lines
#
# The same shape as auth-dex-test: the image is pinned by the digest of its
# multi-platform index, the port is published on 127.0.0.1 only, the
# container waits for its files (the TLS certificate and the hostname, which
# makes the issuer, need the address it is reached at), and it is removed
# when the target ends. The realm is imported at start (--import-realm); its
# file names the client secret's variable, which Keycloak resolves from its
# environment: the secret is not in the realm file, only in the hub's
# client-secret file and the --env-file (both 0600 in a 0700 directory,
# removed at the end) and in the container's environment. start-dev keeps
# its database in the container and is the documented mode for trying
# Keycloak; its HTTP listener is switched off: the hub takes only an https
# issuer. Keycloak 26.8.2 (2026-11-05); the tag has been rebuilt since, and
# the digest is the oldest one still served, of 2026-11-09.
KEYCLOAK_IMAGE := quay.io/keycloak/keycloak:26.8.2@sha256:723b1d6e254c0fc96d5cffec860c7e0744d6a3277822b865bb538cf891575e41
KEYCLOAK_WORK  := tmp/_auth/keycloak-test

.PHONY: auth-keycloak-test

auth-keycloak-test:
	@command -v docker >/dev/null 2>&1 || { echo "auth-keycloak-test: docker is not on PATH: sign-in is tested against Keycloak in a container"; exit 1; }
	@docker info >/dev/null 2>&1 || { echo "auth-keycloak-test: docker is on PATH but does not answer"; exit 1; }
	rm -rf $(KEYCLOAK_WORK) && mkdir -p $(KEYCLOAK_WORK) && chmod 700 $(KEYCLOAK_WORK)
	@name=minosd-auth-kc-$$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n'); work=$(CURDIR)/$(KEYCLOAK_WORK); \
	trap 'docker rm -f -v $$name >/dev/null 2>&1; rm -rf $$work' EXIT; \
	umask 077; secret=$$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n'); \
	[ $${#secret} -eq 64 ] || { echo "auth-keycloak-test: no client secret could be made"; exit 1; }; \
	printf 'MINOSD_KC_CLIENT_SECRET=%s\n' "$$secret" > $$work/env; \
	printf '%s\n' "$$secret" > $$work/client-secret; \
	echo "auth-keycloak-test: building the test first, so that Keycloak's wait for its files does not include the build"; \
	CGO_ENABLED=1 go test -count=1 -race -run '^$$' ./internal/auth/ >/dev/null || exit 1; \
	echo "auth-keycloak-test: starting $$name from $(KEYCLOAK_IMAGE)"; \
	docker run -d --name $$name --label minosd=auth-keycloak-test --env-file $$work/env \
	  -p 127.0.0.1::8443 --entrypoint /bin/sh $(KEYCLOAK_IMAGE) \
	  -c 'i=0; until [ -e /tmp/minosd-ready ]; do i=$$((i+1)); [ $$i -le 600 ] || exit 1; sleep 0.2; done; mkdir -p /opt/keycloak/data/import && cp /tmp/minosd/realm.json /opt/keycloak/data/import/ && exec /opt/keycloak/bin/kc.sh start-dev --import-realm --hostname "$$(cat /tmp/minosd/hostname)" --http-enabled=false --https-certificate-file=/tmp/minosd/tls.crt --https-certificate-key-file=/tmp/minosd/tls.key' >/dev/null || exit 1; \
	port=$$(docker port $$name 8443/tcp | sed -n 's/^127\.0\.0\.1:\([0-9][0-9]*\)$$/\1/p' | head -n 1); \
	[ -n "$$port" ] || { echo "auth-keycloak-test: the container publishes no port on 127.0.0.1"; exit 1; }; \
	host=127.0.0.1; \
	if [ -e /.dockerenv ]; then \
	  host=$$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' $$name | awk '{print $$1}'); port=8443; \
	  [ -n "$$host" ] || { echo "auth-keycloak-test: the container has no address on its network"; exit 1; }; \
	  echo "auth-keycloak-test: in a container: Keycloak is reached at its address on its network, $$host"; fi; \
	MINOSD_TEST_KC_ADDR=$$host:$$port MINOSD_TEST_KC_CONTAINER=$$name MINOSD_TEST_KC_SECRET_FILE=$$work/client-secret \
	  MINOSD_REQUIRE_KEYCLOAK=1 CGO_ENABLED=1 go test -count=1 -race -run '^TestKeycloak' -v ./internal/auth/ > $$work/test.log 2>&1; \
	rc=$$?; cat $$work/test.log; \
	[ $$rc -eq 0 ] || { echo "auth-keycloak-test: the last lines of Keycloak's log:"; docker logs $$name 2>&1 | tail -n 40; exit 1; }; \
	grep -q '^--- PASS: TestKeycloakSignIn ' $$work/test.log || { echo "auth-keycloak-test: go test passed, but TestKeycloakSignIn did not run and pass"; exit 1; }; \
	echo "auth-keycloak-test: the hub signs people in at Keycloak 26.8.2, with groups as its mapper sends them, sign-out at Keycloak, and the facts above"

# Packaging: the Helm chart of the hub and its image.
#
#   make chart-check         lint the chart with each values file in its ci/
#                            directory, validate every rendered manifest for the
#                            oldest and newest Kubernetes it supports, check that
#                            each values file in build/chart/refused/ is refused
#                            with its message, that every pod is "restricted",
#                            and what given values render, NOTES.txt included
#                            (build/chart/render-test.sh)
#   make chart-test-stand    install the chart on a stand (STAND, minosd-stand2
#                            by default) in a
#                            namespace that enforces "restricted", wait for
#                            /readyz, uninstall, check that nothing is left (needs
#                            Docker and the stand; not part of make check)
#   make vm-test             install the hub with deploy/systemd as
#                            docs/install.md says, under systemd in a container,
#                            and check /readyz, its sandbox, a backup, a restart
#                            and a stop (needs Docker; not part of make check)
#   make quickstart-test     docs/quickstart.md as written, in a privileged
#                            Ubuntu container with its own Docker (not part of
#                            make check)
#   make image-build         build the image of cmd/minosd for linux/amd64 and
#                            linux/arm64 with ko into tmp/_image/oci, an OCI
#                            layout; nothing is pushed
#   make image-reproducible  build the image twice, the second time with an empty
#                            Go build cache, and fail when the digests differ
#   make agent-image-build   build the image of cmd/minosd-agent the same way
#                            into tmp/_image/agent-oci and check it: one static
#                            binary for each platform, run as the user 50:50,
#                            which uid 50 and uid 65532 can execute and not
#                            write, and no shell; nothing is pushed
#   make agent-manage-image-build  the agent's manage-mode image: the same command
#                            built with the tag manage, which adds the apply
#                            engine, into tmp/_image/agent-manage-oci, checked
#                            the same way
#   make agent-images-check  both agent images, built and checked (part of
#                            check-hub)
#   make agent-image-reproducible  build the agent's image twice and fail when
#                            the digests differ

# Kubernetes versions the rendered manifests are validated against: the
# chart's kubeVersion and the newest that the supported Talos lines run.
CHART          := deploy/helm/minosd
KUBE_VERSIONS  := 1.34.0 1.37.1

# Helm, kubeconform and ko are release archives, checked against the sha256
# of the release's own checksum file, like the workflow linters.
HELM_VERSION        := 4.3.1
KUBECONFORM_VERSION := 0.8.0
KO_VERSION          := 0.19.1
ifeq ($(UNAME_SM),Linux-x86_64)
  HELM_OSARCH        := linux-amd64
  HELM_SHA256        := 0403a88ae20913d11b10a2467b50087721fea7581736da6b9d3992f5357fe54b
  KUBECONFORM_OSARCH := linux-amd64
  KUBECONFORM_SHA256 := 9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883
  KO_OSARCH          := Linux_x86_64
  KO_SHA256          := 635ac6ea3fd376c935fee597fbb29ab2c2449f49ef1655085fe3aa9c25fed7a5
else ifeq ($(UNAME_SM),Linux-aarch64)
  HELM_OSARCH        := linux-arm64
  HELM_SHA256        := 8cf8f66ecbc252ac8f7f06cca68aba88508ddfde3a6a34feb1678ad1694b4f88
  KUBECONFORM_OSARCH := linux-arm64
  KUBECONFORM_SHA256 := 1f53fc8e81258197a35e8603054162a5af1de8c5af13746c71ab680d9534ed87
  KO_OSARCH          := Linux_arm64
  KO_SHA256          := 4099b2d1170d3b8a70e049237462efc2dd14d5fa30e9d2e5e108fb4f778cdd3f
else ifeq ($(UNAME_SM),Darwin-arm64)
  HELM_OSARCH        := darwin-arm64
  HELM_SHA256        := 6b4e61c8cd27d99e5a801e63ff25dd5c70b36875c2cd659d3e9ce6b76fc23198
  KUBECONFORM_OSARCH := darwin-arm64
  KUBECONFORM_SHA256 := f84f4dfbebf4a6b0b230385fa065a39ea35e02608c2b50d025dcf64775a69d67
  KO_OSARCH          := Darwin_arm64
  KO_SHA256          := a1338c4140c8c94e789733e21b161a3de177b467cd3c388b634fe1a869574509
else ifeq ($(UNAME_SM),Darwin-x86_64)
  HELM_OSARCH        := darwin-amd64
  HELM_SHA256        := 34bec4eba761ba5c16d1965ee6b8f5b0abe5993974a802274e2a4f0418893d89
  KUBECONFORM_OSARCH := darwin-amd64
  KUBECONFORM_SHA256 := 71dbc87ac9f24099a62b93570e65aa06312ba6ac8aea63b7f86e9d999edf5a92
  KO_OSARCH          := Darwin_x86_64
  KO_SHA256          := 1b4ed52a5e506a55b085c7f106eb743ee756c776cc90fa232a539a47ad665310
endif
HELM_URL        := https://get.helm.sh/helm-v$(HELM_VERSION)-$(HELM_OSARCH).tar.gz
HELM            := .tools/helm-$(HELM_VERSION)/helm
KUBECONFORM_URL := https://github.com/yannh/kubeconform/releases/download/v$(KUBECONFORM_VERSION)/kubeconform-$(KUBECONFORM_OSARCH).tar.gz
KUBECONFORM     := .tools/kubeconform-$(KUBECONFORM_VERSION)/kubeconform
KO_URL          := https://github.com/ko-build/ko/releases/download/v$(KO_VERSION)/ko_$(KO_VERSION)_$(KO_OSARCH).tar.gz
KO              := .tools/ko-$(KO_VERSION)/ko

# Helm keeps its configuration, cache and plugins in the tree, never in the
# user's own Helm directories; the chart needs no repository.
export HELM_CONFIG_HOME := $(CURDIR)/.tools/helm-home/config
export HELM_CACHE_HOME  := $(CURDIR)/.tools/helm-home/cache
export HELM_DATA_HOME   := $(CURDIR)/.tools/helm-home/data

# The Kubernetes schemas kubeconform validates against: files of one commit of
# yannh/kubernetes-json-schema (2026-11-07), unchanged, kept in the tree so
# that a check does not depend on a download. After a change of the commit, of
# KUBE_VERSIONS or of the kinds the chart renders: make chart-schemas.
KUBE_SCHEMAS_COMMIT := c416d7b0da0751bd8ebe5be4fa4c8e8274e3bbe2
KUBE_SCHEMAS_URL    := https://raw.githubusercontent.com/yannh/kubernetes-json-schema/$(KUBE_SCHEMAS_COMMIT)
KUBE_SCHEMAS_DIR    := build/chart/schemas
KUBE_SCHEMA_FILES   := configmap-v1 deployment-apps-v1 networkpolicy-networking-v1 persistentvolumeclaim-v1 poddisruptionbudget-policy-v1 service-v1 serviceaccount-v1
KUBE_SCHEMAS        := $(KUBE_SCHEMAS_DIR)/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json

# The image. Everything that goes into it comes from the commit: the version
# the binary reports, the revision label, and the creation time
# (SOURCE_DATE_EPOCH, the commit's time). A tree with changes builds as
# <version>-dirty.
IMAGE_WORK     := tmp/_image
IMAGE_MAIN     := ./cmd/minosd
MINOSD_VERSION ?= $(shell git describe --tags --always --dirty --match 'v*' 2>/dev/null || echo dev)
IMAGE_REVISION := $(shell git rev-parse HEAD 2>/dev/null)
IMAGE_EPOCH    := $(shell git log -1 --format=%ct 2>/dev/null)
IMAGE_LABELS   := --image-label=org.opencontainers.image.title=minosd \
                  --image-label=org.opencontainers.image.source=https://github.com/minosfleet/minosd \
                  --image-label=org.opencontainers.image.revision=$(IMAGE_REVISION) \
                  --image-label=org.opencontainers.image.version=$(MINOSD_VERSION) \
                  --image-label=org.opencontainers.image.licenses=Apache-2.0
# The same keys as annotations of the manifests: without them each platform
# manifest keeps the source annotation of the base image, which names the
# repository of distroless, and tools that read annotations link to it.
IMAGE_ANNOTATIONS := $(subst --image-label=,--image-annotation=,$(IMAGE_LABELS))

.PHONY: chart-check chart-schemas chart-test-stand vm-test image-build image-reproducible

check-contract: chart-check

$(HELM):
	@[ -n "$(HELM_SHA256)" ] || { echo "no pinned build of helm for $(UNAME_SM)"; exit 1; }
	mkdir -p $(@D)
	curl -fsSL --retry 3 -o $(@D)/download.tar.gz $(HELM_URL) || exit 1; \
	if ! $(call sha256-is,$(@D)/download.tar.gz,$(HELM_SHA256)); then \
	  rm -f $(@D)/download.tar.gz; echo "checksum mismatch for $(HELM_URL)"; exit 1; fi; \
	tar -xzf $(@D)/download.tar.gz -C $(@D) --strip-components 1 $(HELM_OSARCH)/helm || exit 1; \
	rm -f $(@D)/download.tar.gz

$(KUBECONFORM):
	$(call fetch-tool,$(KUBECONFORM_URL),$(KUBECONFORM_SHA256))

$(KO):
	$(call fetch-tool,$(KO_URL),$(KO_SHA256))

chart-check: $(HELM) $(KUBECONFORM)
	HELM=$(HELM) KUBECONFORM=$(KUBECONFORM) KUBE_VERSIONS="$(KUBE_VERSIONS)" \
	  KUBE_SCHEMAS='$(KUBE_SCHEMAS)' SHA256SUM="$(SHA256SUM)" build/chart/check.sh $(CHART)

# The files of KUBE_SCHEMAS_DIR anew, from the pinned commit, with their
# digests; nothing is replaced until every file has come.
chart-schemas:
	rm -rf $(KUBE_SCHEMAS_DIR).new
	set -e; for v in $(KUBE_VERSIONS); do d=$(KUBE_SCHEMAS_DIR).new/v$$v-standalone-strict; mkdir -p $$d; \
	  for f in $(KUBE_SCHEMA_FILES); do \
	    curl -fsS --retry 5 --retry-all-errors -o $$d/$$f.json $(KUBE_SCHEMAS_URL)/v$$v-standalone-strict/$$f.json; \
	  done; done; \
	curl -fsS --retry 5 --retry-all-errors -o $(KUBE_SCHEMAS_DIR).new/LICENSE $(KUBE_SCHEMAS_URL)/LICENSE; \
	cp $(KUBE_SCHEMAS_DIR)/README.md $(KUBE_SCHEMAS_DIR).new/; \
	(cd $(KUBE_SCHEMAS_DIR).new && $(SHA256SUM) v*/*.json > SHA256SUMS); \
	rm -rf $(KUBE_SCHEMAS_DIR); mv $(KUBE_SCHEMAS_DIR).new $(KUBE_SCHEMAS_DIR)

# STAND_DIR (the stand's kubeconfig and talosconfig) and TALOSCTL (the
# talosctl of its Talos version) are given on the command line.
STAND ?= minosd-stand2
chart-test-stand: $(HELM) $(KO) web-build
	@[ -n "$(STAND_DIR)" ] && [ -n "$(TALOSCTL)" ] || { echo "usage: make chart-test-stand STAND_DIR=<dir> TALOSCTL=<talosctl> [STAND=$(STAND)]"; exit 1; }
	@[ -f $(IMAGE_MAIN)/main.go ] || { echo "$(IMAGE_MAIN) is not in this tree: there is no binary to put into an image"; exit 1; }
	rm -rf $(HUB_KODATA)
	HELM=$(HELM) KO=$(CURDIR)/$(KO) MINOSD_VERSION=$(MINOSD_VERSION) SOURCE_DATE_EPOCH=$(IMAGE_EPOCH) \
	  KO_CONFIG_PATH=build/image/.ko.yaml IMAGE_MAIN=$(IMAGE_MAIN) IMAGE_LABELS='$(IMAGE_LABELS)' \
	  STAND='$(STAND)' STAND_DIR='$(STAND_DIR)' TALOSCTL='$(TALOSCTL)' \
	  build/chart/stand-test.sh $(CHART)

# The hub on one machine under systemd, installed as docs/install.md ("One
# machine") says, with deploy/systemd/minosd.service and minosd.json, in a
# container that runs systemd (build/vm/unit-test.sh). Needs Docker and
# --privileged; not part of make check. VM_BINARY tests a given linux
# binary, such as a release's, instead of one built from the tree.
vm-test:
	build/vm/unit-test.sh $(VM_BINARY)

# docs/quickstart.md run as written, with the release it names, on a clean
# Ubuntu 24.04 with systemd and its own Docker, in a privileged container
# (build/quickstart/test.sh): the hub, Dex, Caddy, a sign-in, a test Talos
# cluster attached, then removed. Needs Docker, --privileged and outbound
# HTTPS; not part of make check.
.PHONY: quickstart-test
quickstart-test:
	build/quickstart/test.sh

# $(call ko-build,NAME): build the image into the OCI layout
# $(IMAGE_WORK)/NAME, emptied first, and write its digest to
# $(IMAGE_WORK)/NAME.digest. The image carries the minosctl archives of
# IMAGE_CLIENTS, when given (hub-kodata), and clientscheck holds it to them.
define ko-build
@[ -f $(IMAGE_MAIN)/main.go ] || { echo "$(IMAGE_MAIN) is not in this tree: there is no binary to put into an image"; exit 1; }
mkdir -p $(IMAGE_WORK) && cd $(IMAGE_WORK) && rm -rf ./$(1) ./$(1).digest ./$(1).ref
$(hub-kodata)
env -u GOFLAGS -u GOEXPERIMENT -u GOAMD64 -u GOARM64 KO_CONFIG_PATH=build/image/.ko.yaml KO_DOCKER_REPO=minosd SOURCE_DATE_EPOCH=$(IMAGE_EPOCH) \
  MINOSD_VERSION=$(MINOSD_VERSION) \
  $(KO) build --bare --push=false --sbom=none $(IMAGE_LABELS) $(IMAGE_ANNOTATIONS) \
  --oci-layout-path=$(IMAGE_WORK)/$(1) $(IMAGE_MAIN) > $(IMAGE_WORK)/$(1).ref || { rm -rf $(HUB_KODATA); exit 1; }; \
rm -rf $(HUB_KODATA); \
sed -n 's/.*@\(sha256:[0-9a-f]\{64\}\)$$/\1/p' $(IMAGE_WORK)/$(1).ref > $(IMAGE_WORK)/$(1).digest; \
[ -s $(IMAGE_WORK)/$(1).digest ] || { echo "ko printed no digest: $$(cat $(IMAGE_WORK)/$(1).ref)"; exit 1; }
build/interface-check.sh $(WEB_DIR)/dist --oci $(IMAGE_WORK)/$(1)
go run -tags devtool ./build/image/clientscheck $(if $(IMAGE_CLIENTS),-dir '$(IMAGE_CLIENTS)' -version '$(MINOSD_VERSION)') $(IMAGE_WORK)/$(1)
endef

# The minosctl archives the hub's image carries, for the attach line: the
# files of the directory IMAGE_CLIENTS (make release-clients writes one),
# copied into ko's kodata of the hub for the length of one ko build and
# removed after it, so that no other build takes them. Without
# IMAGE_CLIENTS the image carries none, and the hub serves none.
IMAGE_CLIENTS ?=
HUB_KODATA    := $(IMAGE_MAIN)/kodata
define hub-kodata
rm -rf $(HUB_KODATA)
$(if $(IMAGE_CLIENTS),mkdir -p $(HUB_KODATA)/clients && cp '$(IMAGE_CLIENTS)'/* $(HUB_KODATA)/clients/)
endef

# The image embeds the interface (the tag webui in build/image/.ko.yaml), so
# it is built first; ko-build checks that both platforms' binaries carry it.
image-build: $(KO) web-build
	$(call ko-build,oci)
	@echo "image-build: $(IMAGE_WORK)/oci is minosd@$$(cat $(IMAGE_WORK)/oci.digest) ($(MINOSD_VERSION), linux/amd64 and linux/arm64; not pushed)"

# The second build starts from an empty Go build cache, so that nothing of the
# first one is reused. A difference fails, and the two indexes are printed.
image-reproducible: $(KO) web-build
	$(call ko-build,rebuild-1)
	cd $(IMAGE_WORK) && rm -rf ./gocache
	GOCACHE=$(CURDIR)/$(IMAGE_WORK)/gocache $(MAKE) --no-print-directory image-rebuild-2
	@a=$$(cat $(IMAGE_WORK)/rebuild-1.digest); b=$$(cat $(IMAGE_WORK)/rebuild-2.digest); \
	if [ "$$a" != "$$b" ]; then \
	  echo "image-reproducible: two builds of $(IMAGE_REVISION) differ: $$a and $$b"; \
	  for d in rebuild-1 rebuild-2; do echo "$$d:"; \
	    cat $(IMAGE_WORK)/$$d/blobs/sha256/$$(cut -d: -f2 $(IMAGE_WORK)/$$d.digest); echo; done; \
	  exit 1; fi; \
	echo "image-reproducible: two builds of $(IMAGE_REVISION) are both minosd@$$a"

.PHONY: image-rebuild-2
image-rebuild-2: $(KO)
	$(call ko-build,rebuild-2)

# The agent's image: the same base, the same pins, another command.
AGENT_IMAGE_MAIN        := ./cmd/minosd-agent
AGENT_IMAGE_LABELS      := $(subst title=minosd ,title=minosd-agent ,$(IMAGE_LABELS))
AGENT_IMAGE_ANNOTATIONS := $(subst --image-label=,--image-annotation=,$(AGENT_IMAGE_LABELS))

# The user of both agent images, by number: on Talos 1.15 Talos runs the
# agent as a container of its own as the image's user, uid and gid 50, and
# refuses a user given by name. The pod of Talos 1.13 and 1.14 sets
# runAsUser and runAsGroup 65532 in its manifest, which the runtime takes
# over the image's user, so the pod runs as before. ko writes the binary
# 0555 owned by root whatever the builder's umask; agentcheck reads the
# user, the mode and the owner from the built image.
AGENT_IMAGE_USER := 50:50

# The image of the manage mode: the same command built with the tag
# "manage" (build/image/manage/.ko.yaml).
AGENT_MANAGE_IMAGE_LABELS      := $(subst title=minosd ,title=minosd-agent-manage ,$(IMAGE_LABELS))
AGENT_MANAGE_IMAGE_ANNOTATIONS := $(subst --image-label=,--image-annotation=,$(AGENT_MANAGE_IMAGE_LABELS))

# The flags of every ko build of each agent image: the checked build, the
# release's push and the stand's push give one digest only with the same
# flags, so each of them takes these and nothing else (refs-check holds it).
AGENT_KO_FLAGS        := --image-user=$(AGENT_IMAGE_USER) $(AGENT_IMAGE_LABELS) $(AGENT_IMAGE_ANNOTATIONS)
AGENT_MANAGE_KO_FLAGS := --image-user=$(AGENT_IMAGE_USER) $(AGENT_MANAGE_IMAGE_LABELS) $(AGENT_MANAGE_IMAGE_ANNOTATIONS)

# The ko builds run without the caller's GOFLAGS, GOEXPERIMENT, GOAMD64 and
# GOARM64: a -tags=manage in the environment would put the apply engine
# into the observe agent's image. agentcheck -kind reads the tags back from
# the binary in each agent image.
#
# $(call ko-build-agent,NAME[,CONFIG,REPO,FLAGS,KIND]): build the
# agent's image (the observe mode's unless named otherwise) into the OCI
# layout $(IMAGE_WORK)/NAME, emptied first as ko-build does, write its
# digest to $(IMAGE_WORK)/NAME.digest, and check what is in the image.
define ko-build-agent
mkdir -p $(IMAGE_WORK) && cd $(IMAGE_WORK) && rm -rf ./$(1) ./$(1).digest ./$(1).ref
env -u GOFLAGS -u GOEXPERIMENT -u GOAMD64 -u GOARM64 KO_CONFIG_PATH=$(or $(2),build/image/.ko.yaml) KO_DOCKER_REPO=$(or $(3),minosd-agent) SOURCE_DATE_EPOCH=$(IMAGE_EPOCH) \
  MINOSD_VERSION=$(MINOSD_VERSION) \
  $(KO) build --bare --push=false --sbom=none $(or $(4),$(AGENT_KO_FLAGS)) \
  --oci-layout-path=$(IMAGE_WORK)/$(1) $(AGENT_IMAGE_MAIN) > $(IMAGE_WORK)/$(1).ref || exit 1; \
sed -n 's/.*@\(sha256:[0-9a-f]\{64\}\)$$/\1/p' $(IMAGE_WORK)/$(1).ref > $(IMAGE_WORK)/$(1).digest; \
[ -s $(IMAGE_WORK)/$(1).digest ] || { echo "ko printed no digest: $$(cat $(IMAGE_WORK)/$(1).ref)"; exit 1; }
go run -tags devtool ./build/image/agentcheck -kind $(or $(5),observe) $(IMAGE_WORK)/$(1)
endef

.PHONY: agent-image-build agent-image-reproducible agent-image-rebuild-2
agent-image-build: $(KO)
	$(call ko-build-agent,agent-oci)
	@echo "agent-image-build: $(IMAGE_WORK)/agent-oci is minosd-agent@$$(cat $(IMAGE_WORK)/agent-oci.digest) ($(MINOSD_VERSION), linux/amd64 and linux/arm64; not pushed)"

.PHONY: agent-manage-image-build
agent-manage-image-build: $(KO)
	$(call ko-build-agent,agent-manage-oci,build/image/manage/.ko.yaml,minosd-agent-manage,$(AGENT_MANAGE_KO_FLAGS),manage)
	@echo "agent-manage-image-build: $(IMAGE_WORK)/agent-manage-oci is minosd-agent-manage@$$(cat $(IMAGE_WORK)/agent-manage-oci.digest) ($(MINOSD_VERSION), linux/amd64 and linux/arm64; not pushed)"

# Both agent images, each read back from its layout by agentcheck: an
# image that uid 50 or the pod's uid 65532 cannot start is caught here, not
# by a restart loop on a machine. check-hub runs it.
.PHONY: agent-images-check
agent-images-check: agent-image-build agent-manage-image-build
check-hub: agent-images-check

# The second build starts from an empty Go build cache, as the hub's does.
agent-image-reproducible: $(KO)
	$(call ko-build-agent,agent-rebuild-1)
	cd $(IMAGE_WORK) && rm -rf ./gocache
	GOCACHE=$(CURDIR)/$(IMAGE_WORK)/gocache $(MAKE) --no-print-directory agent-image-rebuild-2
	@a=$$(cat $(IMAGE_WORK)/agent-rebuild-1.digest); b=$$(cat $(IMAGE_WORK)/agent-rebuild-2.digest); \
	if [ "$$a" != "$$b" ]; then \
	  echo "agent-image-reproducible: two builds of $(IMAGE_REVISION) differ: $$a and $$b"; exit 1; fi; \
	echo "agent-image-reproducible: two builds of $(IMAGE_REVISION) are both minosd-agent@$$a"

agent-image-rebuild-2: $(KO)
	$(call ko-build-agent,agent-rebuild-2)

# Pushing an image, for the release only (build/release/images.sh): ko builds
# it again with the flags of the build above and pushes it to
# IMAGE_PUSH_REPO under the tag IMAGE_PUSH_TAG; images.sh fails unless the
# digest equals that of the build that was checked. The pushed digest goes
# to $(IMAGE_WORK)/NAME-push.digest.
#
# $(call ko-push,NAME,MAIN,CONFIG,FLAGS): FLAGS are those of the checked
# build.
define ko-push
@[ -n "$(IMAGE_PUSH_REPO)" ] && [ -n "$(IMAGE_PUSH_TAG)" ] || { echo "give IMAGE_PUSH_REPO and IMAGE_PUSH_TAG; build/release/images.sh does"; exit 2; }
mkdir -p $(IMAGE_WORK) && cd $(IMAGE_WORK) && rm -f ./$(1)-push.ref ./$(1)-push.digest
env -u GOFLAGS -u GOEXPERIMENT -u GOAMD64 -u GOARM64 KO_CONFIG_PATH=$(3) KO_DOCKER_REPO=$(IMAGE_PUSH_REPO) SOURCE_DATE_EPOCH=$(IMAGE_EPOCH) \
  MINOSD_VERSION=$(MINOSD_VERSION) \
  $(KO) build --bare --push=true --tags=$(IMAGE_PUSH_TAG) --sbom=none $(4) \
  $(2) > $(IMAGE_WORK)/$(1)-push.ref || exit 1; \
sed -n 's/.*@\(sha256:[0-9a-f]\{64\}\)$$/\1/p' $(IMAGE_WORK)/$(1)-push.ref > $(IMAGE_WORK)/$(1)-push.digest; \
[ -s $(IMAGE_WORK)/$(1)-push.digest ] || { echo "ko printed no digest: $$(cat $(IMAGE_WORK)/$(1)-push.ref)"; exit 1; }
endef

.PHONY: image-push agent-image-push agent-manage-image-push
image-push: $(KO)
	$(hub-kodata)
	$(call ko-push,oci,$(IMAGE_MAIN),build/image/.ko.yaml,$(IMAGE_LABELS) $(IMAGE_ANNOTATIONS))
	rm -rf $(HUB_KODATA)
agent-image-push: $(KO)
	$(call ko-push,agent-oci,$(AGENT_IMAGE_MAIN),build/image/.ko.yaml,$(AGENT_KO_FLAGS))
agent-manage-image-push: $(KO)
	$(call ko-push,agent-manage-oci,$(AGENT_IMAGE_MAIN),build/image/manage/.ko.yaml,$(AGENT_MANAGE_KO_FLAGS))

# --- The agent's allow-list, and the tests of what the agent may send -------
#
#   make allowlist-gen      regenerate the allow-list of each supported Talos line
#   make allowlist-check    fail if a list differs from the Talos machinery of its line,
#                           naming every path that is new and not yet classified
#   make stand-test         the agent's reads and pipeline against the local stands
#                           (not part of check: it needs the stands)
#
# Each supported line's list is generated by the same program built against
# that line's machinery: tools/allowlist-gen/talos-v1.13.mod and
# talos-v1.14.mod are the module files for them. The machinery named in
# go.mod is of Talos 1.15, a line not supported yet: its list is made when
# the line is opened. The generator is a development command: it builds only
# under the tag devtool, so that ship-check sees no command but the shipped
# ones.
ALLOWLIST_GEN_113 := go run -modfile=tools/allowlist-gen/talos-v1.13.mod -tags talos113,devtool ./tools/allowlist-gen
ALLOWLIST_GEN_114 := go run -modfile=tools/allowlist-gen/talos-v1.14.mod -tags devtool ./tools/allowlist-gen

# talosctl of each supported line generates the configurations of the marker
# test. Release binaries, checked against the sha256 of the release's
# sha256sum.txt, like the linters above.
TALOSCTL_113_VERSION := 1.13.12
TALOSCTL_114_VERSION := 1.14.5
# 1.15 is not a supported line: its talosctl is the owner's tool of
# stand-e2e-owner-upgrade only.
TALOSCTL_115_VERSION := 1.15.0
ifeq ($(UNAME_SM),Linux-x86_64)
  TALOSCTL_OSARCH     := linux-amd64
  TALOSCTL_113_SHA256 := 4ce4218764c24d6a6bd561097199b60ed8619db073792fce5b7cfce7fa8d12fc
  TALOSCTL_114_SHA256 := ff432b68986709e6b69c563a08a2ced4232d5196b0dccd6d2e783e9d714d7d7d
  TALOSCTL_115_SHA256 := 609de34d0484df86edd70c75b6718e5de7260f11ca7b55cd68bc629d8fccd8da
else ifeq ($(UNAME_SM),Linux-aarch64)
  TALOSCTL_OSARCH     := linux-arm64
  TALOSCTL_113_SHA256 := 35c304c378d70f241ec5d63612defde25305f8108e550256aa63f37da510b6be
  TALOSCTL_114_SHA256 := dfd3aa33c3159810e216fc39afb685d4d120c8f2728e017d8c7f7635d3139382
  TALOSCTL_115_SHA256 := 039f7b831dabb96a7811d9e7330a974e9cbf16d6e6f81406a54b1a47ec146399
else ifeq ($(UNAME_SM),Darwin-arm64)
  TALOSCTL_OSARCH     := darwin-arm64
  TALOSCTL_113_SHA256 := 90e392866168081897325ff1eeceec10a85476a9bc9eb4399fe741a8d7f7893d
  TALOSCTL_114_SHA256 := c865077bdfc99c38d70b377708682eec1a8febab987f0623206e7139d9013096
  TALOSCTL_115_SHA256 := 09128abdc02211ad46ff4061fddb35e677f899b01cb4d27eb88029a0a9fe88e6
else ifeq ($(UNAME_SM),Darwin-x86_64)
  TALOSCTL_OSARCH     := darwin-amd64
  TALOSCTL_113_SHA256 := 54247a7f93e29e8ef81c31711645d573319e49586534aef695cf4fcfcd182353
  TALOSCTL_114_SHA256 := cf994f2f9b3b24941f331124bade278eb6bd84e9f2c2b1bb0cfb5f7cb49db13c
  TALOSCTL_115_SHA256 := 159d7bc16ed1bf167b695bbf452037293d9cdc5b12621b22ff3b7666e6d4b4a7
endif
TALOSCTL_URL = https://github.com/siderolabs/talos/releases/download/v$(1)/talosctl-$(TALOSCTL_OSARCH)
TALOSCTL_113 := .tools/talosctl-$(TALOSCTL_113_VERSION)/talosctl
TALOSCTL_114 := .tools/talosctl-$(TALOSCTL_114_VERSION)/talosctl
TALOSCTL_115 := .tools/talosctl-$(TALOSCTL_115_VERSION)/talosctl

# $(call fetch-binary,URL,SHA256): download one executable to the target,
# refusing it unless its sha256 is SHA256. A download that does not match is
# deleted, never run.
define fetch-binary
@[ -n "$(2)" ] || { echo "no pinned build of $(@F) for $(UNAME_SM)"; exit 1; }
mkdir -p $(@D)
$(FETCH_CURL) -o $@.download $(1) || exit 1; \
if ! $(call sha256-is,$@.download,$(2)); then \
  rm -f $@.download; echo "checksum mismatch for $(1)"; exit 1; fi; \
chmod 0755 $@.download && mv $@.download $@
endef

$(TALOSCTL_113):
	$(call fetch-binary,$(call TALOSCTL_URL,$(TALOSCTL_113_VERSION)),$(TALOSCTL_113_SHA256))

$(TALOSCTL_114):
	$(call fetch-binary,$(call TALOSCTL_URL,$(TALOSCTL_114_VERSION)),$(TALOSCTL_114_SHA256))

$(TALOSCTL_115):
	$(call fetch-binary,$(call TALOSCTL_URL,$(TALOSCTL_115_VERSION)),$(TALOSCTL_115_SHA256))

# kubectl for "make stand-ci", Linux only (the target refuses other
# systems). The release binary, checked against dl.k8s.io's .sha256 file.
KUBECTL_VERSION := 1.37.2
ifeq ($(UNAME_SM),Linux-x86_64)
  KUBECTL_OSARCH := linux/amd64
  KUBECTL_SHA256 := c04487523e7aa7d1493f7808174c899db93d7a9cf57531420cd76b9bd415f8f4
else ifeq ($(UNAME_SM),Linux-aarch64)
  KUBECTL_OSARCH := linux/arm64
  KUBECTL_SHA256 := fcc16f63186659d9722014b7e02d5fdd2d4e669cb8c0ab66365d7d3b8ba03509
endif
KUBECTL_PINNED := .tools/kubectl-$(KUBECTL_VERSION)/kubectl
$(KUBECTL_PINNED):
	$(call fetch-binary,https://dl.k8s.io/release/v$(KUBECTL_VERSION)/bin/$(KUBECTL_OSARCH)/kubectl,$(KUBECTL_SHA256))

.PHONY: allowlist-gen allowlist-check stand-test agent-trusted-root

# The Sigstore trusted root the manage agent checks an update's signature
# against (internal/agent/signature): read from Sigstore's public TUF
# repository through sigstore-go's TUF client, which checks the TUF chain
# from the root built into sigstore-go, and written with its sha256. The
# agent never fetches it; the package's test holds the file to the sha256.
# Review the difference before committing it.
agent-trusted-root:
	go run -tags devtool ./tools/trustedroot internal/agent/signature

# The sizes of the agent's two binaries as the images carry them (static,
# linux/amd64, stripped, as build/image/.ko.yaml builds them), in bytes.
.PHONY: agent-size
agent-size:
	mkdir -p $(STORE_WORK)/agent-size
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w -buildid=' -o $(STORE_WORK)/agent-size/observe ./cmd/minosd-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -tags=manage -ldflags='-s -w -buildid=' -o $(STORE_WORK)/agent-size/manage ./cmd/minosd-agent
	@for b in observe manage; do printf 'agent-size: %s %s bytes\n' $$b $$(wc -c < $(STORE_WORK)/agent-size/$$b | tr -d ' '); done

allowlist-gen:
	$(ALLOWLIST_GEN_114) -line 1.14
	$(ALLOWLIST_GEN_113) -line 1.13

allowlist-check:
	$(ALLOWLIST_GEN_114) -check -line 1.14
	$(ALLOWLIST_GEN_113) -check -line 1.13

check-go-static: allowlist-check

# The marker test generates its configurations with the talosctl of each
# line, and fails when one is missing: under the race detector in check, and
# in make test.
test race check-go-shard: $(TALOSCTL_113) $(TALOSCTL_114)
test race check-go-shard: export MINOSD_TALOSCTL_1_13 := $(CURDIR)/$(TALOSCTL_113)
test race check-go-shard: export MINOSD_TALOSCTL_1_14 := $(CURDIR)/$(TALOSCTL_114)
test race check-go-shard: export MINOSD_REQUIRE_TALOSCTL := 1

# Against the stands of this machine, from the host, with their own
# talosconfig files; see docs/design/agent-observe.md. The stands are
# changed for the length of the test (one configuration document, applied
# without a reboot and removed again).
STAND_DIR ?= $(HOME)/.config/minosd-dev/stands
stand-test: $(TALOSCTL_113) $(TALOSCTL_114)
stand-test: export MINOSD_TALOSCTL_1_13 := $(CURDIR)/$(TALOSCTL_113)
stand-test: export MINOSD_TALOSCTL_1_14 := $(CURDIR)/$(TALOSCTL_114)
stand-test:
	MINOSD_STAND_DIR=$(STAND_DIR) go test -count=1 -tags stand -run 'TestStand' -v ./internal/agent/observe/

# The web interface (web/, see web/README.md). Its checks are part of check.
#
#   make web-gen     regenerate the interface's API client from api/openapi.yaml
#   make web-check   dependency rules, lint, typecheck, unit tests, and fail if
#                    the committed client differs from what the contract generates
#   make web-build   production build of the interface into web/dist
#   make web-budget  the size budget of docs/adr/0008 on that build: fails over a limit
#   make web-smoke   that build in a headless browser against the in-memory API:
#                    errors, other origins, fonts, accessibility, layout shift,
#                    keyboard, server paging
#   make web-embed-test  the Go tests of the interface's handler and of the hub
#                    with that build embedded: every built file through the
#                    hub's handler, with its headers and caching
#   make web-timing  the timing budget of docs/adr/0008 on that build, alone on
#                    one worker: direct links on 9 and 1 Mbit/s, moving between screens
#   make web-smoke-hub   the binary of make build in a headless browser: every
#                    screen from a direct link, served by the hub under its own
#                    headers (no identity provider: every read is refused)

WEB_DIR       := web
WEB_STAMP     := $(WEB_DIR)/node_modules/.package-lock.json
WEB_BIN       := ./node_modules/.bin
WEB_WORK      := tmp/_web
WEB_GEN_CHECK := $(WEB_WORK)/gen-check
WEB_DEVSERVER := $(WEB_WORK)/devserver

.PHONY: web-gen web-check web-test-one web-build web-budget web-smoke web-timing web-browser web-devserver web-embed-test web-smoke-hub web-engines web-engines-run
check-web: check-web-main web-timing
.PHONY: check-web-main
check-web-main: web-check web-build web-budget web-smoke
check-hub: web-embed-test web-smoke-hub

# The interface's tools come from its lock file only, without install
# scripts. The go.mod written into node_modules keeps the go command's ./...
# out of it: some npm packages carry Go files.
$(WEB_STAMP): $(WEB_DIR)/package.json $(WEB_DIR)/package-lock.json
	cd $(WEB_DIR) && npm ci --ignore-scripts --no-audit --no-fund
	printf '// Keeps the go command out of node_modules (see the Makefile).\nmodule ignored.invalid/node_modules\n' > $(WEB_DIR)/node_modules/go.mod
	touch $@

web-gen: $(WEB_STAMP)
	cd $(WEB_DIR) && $(WEB_BIN)/orval --config orval.config.mjs
	@echo "web-gen: $(WEB_DIR)/src/api/gen regenerated from $(SPEC)"

# The client is generated again under a scratch root that holds a copy of the
# fetcher, so that its imports are the same as in the tree; orval empties its
# output directory first.
web-check: $(WEB_STAMP)
	cd $(WEB_DIR) && node scripts/check-deps.mjs
	cd $(WEB_DIR) && $(WEB_BIN)/eslint --max-warnings 0 .
	cd $(WEB_DIR) && $(WEB_BIN)/tsc -p tsconfig.json && $(WEB_BIN)/tsc -p tsconfig.node.json
	cd $(WEB_DIR) && $(WEB_BIN)/vitest run
	mkdir -p $(WEB_GEN_CHECK)/src/api && cp $(WEB_DIR)/src/api/fetcher.ts $(WEB_GEN_CHECK)/src/api/
	cd $(WEB_DIR) && MINOSD_WEB_GEN_ROOT=$(abspath $(WEB_GEN_CHECK)) $(WEB_BIN)/orval --config orval.config.mjs >/dev/null
	if ! diff -ru $(WEB_DIR)/src/api/gen $(WEB_GEN_CHECK)/src/api/gen; then \
	  echo "web-check: $(WEB_DIR)/src/api/gen differs from what $(SPEC) generates; run make web-gen"; exit 1; fi; \
	echo "web-check: dependencies, lint, types, unit tests and the generated client are in order"

# Each run is a new vitest process, so every module is imported cold, as in
# the first test of a file in web-check.
web-test-one: $(WEB_STAMP)
	@[ -n "$(FILE)" ] || { echo "web-test-one: give FILE=src/path.test.tsx"; exit 2; }
	@cd $(WEB_DIR) && n=$(or $(COUNT),1); i=0; while [ $$i -lt $$n ]; do i=$$((i+1)); \
	  out=$$($(WEB_BIN)/vitest run --project interface $(if $(NAME),-t '$(NAME)') $(subst $(comma), ,$(FILE)) 2>&1); rc=$$?; \
	  if [ $$rc -ne 0 ]; then printf '%s\n' "$$out"; echo "web-test-one: run $$i of $$n failed"; exit 1; fi; \
	  printf '%s\n' "$$out" | grep -Eq 'Tests +[0-9]+ passed' || { printf '%s\n' "$$out"; echo "web-test-one: no test ran in $(FILE)"; exit 1; }; \
	done; printf '%s\n' "$$out" | grep -E 'Tests +'; echo "web-test-one: $$n runs of $(FILE) passed"

web-build: $(WEB_STAMP)
	cd $(WEB_DIR) && $(WEB_BIN)/vite build --logLevel warn
	@echo "web-build: $(WEB_DIR)/dist"

web-budget: web-build
	cd $(WEB_DIR) && node scripts/budget.mjs --enforce

# The headless browser of the smoke test, downloaded by Playwright for its
# pinned version. On CI (Linux) it also installs the system libraries.
#
# PLAYWRIGHT_IMAGE (CI sets it) names Playwright's own image, pinned by
# digest, at the version of @playwright/test in web/package-lock.json: it
# carries that version's browsers and their system libraries. When it is
# set, nothing is installed on the machine: the browser tests (the playwright
# command, with the test files and node_modules of this tree) run in that
# image, on the host's network, as the calling user. The system libraries
# then come from the image instead of the distribution's mirror, which took
# from 12 s to over 4 min on CI.
PLAYWRIGHT_IMAGE ?=
ifneq ($(PLAYWRIGHT_IMAGE),)
PLAYWRIGHT = docker run --rm --ipc=host --network host --user "$$(id -u):$$(id -g)" \
  -e HOME=/tmp -e CI -e MINOSD_DEVSERVER -e MINOSD_HUB -e MINOSD_HUB_STORE -e MINOSD_ENFORCE_TIMING \
  -v "$(CURDIR):$(CURDIR)" -w "$(CURDIR)/$(WEB_DIR)" $(PLAYWRIGHT_IMAGE) $(WEB_BIN)/playwright
else
PLAYWRIGHT = $(WEB_BIN)/playwright
endif

web-browser: $(WEB_STAMP)
	@if [ -n "$(PLAYWRIGHT_IMAGE)" ]; then docker pull -q $(PLAYWRIGHT_IMAGE); \
	elif [ "$$CI" = true ] && [ "$$(uname -s)" = Linux ]; then \
	  cd $(WEB_DIR) && $(WEB_BIN)/playwright install --with-deps --only-shell chromium; \
	else cd $(WEB_DIR) && $(WEB_BIN)/playwright install --only-shell chromium; fi

# The development server exists only under its build tag (see ship-check).
web-devserver:
	go build -tags devserver -o $(WEB_DEVSERVER) ./$(WEB_DIR)/devserver

# WEB_SMOKE_ARGS narrows a run to some tests (a file, or -g and a title).
WEB_SMOKE_ARGS ?=
web-smoke: web-build web-browser web-devserver
	cd $(WEB_DIR) && MINOSD_DEVSERVER=$(abspath $(WEB_DEVSERVER)) $(PLAYWRIGHT) test $(WEB_SMOKE_ARGS)

# Alone, after web-smoke in check (make runs its prerequisites in order), so
# that the times are not taken while other browsers run.
web-timing: web-build web-browser web-devserver
	cd $(WEB_DIR) && MINOSD_DEVSERVER=$(abspath $(WEB_DEVSERVER)) $(PLAYWRIGHT) test --config playwright.timing.config.ts

# The YAML editor under the hub's policy in the engines of Firefox and Safari,
# always in Playwright's own image (the digest CI pins), which carries both.
# CI runs it as a job of its own; check does not, as it needs the image.
WEB_ENGINES_IMAGE ?= mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5
web-engines: web-build web-devserver
	docker pull -q $(WEB_ENGINES_IMAGE)
	cd $(WEB_DIR) && MINOSD_DEVSERVER=$(abspath $(WEB_DEVSERVER)) $(MAKE) -C $(CURDIR) --no-print-directory PLAYWRIGHT_IMAGE=$(WEB_ENGINES_IMAGE) web-engines-run

web-engines-run:
	cd $(WEB_DIR) && $(PLAYWRIGHT) test --config playwright.engines.config.ts

web-embed-test: web-build
	go test -count=1 -tags webui ./$(WEB_DIR)/ ./internal/hub/

# The hub starts with a fresh store of its own, on the loopback address.
WEB_HUB_WORK := $(WEB_WORK)/hub-smoke
web-smoke-hub: build web-browser
	rm -f $(WEB_HUB_WORK)/minosd.db $(WEB_HUB_WORK)/minosd.db-* && mkdir -p $(WEB_HUB_WORK)
	cd $(WEB_DIR) && MINOSD_HUB=$(abspath $(STORE_WORK)/minosd) MINOSD_HUB_STORE=$(abspath $(WEB_HUB_WORK))/minosd.db \
	  $(PLAYWRIGHT) test --config playwright.hub.config.ts

# The attach inventory on a cluster's attachment tab comes from the code of
# minosctl attach (internal/attach/inventory.go), as a generated file.
#
#   make web-inventory-gen    write web/src/lib/attach-inventory.gen.json from it
#   make web-inventory-check  fail if the committed file differs from what it gives
WEB_INVENTORY_TEST := go test -count=1 -run '^TestWebInventory$$' ./internal/attach

.PHONY: web-inventory-gen web-inventory-check
check-hub: web-inventory-check

web-inventory-gen:
	$(WEB_INVENTORY_TEST) -update
	@echo "web-inventory-gen: $(WEB_DIR)/src/lib/attach-inventory.gen.json written from internal/attach/inventory.go"

web-inventory-check:
	$(WEB_INVENTORY_TEST)

# The runs of an upgrade the web interface's tests play, report by report,
# come from the agent's engine on its test cluster, as a generated file. The
# engine's own tests hold it current: a change of the agent's order fails there.
#
#   make web-upgrade-runs-gen    write web/src/test/upgrade-runs.gen.json from it
.PHONY: web-upgrade-runs-gen
web-upgrade-runs-gen:
	go test -count=1 -run '^TestWebUpgradeRuns$$' ./internal/agent/upgrade -update
	@echo "web-upgrade-runs-gen: $(WEB_DIR)/src/test/upgrade-runs.gen.json written; run the web interface's tests"

# ---------------------------------------------------------------------------
# What ships. The commands of a release are the ones listed here, and they
# are the only main packages that a go command without tags may see, on any
# platform a release is built for. Every other command (the development
# server of the interface, which checks no credential) sits behind a build
# tag, so "go build ./...", "go install ./...", "go vet ./..." and a release
# build cannot compile it. The built interface and the hub binary that
# embeds it (make build) must not mention it either, and git ignores its
# binary wherever a go build drops it.

SHIP_MODULE    := github.com/minosfleet/minosd
SHIP_MAINS     := $(SHIP_MODULE)/cmd/minosd $(SHIP_MODULE)/cmd/minosctl $(SHIP_MODULE)/cmd/minosd-agent
SHIP_PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64
DEV_MAIN       := $(SHIP_MODULE)/$(WEB_DIR)/devserver
DEV_STRINGS    := devserver|acceptAnyCredential|127\.0\.0\.1:87[0-9][0-9]
DEV_BINARIES   := devserver devserver.exe $(WEB_DIR)/devserver.exe \
                  $(WEB_DIR)/devserver/devserver $(WEB_DIR)/devserver/devserver.exe
LIST_MAINS     := -f '{{if eq .Name "main"}}{{.ImportPath}}{{end}}' ./...

.PHONY: ship-check
check-hub: ship-check

ship-check: web-build build
	@fail=0; \
	for p in $(SHIP_PLATFORMS); do \
	  mains=$$(GOOS=$${p%/*} GOARCH=$${p#*/} go list $(LIST_MAINS)) \
	    || { echo "ship-check: go list failed for $$p; cannot tell what builds"; exit 1; }; \
	  for m in $$mains; do \
	    case " $(SHIP_MAINS) " in *" $$m "*) ;; \
	    *) echo "ship-check: $$m is a command that builds without a tag on $$p; only the shipped commands may"; fail=1;; esac; \
	  done; \
	done; \
	tagged=$$(go list -tags devserver $(LIST_MAINS)) \
	  || { echo "ship-check: go list -tags devserver failed"; exit 1; }; \
	case " $$(echo $$tagged) " in *" $(DEV_MAIN) "*) ;; \
	*) echo "ship-check: $(DEV_MAIN) is not found under its tag: this check no longer sees what it guards"; fail=1;; esac; \
	if [ ! -f $(WEB_DIR)/dist/index.html ]; then \
	  echo "ship-check: $(WEB_DIR)/dist is not built; cannot tell what it contains"; exit 1; fi; \
	found=$$(grep -rlaiE '$(DEV_STRINGS)' $(WEB_DIR)/dist); \
	if [ -n "$$found" ]; then \
	  echo "ship-check: the built interface mentions the development server in:"; echo "$$found"; fail=1; fi; \
	if grep -qaiE '$(DEV_STRINGS)' $(STORE_WORK)/minosd; then \
	  echo "ship-check: the hub binary $(STORE_WORK)/minosd mentions the development server"; fail=1; fi; \
	for b in $(DEV_BINARIES); do \
	  if ! git check-ignore -q "$$b"; then \
	    echo "ship-check: $$b, where a go build drops the development server, is not ignored by git"; fail=1; fi; \
	done; \
	if [ "$$fail" -ne 0 ]; then exit 1; fi; \
	echo "ship-check: only the shipped commands build without a tag; the built interface, the hub binary and git carry no development server"

# Attach and detach on real Talos clusters of both supported lines. Not part
# of "make check": it needs the clusters, and stand-check changes them. A
# stand is a directory with the kubeconfig and the talosconfig of a cluster
# made for this purpose and named minosd-*; anything else is refused (see the
# head of internal/attach/stand_test.go, and docs/attach.md).
#   make stand-dry-run STAND_113=<dir> TALOSCTL_113=<talosctl 1.13.x> STAND_114=<dir> TALOSCTL_114=<talosctl 1.14.x>
#     "detach --dry-run" on both clusters: reading commands only.
#   make stand-check   (the same variables)
#     the dry run, then attach followed by detach on the clusters of the
#     lines in STAND_ATTACH, once for each form in STAND_PRIOR that the
#     configuration holds the feature in before attach: "absent", and four
#     forms of the switched-off field, which the test writes first and
#     removes at its end: "disabled" (an explicit "enabled: false"), "empty"
#     (the field as {}), "lists" ("enabled: false" with lists) and
#     "lists-only" (lists without "enabled"). The cluster after detach is
#     compared with a snapshot taken before attach: every object, and the
#     parsed configuration of every machine, where an empty value is no
#     difference except the empty field of the feature. No object may carry
#     a mark of minosd afterwards (a label, annotation or finalizer).
#     With "disabled" and
#     "lists" the cluster is first left as an attach by hand of an earlier
#     version left it, with "empty" and "lists-only" as its "attach --apply"
#     did. While attached, the agent's objects get finalizers and more with
#     the agent's own rights, and detach must still leave nothing. Before
#     detach two things are planted: with the agent's rights an owner
#     reference whose name is lines of a listing that name a ClusterRole, a
#     Namespace and a ConfigMap of the test's own ("minosd-stand-victim*"),
#     which detach must not touch; and the agent's pod held by a finalizer
#     with its Deployment and ReplicaSet gone, on which detach must say that
#     the agent may be running and fail. Next to them the test puts a
#     ConfigMap, a Secret and a Deployment of its own into the agent's
#     namespace ("minosd-stand-hub"), labelled as the hub's chart labels its
#     objects: detach must leave them as they are, keep the namespace and
#     fail while they are there, and end clean once they and the pod are
#     gone. And two workloads whose names begin like the agent's
#     ("minosd-agent-proxy", a Deployment with its ReplicaSet and pod, and
#     the pod "minosd-agent-debug"): detach must leave them by their UIDs
#     and must not say of them that the agent may be running.
#     STAND_PLANT plants faults the run must then fail on, separated by
#     commas: "1" puts a label on an object of the owner while attached;
#     "config" makes the record of attach lie about the form the
#     configuration held (absent for a form of the field, the field switched
#     off for "absent"); "health" adds a machine that does not exist to the
#     last talosctl health of the run. Each plant names the checks that must
#     catch it: the log says "PLANT ... CAUGHT by" the one that did, and a
#     plant none of them caught fails the run with "PLANT ... NOT CAUGHT".
#   make stand-upgrade STAND_UPGRADE=<dir> TALOSCTL_113=... TALOSCTL_114=... STAND_UPGRADE_IMAGE=<installer of 1.14>
#     on a cluster of virtual machines on Talos 1.13: attach, upgrade the
#     control plane machines to Talos 1.14 with talosctl while attached,
#     detach on 1.14. After the upgrade the snapshots cannot be compared
#     whole: the feature must be back in the form it had, and no object may
#     carry a mark of minosd. STAND_PLANT=1, config and health as above:
#     the run must then fail.
#     Leaves the control plane on Talos 1.14 and the workers on 1.13.
#   make stand-upgrade-after-detach (the same variables)
#     on a cluster of virtual machines on Talos 1.13: attach and detach on
#     1.13 with every check of stand-check, then, with talosctl alone (no
#     minosctl, no hub, nothing of minosd in the cluster), upgrade every
#     machine to Talos 1.14, the control plane first, and run talosctl
#     health; every machine must be on 1.14, the feature in the owner's
#     form, and nothing of minosd there. STAND_PLANT=same-version installs
#     the version each machine runs instead: the run must then fail at the
#     check of the versions, and the cluster stays on Talos 1.13. Here
#     "health" plants in the talosctl health after the upgrade, and
#     STAND_PLANT=same-version,health sees that check fail on Talos 1.13.
#     Leaves every machine on Talos 1.14.
#   Neither upgrade goes back, so each run needs a cluster on Talos 1.13 made
#   again, takes one form of STAND_UPGRADE_PRIOR ("disabled" unless another
#   is asked for), and the two are separate targets: each starts from 1.13.
# KUBECTL=<binary> names the kubectl to run when it is not the one of the PATH.
# A stand that is not given fails the target instead of skipping its test: a
# test that was skipped has checked nothing.
STAND_ATTACH ?= 1.13,1.14
STAND_PRIOR  ?= absent,disabled,empty,lists,lists-only
STAND_UPGRADE_PRIOR ?= disabled
STAND_ENV = MINOSD_STAND_REQUIRED=1 MINOSD_KUBECTL="$(KUBECTL)" \
	MINOSD_STAND_113="$(STAND_113)" MINOSD_TALOSCTL_113="$(abspath $(TALOSCTL_113))" \
	MINOSD_STAND_114="$(STAND_114)" MINOSD_TALOSCTL_114="$(abspath $(TALOSCTL_114))"

STAND_UPGRADE_ENV = MINOSD_STAND_REQUIRED=1 MINOSD_KUBECTL="$(KUBECTL)" MINOSD_STAND_UPGRADE="$(STAND_UPGRADE)" MINOSD_STAND_UPGRADE_IMAGE="$(STAND_UPGRADE_IMAGE)" \
	MINOSD_TALOSCTL_113="$(TALOSCTL_113)" MINOSD_TALOSCTL_114="$(TALOSCTL_114)" MINOSD_STAND_PRIOR="$(STAND_UPGRADE_PRIOR)" MINOSD_STAND_PLANT="$(STAND_PLANT)"

.PHONY: stand-dry-run stand-check stand-upgrade stand-upgrade-after-detach stand-apply

# The manage mode's engine on the stands, from the host (the head of
# internal/agent/apply/stand_test.go): a node label applied and confirmed on
# every machine, then a change that cuts the worker off its network, which
# Talos's try window must take back, then every machine put back as it was
# and compared with its start. It creates the namespace minosd-system for
# its Events and refuses a stand that has one (an attached cluster); the
# Events are written as the agent's account under the switch's Role, and
# the account is first seen to have no right without it. On 1.13 it also
# changes the API server's arguments, once with a flag it refuses. The
# manage image is built and checked first.
#   make stand-apply STAND_113=<dir> STAND_114=<dir>   (either or both)
stand-apply: agent-manage-image-build
stand-apply:
	@[ -n "$(STAND_113)$(STAND_114)" ] || { echo "usage: make stand-apply STAND_113=<dir> STAND_114=<dir>"; exit 2; }
	MINOSD_STAND_113="$(STAND_113)" MINOSD_STAND_114="$(STAND_114)" \
	  go test -tags stand -count=1 -v -timeout 40m -run '^TestStandApply$$' ./internal/agent/apply/

stand-dry-run:
	$(STAND_ENV) go test -tags stand -count=1 -v -run '^TestStandDryRun$$' ./internal/attach/

stand-check:
	$(STAND_ENV) MINOSD_STAND_ATTACH="$(STAND_ATTACH)" MINOSD_STAND_PRIOR="$(STAND_PRIOR)" MINOSD_STAND_PLANT="$(STAND_PLANT)" \
	  go test -tags stand -count=1 -v -timeout 60m -run '^TestStand(DryRun|AttachDetach)$$' ./internal/attach/

stand-upgrade:
	$(STAND_UPGRADE_ENV) go test -tags stand -count=1 -v -timeout 90m -run '^TestStandUpgrade$$' ./internal/attach/

stand-upgrade-after-detach:
	$(STAND_UPGRADE_ENV) go test -tags stand -count=1 -v -timeout 90m -run '^TestStandUpgradeAfterDetach$$' ./internal/attach/

# The whole way on a stand of virtual machines, with the hub and the agent's
# own image (the head of internal/attach/stande2e_test.go, and docs/attach.md):
#   make stand-e2e STAND_114=<dir> TALOSCTL_114=<talosctl 1.14.x> [STAND_E2E=1.14] [KUBECTL=<binary>]
#     builds the hub, minosctl and the agent's image; starts a registry
#     container "minosd-registry-<run>" and the hub on the address this
#     machine has in the stand's network; adds a registry mirror for that
#     address to the configuration of every machine; creates the cluster and
#     a join token through the hub's API; runs "minosctl attach --apply";
#     waits until the API shows what the agent observed and holds it against
#     talosctl and kubectl; holds that the agent runs as two pods on
#     different machines, and deletes the pod that holds the agent's Lease
#     at least five times, on each machine, each time with the next pod's
#     report at the hub within 15 s; runs "minosctl detach" and the checks of
#     stand-check after a detach; then removes the image from the machines,
#     the mirror, the registry and the hub, and compares the stand with what
#     it was at the start. Nothing is pushed anywhere but that registry.
#     STAND_E2E names the lines, "1.14" or "1.13,1.14" (then with STAND_113
#     and TALOSCTL_113). It needs docker, and machines that pull their images
#     themselves and reach this machine: a stand in Docker Desktop is not
#     one; a stand in Docker on a Linux host is (make stand-ci below).
#     STAND_PLANT=view makes the test expect a Talos version no machine
#     runs; STAND_PLANT=mirror leaves the registry mirror in the
#     configuration until the stand was compared with its start;
#     STAND_PLANT=log puts the join token into what the test read of the
#     agent's log; STAND_PLANT=keys puts 16 characters of the Kubernetes
#     CA key's PEM body, over its private scalar, there. The run must then fail, and its log says "PLANT ...
#     CAUGHT by". The scenario suite's plants (skew, budget, stale, noop)
#     may be given together, as STAND_PLANT=skew,budget,stale,noop; each
#     is said caught on its own. Every run reads the cluster's keys from the owner's side
#     at its start (in memory only) and scans the hub's store and log, the
#     agent's log, what minosctl printed and what the API answered for
#     them, in several encodings; a hit names the kind, never the value. The test gets an hour for each line; a run that is
#     interrupted or comes near that hour tries to clean up before it
#     fails (not yet seen working on a stand), and docs/attach.md says
#     what such a run can leave. The test binary is
#     built and run by itself, not under "go test": the go command kills a
#     test it was told to interrupt within seconds, before it could clean
#     up.
#
#   make stand-faults STAND_114=<dir> TALOSCTL_114=<talosctl 1.14.x> [STAND_E2E=1.14] [KUBECTL=<binary>]
#     the same run with three faults from outside between the first view
#     and the detach (internal/attach/stande2e_faults_test.go): the agent's pod deleted with no grace
#     period, the hub stopped past the agent's longest backoff and started
#     on the same store, the hub frozen with SIGSTOP. Each is followed by
#     the checks that the view never went back, the agent enrolled once,
#     and the cluster is connected again within the fault's bound. About
#     35 minutes more than stand-e2e; go test gets 100 minutes per line.
#
#   make stand-wipe STAND_114=<dir> TALOSCTL_114=<talosctl 1.14.x> [STAND_E2E=1.14] [KUBECTL=<binary>]
#     the same run with the hub's store lost twice between the first view
#     and the detach (internal/attach/stande2e_wipe_test.go): once with the link CA's files kept, once
#     with them lost too. Each time the hub starts on an empty store, the
#     cluster is detached with the owner's record and attached to the new
#     hub, and the view the API shows must be the view before the loss,
#     less the hub's own fields. About a minute more than stand-e2e.
#     STAND_PLANT=wipe adds a line to the view before the first loss: the
#     comparison must catch it (after three more reads, about 3 minutes).
#
#   make stand-e2e-apply STAND_113=<dir> STAND_114=<dir> [STAND_E2E=1.13,1.14] ...
#     the same run with the manage mode through the API after the first
#     view (internal/attach/standapply_test.go): the manage image built
#     and pushed beside the agent's, manage.yaml applied, the setting apply
#     onRequest, a request of a node label that must end done with every
#     machine confirmed, and one that cuts the worker off its network, which
#     must end failed with the worker rolled back; then the agent back to
#     observe and every machine's configuration given back. go test gets
#     110 minutes per line.
STAND_E2E   ?= 1.14
comma       := ,
E2E_WORK    := tmp/_e2e
E2E_FAULTS  :=
E2E_WIPE    :=
E2E_APPLY   :=
E2E_MATRIX  :=
E2E_MATRIX_ONLY :=
E2E_SETTINGS_FORM :=
E2E_MIDRUN  :=
E2E_SETTINGS_FROM :=
# The directory of the stand's QEMU monitors, for the virtual IP phase.
E2E_VIRTUAL_IP :=
E2E_UPGRADE :=
E2E_UPGRADE_FIRST  ?= v1.14.6
E2E_UPGRADE_SECOND ?= v1.14.7
# E2E_UPGRADE_KILL=0 leaves the agent's pod alone in the last request.
E2E_UPGRADE_KILL   ?=
E2E_KUBE    :=
E2E_SCEN_KUBE :=
E2E_SCEN_TALOS :=
E2E_TALOS_TO ?= v1.14.7
E2E_DNS     :=
# privateKey or tooLarge: why no configuration is taken from the stand's control planes (a manifest of the owner's).
E2E_NO_IMPORT :=
E2E_DRAIN   :=
E2E_OWNER_UPGRADE :=
E2E_KUBE_TO ?= v1.37.3
# The QEMU monitor socket of the stand's worker, whose link the phase cuts.
E2E_KUBE_CUT ?=
E2E_NO_LINK ?=
E2E_MINUTES := 60

# The same run on a cluster made for it, for CI (build/stand/ci.sh):
#   make stand-ci [STAND_CI_LINE=1.13|1.14] [STAND_CI_TARGET=<test>] [STAND_CI_RUN=<id>] [STAND_PLANT=<plant>]
#     creates the Talos cluster minosd-ci-<id> in Docker (the line's talosctl
#     of this Makefile and its Talos image below by digest, one control plane and
#     one worker, the network STAND_CI_CIDR), with its talosconfig and
#     kubeconfig in a directory of its own; waits for its health; runs
#     "make stand-e2e" on it, or the longer test STAND_CI_TARGET names; and destroys it afterwards whatever the
#     outcome, also when interrupted. Refuses a name already taken. Linux
#     only; the output is copied to
#     tmp/stand-ci/stand-ci.log, the only file CI keeps.
#   make stand-ci-sweep STAND_CI_RUN=<id>
#     removes what a run that was killed outright left in Docker.
STAND_CI_LINE   ?= 1.14
STAND_CI_TARGET ?= stand-e2e
STAND_CI_IMAGE_113 := ghcr.io/siderolabs/talos:v$(TALOSCTL_113_VERSION)@sha256:baccad1a702110fb6dcd19b6bb8f3648577aeab4af610cc9a8dd70364f99ad87
STAND_CI_IMAGE_114 := ghcr.io/siderolabs/talos:v$(TALOSCTL_114_VERSION)@sha256:2bd72b810f540a75d5b1c8c3739ada000fff9beec18c941790c34b9592f1a8ff
STAND_CI_IMAGE     = $(STAND_CI_IMAGE_$(subst .,,$(STAND_CI_LINE)))
STAND_CI_TALOSCTL  = $(TALOSCTL_$(subst .,,$(STAND_CI_LINE)))
STAND_CI_RUN   ?=
STAND_CI_CIDR  ?= 10.251.0.0/24
STAND_CI_ENV = STAND_CI_LINE="$(STAND_CI_LINE)" STAND_CI_TARGET="$(STAND_CI_TARGET)" TALOSCTL="$(abspath $(STAND_CI_TALOSCTL))" KUBECTL="$(abspath $(KUBECTL_PINNED))" STAND_CI_IMAGE="$(STAND_CI_IMAGE)" \
	STAND_CI_RUN="$(STAND_CI_RUN)" STAND_CI_CIDR="$(STAND_CI_CIDR)" STAND_CI_PLANT="$(STAND_PLANT)" \
	STAND_CI_LOG="$(abspath tmp/stand-ci/stand-ci.log)" MAKE="$(MAKE)"

.PHONY: stand-ci stand-ci-sweep
stand-ci: $(TALOSCTL_113) $(TALOSCTL_114) $(KUBECTL_PINNED)
	$(STAND_CI_ENV) build/stand/ci.sh

stand-ci-sweep:
	STAND_CI_RUN="$(STAND_CI_RUN)" build/stand/ci.sh sweep

.PHONY: stand-e2e stand-e2e-line stand-faults stand-midrun stand-wipe stand-e2e-apply stand-e2e-apply-matrix stand-e2e-settings-form stand-e2e-virtual-ip stand-e2e-registry-rm stand-e2e-upgrade stand-e2e-kube stand-e2e-dns stand-e2e-drain stand-scenario-kube stand-scenario-talos stand-scenarios stand-e2e-owner-upgrade
# The manage mode through the API (internal/attach/standapply_test.go): the
# owner's manage.yaml, the setting apply, a request of a node label that
# must end done, and one that cuts the worker off, which must end failed
# with the worker rolled back; then the agent back to observe and every
# machine's configuration back. About 30 minutes more than stand-e2e.
# E2E_NO_LINK=1 leaves the cut out, for machines without a link that Talos
# sets up (a cluster in Docker); a machine that has one then fails the run.
stand-e2e-apply:
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_MINUTES=110

# The apply matrix (internal/attach/standmatrix_test.go) at the start of the
# apply phase: one request per change of a broad set Talos takes on a running
# machine (v1alpha1 fields, the multi-documents, removals, a revert), each judged against Talos's own dry run of a try and read back on
# the machine. About three hours more than stand-e2e-apply.
stand-e2e-apply-matrix:
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_MATRIX=1 E2E_MINUTES=300

# The hub, then the agent's pod, killed in the middle of an apply
# (internal/attach/standmidrun_test.go), in place of the apply phase's own
# steps: each request must end done all the same, every machine confirmed and
# holding the change also once Talos would have taken a try back. About 35
# minutes more than stand-e2e.
stand-midrun:
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_MIDRUN=1 E2E_MINUTES=110

# The settings form through the API (internal/attach/standsettingsform_test.go),
# in place of the apply phase's own steps, on a stand of one control plane and
# two workers: an import saved in the settings form that every machine
# matches; a sysctl added, then its line deleted (back to Talos's default);
# machine.certSANs replaced whole; a value removed on one worker by its
# layer; values changed by hand with talosctl, asked about before they are
# overwritten and left alone when changed during a request; then an intent an
# earlier release saved in an old form: read, never written or applied.
# E2E_SETTINGS_FROM=6 leaves steps 2 to 5 out.
stand-e2e-settings-form:
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_SETTINGS_FORM=1 E2E_MINUTES=200

# The control plane that holds Talos's virtual IP goes silent
# (internal/attach/standvirtualip_test.go), in place of the apply phase's own
# steps, on a stand of three control planes: the hub keeps it under its own
# address, a request of every machine changes none, and the same request ends
# done when it is back. E2E_VIRTUAL_IP is the directory of the QEMU
# monitors, one NAME.monitor for each machine.
stand-e2e-virtual-ip:
	@test -d "$(E2E_VIRTUAL_IP)" || { echo "stand-e2e-virtual-ip: E2E_VIRTUAL_IP names no directory"; exit 1; }
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_VIRTUAL_IP="$(E2E_VIRTUAL_IP)" E2E_MINUTES=120

# Upgrade requests through the API (internal/attach/standupgrade_test.go),
# on a stand of one control plane and one worker of the 1.14 line: a stop
# mid-run, a drain held by a disruption budget with the agent's pod deleted
# mid-run (the next pod takes the run over), then every machine upgraded,
# the control plane first with the Lease's holder on it (the run is handed
# to the standby on the worker). Each machine reboots twice: the stand's
# disks grow. About 70 minutes more than stand-e2e.
stand-e2e-upgrade:
	$(MAKE) stand-e2e E2E_UPGRADE=1 E2E_MINUTES=130

# Upgrade requests of Kubernetes through the API
# (internal/attach/standkube_test.go), on a stand of one control plane and
# one worker that run a lower patch of E2E_KUBE_TO's minor:
# a gate that fails (the worker's link cut through E2E_KUBE_CUT, its QEMU
# monitor socket, while its kubelet is tried; Talos takes the try back; left
# out with E2E_NO_LINK=1, on a cluster in Docker),
# then every machine with the drain in steps (a pause after the API server's
# step, before the control plane's other components; a five-minute one before the
# worker, the agent's pod deleted during it, then a resume, and the hub
# killed and started again while the worker's kubelet is changed) that ends with
# the agent's sync of the bootstrap manifests, then talosctl upgrade-k8s
# --dry-run, which must find nothing left. No machine reboots. About 70
# minutes more than stand-e2e.
stand-e2e-kube:
	$(MAKE) stand-e2e E2E_KUBE=1 E2E_MINUTES=135

# The cluster's DNS down (internal/attach/standdns_test.go): after the
# first view CoreDNS is scaled to no pod for four minutes, a lookup of
# talos.default from a pod must fail, and the hub must keep showing the
# cluster connected with fresh reports: the agent reaches Talos through the
# API servers' addresses it learned. CoreDNS is scaled back before the
# detach, also when the run fails. About 10 minutes more than stand-e2e.
stand-e2e-dns:
	$(MAKE) stand-e2e E2E_DNS=1 E2E_MINUTES=75

stand-faults:
	$(MAKE) stand-e2e E2E_FAULTS=1 E2E_MINUTES=110

# The scenario suite's Kubernetes step (internal/attach/standscenkube_test.go),
# on a cluster of any size whose kubelets run one version below
# E2E_KUBE_TO: one request of every machine with the drain, watched every
# 5 s for the version skew (no kubelet newer than any API server) and for
# every API server moving before any controller manager or scheduler; then
# every component on the new version, talosctl health, and talosctl
# upgrade-k8s --dry-run finding nothing. About 60 minutes more than
# stand-e2e on three control planes and two workers.
stand-scenario-kube:
	$(MAKE) stand-e2e E2E_SCEN_KUBE=1 E2E_MINUTES=150

# The scenario suite's Talos step (internal/attach/standscentalos_test.go),
# on a cluster of any size with two workers at least, every machine below
# E2E_TALOS_TO: workloads a drain meets (a Deployment whose budget lets one
# go, a StatefulSet on node-bound volumes whose budget lets none go, a
# DaemonSet), one request of every machine with the drain; each held drain
# must pause and name its pods, the resume picks them, and the request ends
# done with every machine on the new version and the workloads back. Every
# machine reboots once. About 90 minutes more than stand-e2e on three
# control planes and two workers.
stand-scenario-talos:
	$(MAKE) stand-e2e E2E_SCEN_TALOS=1 E2E_MINUTES=200

# The owner's own upgrade of Talos to a line this minosd does not support
# (internal/attach/standownerup_test.go), before the detach: the agent in the
# manage mode, every machine upgraded with talosctl upgrade, control planes
# first, health between; the hub must show the new version and stay
# connected, refuse an apply and an upgrade of Kubernetes with their reasons
# and change nothing, and detach must finish at its first run and leave the
# cluster as before attach but for what the upgrade changed.
# E2E_OWNER_INSTALLER is the installer of the new version, by tag and
# digest (the tag is the version): the Image Factory's metal installer of
# the schematic without extensions, as ghcr.io/siderolabs/installer has no
# v1.15.0. A pull by digest was once answered "not found" there, so the
# test checks that the tag resolves to the digest before the upgrade, then
# gives the machines the tag. The talosctl of its line is TALOSCTL_115, the
# release binary checked against its sha256 as the others; an installer of
# another line is refused by the test, which names the talosctl it needs.
# Every machine reboots once. A whole run took about 12 minutes on one
# control plane and two workers.
E2E_OWNER_INSTALLER ?= factory.talos.dev/metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.15.0@sha256:0ced61c779287b8d8f59df11b25d2bb82d60bc5804da609e510bb118de7bd1c2
stand-e2e-owner-upgrade: $(TALOSCTL_115)
	$(MAKE) stand-e2e E2E_OWNER_UPGRADE=1 E2E_MINUTES=150

# The scenario suite whole, on one fresh stand of 3 control planes and 2
# workers, Talos 1.13 with Kubernetes one minor below E2E_KUBE_TO: attach,
# the manage mode's apply and revert (stand-e2e-apply), the Talos step to
# E2E_TALOS_TO, then the Kubernetes step on the new Talos, each with its
# watchers; detach compares the stand with its start. TALOSCTL_114 names
# the talosctl the steps after the Talos one run. About 3 hours on three control planes and two workers.
stand-scenarios:
	$(MAKE) stand-e2e E2E_APPLY=1 E2E_SCEN_TALOS=1 E2E_SCEN_KUBE=1 E2E_MINUTES=420

# The owner's reboot of a worker with talosctl's drain, after the agent's
# hand-overs (internal/attach/standtwo_test.go), on a stand of virtual
# machines with a worker that runs a pod of the agent: the drain must not
# wait on the agent, and the hub keeps showing the cluster connected. The
# worker reboots once. About 5 minutes more than stand-e2e.
stand-e2e-drain:
	$(MAKE) stand-e2e E2E_DRAIN=1 E2E_MINUTES=70

stand-wipe:
	$(MAKE) stand-e2e E2E_WIPE=1 E2E_MINUTES=80

# The console's attach line, pasted as an owner pastes it
# (internal/attach/standline_test.go): the hub's own attach.sh and
# minosctl archive, the wizard's questions answered in a terminal of the
# test, the agent's report, the link's steps, the mode's image, a detach.
# The hub and minosctl are of a version that is no release; the hub serves
# agent images a release signed, which the wizard checks. E2E_LINE is
# observe or manage. About 15 minutes.
E2E_LINE         := observe
# agents: the line reaches only the hub's agents' address (backlog 36).
E2E_LINE_VIA     :=
E2E_LINE_VERSION := v0.0.0-line+e2e
E2E_LINE_AGENT   := ghcr.io/minosfleet/minosd-agent:v0.2.0-alpha.15@sha256:3aff36d7031ec19c01647f6cb0c0ee57f62e7f9aa215b94b11ffb8f5fdf33a89
E2E_LINE_MANAGE  := ghcr.io/minosfleet/minosd-agent-manage:v0.2.0-alpha.15@sha256:24b00bcd7143cec4a37c05b85e5071ee3effb2bb1287a8a05a88461341b00592
E2E_LINE_WORK    := $(E2E_WORK)/line

stand-e2e-line: $(TALOSCTL_113) $(TALOSCTL_114)
	rm -rf $(E2E_LINE_WORK)
	mkdir -p $(E2E_LINE_WORK)/clients
	CGO_ENABLED=0 go build -ldflags "-X main.version=$(E2E_LINE_VERSION)" -o $(E2E_LINE_WORK)/minosd ./cmd/minosd
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "-X main.version=$(E2E_LINE_VERSION)" -o $(E2E_LINE_WORK)/minosctl ./cmd/minosctl
	tar -czf $(E2E_LINE_WORK)/clients/minosctl_$(E2E_LINE_VERSION:v%=%)_linux_amd64.tar.gz -C $(E2E_LINE_WORK) minosctl
	cd $(E2E_LINE_WORK)/clients && sha256sum minosctl_*.tar.gz > checksums.txt
	go test -c -tags stand -o $(E2E_LINE_WORK)/attach.test ./internal/attach/
	cd internal/attach && $(STAND_ENV) MINOSD_STAND_E2E="$(STAND_E2E)" MINOSD_E2E_LINE="$(E2E_LINE)" MINOSD_E2E_LINE_VIA="$(E2E_LINE_VIA)" \
	  MINOSD_E2E_HUB="$(abspath $(E2E_LINE_WORK)/minosd)" MINOSD_E2E_MINOSCTL="$(abspath $(E2E_LINE_WORK)/minosctl)" \
	  MINOSD_E2E_CLIENTS="$(abspath $(E2E_LINE_WORK)/clients)" MINOSD_E2E_LINE_AGENT="$(E2E_LINE_AGENT)" MINOSD_E2E_LINE_MANAGE="$(E2E_LINE_MANAGE)" \
	  $(abspath $(E2E_LINE_WORK)/attach.test) -test.count=1 -test.v -test.timeout 45m -test.run '^TestStandAttachLine$$'

# A run of stand-e2e that was killed leaves its registry container, and the
# next run stops at it and names it. This removes that one container and
# nothing else: make stand-e2e-registry-rm REGISTRY=minosd-registry-<run>
stand-e2e-registry-rm:
	@echo "$(REGISTRY)" | grep -Eq '^minosd-registry-[0-9a-f]{8}$$' || { echo "stand-e2e-registry-rm: REGISTRY is the name a stopped run said: minosd-registry- and 8 hex digits"; exit 2; }
	docker inspect --format '{{.Name}} {{.Config.Image}} started {{.State.StartedAt}}' "$(REGISTRY)"
	docker rm --force --volumes "$(REGISTRY)"

stand-e2e: $(TALOSCTL_113) $(TALOSCTL_114) build agent-image-build $(if $(E2E_APPLY)$(E2E_UPGRADE)$(E2E_KUBE)$(E2E_SCEN_KUBE)$(E2E_SCEN_TALOS)$(E2E_OWNER_UPGRADE),agent-manage-image-build)
	mkdir -p $(E2E_WORK)
	CGO_ENABLED=0 go build -o $(E2E_WORK)/minosctl ./cmd/minosctl
	go test -c -tags stand -o $(E2E_WORK)/attach.test ./internal/attach/
	cd internal/attach && $(STAND_ENV) MINOSD_STAND_E2E="$(STAND_E2E)" MINOSD_E2E_PLANT="$(STAND_PLANT)" MINOSD_E2E_FAULTS="$(E2E_FAULTS)" MINOSD_E2E_WIPE="$(E2E_WIPE)" \
	  MINOSD_E2E_APPLY="$(E2E_APPLY)" MINOSD_E2E_MATRIX="$(E2E_MATRIX)" MINOSD_E2E_MATRIX_ONLY="$(E2E_MATRIX_ONLY)" MINOSD_E2E_SETTINGS_FORM="$(E2E_SETTINGS_FORM)" MINOSD_E2E_SETTINGS_FROM="$(E2E_SETTINGS_FROM)" MINOSD_E2E_MIDRUN="$(E2E_MIDRUN)" MINOSD_E2E_NO_LINK="$(E2E_NO_LINK)" MINOSD_E2E_VIRTUAL_IP="$(E2E_VIRTUAL_IP)" MINOSD_E2E_UPGRADE="$(E2E_UPGRADE)" MINOSD_E2E_UPGRADE_FIRST="$(E2E_UPGRADE_FIRST)" MINOSD_E2E_UPGRADE_SECOND="$(E2E_UPGRADE_SECOND)" MINOSD_E2E_UPGRADE_KILL="$(E2E_UPGRADE_KILL)" MINOSD_E2E_KUBE="$(E2E_KUBE)" MINOSD_E2E_SCEN_KUBE="$(E2E_SCEN_KUBE)" MINOSD_E2E_SCEN_TALOS="$(E2E_SCEN_TALOS)" MINOSD_E2E_TALOS_TO="$(E2E_TALOS_TO)" MINOSD_E2E_DNS="$(E2E_DNS)" MINOSD_E2E_NO_IMPORT="$(E2E_NO_IMPORT)" MINOSD_E2E_DRAIN="$(E2E_DRAIN)" MINOSD_E2E_KUBE_TO="$(E2E_KUBE_TO)" MINOSD_E2E_KUBE_CUT="$(E2E_KUBE_CUT)" \
	  MINOSD_E2E_OWNER_UPGRADE="$(E2E_OWNER_UPGRADE)" MINOSD_E2E_OWNER_INSTALLER="$(E2E_OWNER_INSTALLER)" MINOSD_TALOSCTL_115="$(if $(E2E_OWNER_UPGRADE),$(abspath $(TALOSCTL_115)))" MINOSD_E2E_MANAGE_DIGEST="$(abspath $(IMAGE_WORK)/agent-manage-oci.digest)" \
	  MINOSD_E2E_MANAGE_KO_FLAGS="$(AGENT_MANAGE_KO_FLAGS)" MINOSD_E2E_MANAGE_KO_CONFIG="$(abspath build/image/manage/.ko.yaml)" \
	  MINOSD_E2E_HUB="$(abspath $(STORE_WORK)/minosd)" MINOSD_E2E_MINOSCTL="$(abspath $(E2E_WORK)/minosctl)" \
	  MINOSD_E2E_AGENT_DIGEST="$(abspath $(IMAGE_WORK)/agent-oci.digest)" MINOSD_E2E_AGENT_MAIN="$(AGENT_IMAGE_MAIN)" \
	  MINOSD_E2E_KO="$(abspath $(KO))" MINOSD_E2E_KO_FLAGS="$(AGENT_KO_FLAGS)" \
	  KO_CONFIG_PATH="$(abspath build/image/.ko.yaml)" SOURCE_DATE_EPOCH="$(IMAGE_EPOCH)" MINOSD_VERSION="$(MINOSD_VERSION)" \
	  $(abspath $(E2E_WORK)/attach.test) -test.count=1 -test.v -test.timeout $$(( $(E2E_MINUTES) * $(words $(subst $(comma), ,$(STAND_E2E))) ))m -test.run '^TestStandEndToEnd$$'

# ---------------------------------------------------------------------------
# Releases: the binaries, archives, checksums and SBOMs, built by goreleaser
# (build/release/goreleaser.yaml).
#
#   make release-snapshot      build minosd, minosctl, minosd-agent and
#                              minosd-agent-manage for linux/amd64,
#                              linux/arm64 and darwin/arm64 (the agents for
#                              Linux only) into
#                              dist/, with checksums and SBOMs; no tag needed,
#                              nothing signed, nothing published. The
#                              interface is built first and embedded in
#                              minosd; a minosd without it fails the build
#   make release-reproducible  build the interface and the snapshot twice, the
#                              second time with an empty Go build cache, and
#                              fail when the archives or the SBOMs differ
#   make release-publish       the release workflow only, on a tag: build that
#                              commit and upload it to a draft GitHub release;
#                              it refuses to run anywhere else
#
# goreleaser, syft and cosign are release archives or binaries checked
# against the sha256 of the release's own checksum file, like the linters.
GORELEASER_VERSION := 2.20.0
SYFT_VERSION       := 1.57.0
COSIGN_VERSION     := 3.1.4
ifeq ($(UNAME_SM),Linux-x86_64)
  GORELEASER_OSARCH := Linux_x86_64
  GORELEASER_SHA256 := d2483159e6007f814132cb56635ad30a70013dbeb813d6033a7e01adf6ae108c
  SYFT_OSARCH       := linux_amd64
  SYFT_SHA256       := 9c077a7d43029b3b13e98a8db720661e700c4d58db6352153a06395ae4a2a704
  COSIGN_OSARCH     := linux-amd64
  COSIGN_SHA256     := 424e2c97d0b45fd7a6b608a87f090f35633f4c23ece5f092d48bba11aaf4bbfa
else ifeq ($(UNAME_SM),Linux-aarch64)
  GORELEASER_OSARCH := Linux_arm64
  GORELEASER_SHA256 := 2dada0a6bbcd10f3a05228d98e77d25fb362efb9e5bab6362cf37e64c8a26cb9
  SYFT_OSARCH       := linux_arm64
  SYFT_SHA256       := 410cbfa0ae0f63246bc0057843760b1de2833cd23919e025e368fd7681308cdb
  COSIGN_OSARCH     := linux-arm64
  COSIGN_SHA256     := ade83b7aac62e131cacfe96d958948b2150cc9efec46a570a2649b8e27dedad2
else ifeq ($(UNAME_SM),Darwin-arm64)
  GORELEASER_OSARCH := Darwin_arm64
  GORELEASER_SHA256 := 50bd83a6fcbf1dac272cfc4c46f9116052a9b0b463404a044af71a832fd92ad6
  SYFT_OSARCH       := darwin_arm64
  SYFT_SHA256       := 17012a5a110323bb1069e513a8665f1ae445905c56b4e3f9a9df4f95c5bb6161
  COSIGN_OSARCH     := darwin-arm64
  COSIGN_SHA256     := 9f9b8cd557cf2e5b3df3373a00baa005a86b02391e3e06dd0ce37b3a1533d3a4
else ifeq ($(UNAME_SM),Darwin-x86_64)
  GORELEASER_OSARCH := Darwin_x86_64
  GORELEASER_SHA256 := a1dfe9492c67b860129bc08fa5952955f0666abe4741e1846f93a6c6b47360e6
  SYFT_OSARCH       := darwin_amd64
  SYFT_SHA256       := f0e8568a9429ac1c8e4ae9e9c399fede5fcd09e4a7348b47b0532baf1c6500c1
  COSIGN_OSARCH     := darwin-amd64
  COSIGN_SHA256     := 9d1e4abe2b6be279ed0d2ff706fde1ccd738747c834e3e6d44039c238867334f
endif
GORELEASER_URL := https://github.com/goreleaser/goreleaser/releases/download/v$(GORELEASER_VERSION)/goreleaser_$(GORELEASER_OSARCH).tar.gz
GORELEASER     := .tools/goreleaser-$(GORELEASER_VERSION)/goreleaser
SYFT_URL       := https://github.com/anchore/syft/releases/download/v$(SYFT_VERSION)/syft_$(SYFT_VERSION)_$(SYFT_OSARCH).tar.gz
SYFT           := .tools/syft-$(SYFT_VERSION)/syft
COSIGN_URL     := https://github.com/sigstore/cosign/releases/download/v$(COSIGN_VERSION)/cosign-$(COSIGN_OSARCH)
COSIGN         := .tools/cosign-$(COSIGN_VERSION)/cosign
RELEASE_WORK   := tmp/_release

.PHONY: release-snapshot release-reproducible release-publish

$(GORELEASER):
	$(call fetch-tool,$(GORELEASER_URL),$(GORELEASER_SHA256))

$(SYFT):
	$(call fetch-tool,$(SYFT_URL),$(SYFT_SHA256))

$(COSIGN):
	$(call fetch-binary,$(COSIGN_URL),$(COSIGN_SHA256))

release-snapshot: $(GORELEASER) $(SYFT) web-build
	GORELEASER=$(CURDIR)/$(GORELEASER) SYFT=$(CURDIR)/$(SYFT) build/release/goreleaser.sh snapshot

release-reproducible: $(GORELEASER) $(SYFT) $(WEB_STAMP)
	GORELEASER=$(CURDIR)/$(GORELEASER) SYFT=$(CURDIR)/$(SYFT) WEB_BUILD='$(MAKE) --no-print-directory web-build' \
	  build/release/reproducible.sh $(RELEASE_WORK)

release-publish: $(GORELEASER) $(SYFT) $(COSIGN) web-build
	GORELEASER=$(CURDIR)/$(GORELEASER) SYFT=$(CURDIR)/$(SYFT) COSIGN=$(CURDIR)/$(COSIGN) build/release/goreleaser.sh publish

# The minosctl archives the hub's image carries (build/release/clients.sh),
# into $(RELEASE_CLIENTS): in the release workflow on a tag, the archives of
# the release, built as publish builds them; elsewhere those of a snapshot,
# whose version (printed) the image must then be built with:
#   make image-build IMAGE_CLIENTS=$(RELEASE_CLIENTS) MINOSD_VERSION=<printed>
RELEASE_CLIENTS := tmp/_clients
.PHONY: release-clients
release-clients: $(GORELEASER) $(SYFT) web-build
	GORELEASER=$(CURDIR)/$(GORELEASER) SYFT=$(CURDIR)/$(SYFT) build/release/goreleaser.sh $(if $(filter true,$(GITHUB_ACTIONS)),build,snapshot)
	build/release/clients.sh collect dist $(RELEASE_CLIENTS) $(if $(filter true,$(GITHUB_ACTIONS)),$(MINOSD_VERSION))

# The images and the chart of a release (build/release/images.sh).
#
#   make release-images-snapshot  build the hub's image and both agent images
#                                 (checked as image-build and agent-image-build
#                                 check them), an SPDX SBOM of each image for
#                                 each platform, and the chart packaged with
#                                 its defaults pinned to those images by digest,
#                                 into tmp/_release-images; nothing pushed.
#                                 Linux only: it sets file times with GNU touch
#   make release-images-rehearse  the same, then the path of publish against a
#                                 registry that lives for the run (the pinned
#                                 registry image, on localhost): staging tags,
#                                 the digest compare, the release tags with
#                                 docker buildx, the chart, and signatures with
#                                 a key made for the run (no public log), each
#                                 read back; then a re-run, which must move
#                                 nothing, and two runs that must stop: another
#                                 chart under the version, and a release tag
#                                 moved (build/release/rehearse.sh). Needs
#                                 Docker with buildx
#   make release-images-publish   the release workflow only, on a tag: push to
#                                 ghcr.io under the repository's owner, and sign
#                                 while the repository is public
#   make release-refs-check       the image and chart names in the chart, the
#                                 Makefile, the release scripts, minosctl and
#                                 the documentation agree (part of check-contract,
#                                 so of every pull request)
RELEASE_IMAGES_ENV = HELM=$(CURDIR)/$(HELM) SYFT=$(CURDIR)/$(SYFT) KO=$(CURDIR)/$(KO) \
  MAKE="$(MAKE)" MINOSD_VERSION=$(MINOSD_VERSION)
RELEASE_IMAGES_DEPS = $(HELM) $(SYFT) $(KO) image-build agent-image-build agent-manage-image-build
REHEARSE_REGISTRY_IMAGE := docker.io/library/registry:3.1.2@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c

.PHONY: release-images-snapshot release-images-rehearse release-images-publish release-refs-check
check-contract: release-refs-check

release-images-snapshot: $(RELEASE_IMAGES_DEPS)
	$(RELEASE_IMAGES_ENV) build/release/images.sh snapshot

release-images-rehearse: $(RELEASE_IMAGES_DEPS) $(COSIGN)
	@name=minosd-release-rehearse-$$$$; \
	docker run -d --rm --name $$name -p 127.0.0.1::5000 $(REHEARSE_REGISTRY_IMAGE) >/dev/null || exit 1; \
	trap "docker rm -f $$name >/dev/null 2>&1" EXIT; \
	port=$$(docker port $$name 5000/tcp | sed -n 's/^127\.0\.0\.1:\([0-9]*\)$$/\1/p' | head -1); \
	[ -n "$$port" ] || { echo "release-images-rehearse: the registry has no port"; exit 1; }; \
	for i in $$(seq 1 50); do curl -fsS -o /dev/null http://localhost:$$port/v2/ && break; sleep 0.2; done; \
	$(RELEASE_IMAGES_ENV) COSIGN=$(CURDIR)/$(COSIGN) build/release/rehearse.sh localhost:$$port

release-images-publish: $(RELEASE_IMAGES_DEPS) $(COSIGN)
	$(RELEASE_IMAGES_ENV) COSIGN=$(CURDIR)/$(COSIGN) build/release/images.sh publish

release-refs-check:
	build/release/refs-check.sh

# Known vulnerabilities.
#
#   make vulncheck   fail when the code calls a function with a known
#                    vulnerability, in a module it uses or in the standard
#                    library of the pinned toolchain
#
# Dependabot raises the modules once a week, but not gRPC and the COSI runtime
# on their own: they follow the Talos machinery (see .github/dependabot.yml).
# A vulnerability in them, or in any module, is caught here instead.
#
# govulncheck is a tool in go.mod. It reads the Go vulnerability database at
# vuln.go.dev, run by the Go team like the module proxy and the checksum
# database the go command already uses. It downloads the database's index and
# then the entries of the vulnerabilities not fixed in the module versions in
# use. No request names a module path, but the set of entries it asks for
# tells vuln.go.dev something about which modules and versions those are.
# Without network access it cannot read the database and the target fails.
# VULNCHECK_DB=file:///<dir> points it at an unpacked copy of
# https://vuln.go.dev/vulndb.zip instead. The go command still needs the
# modules and the pinned toolchain: run this target once with network access
# to fill the module cache, then offline with GOPROXY=off as well.
#
# govulncheck exits 0 when no vulnerable function is called and 3 when one is;
# anything else (1 for an error such as an unreachable database, 2 for a usage
# error) means it could not tell, and fails too. A vulnerability in a package
# that is imported but whose vulnerable functions are not called, or in a
# module that is only required, is counted in the summary and does not fail.
#
# Three scans, without test files:
#   - the module's code in source mode, ./... with the build tags of what
#     ships (none);
#   - the development tools in source mode, under their own tags: the
#     allow-list generator of the newest Talos line (devtool) and the
#     development server of the interface (devserver);
#   - the allow-list generator of the Talos 1.13 line, built with its own
#     module file and scanned as a binary: source mode cannot take -modfile,
#     because the package loader asks for the Go version with GO111MODULE=off
#     and GOFLAGS=-modfile then fails. A binary scan names the vulnerable
#     functions linked in, without call traces.
#
# First a canary shows that the gate still sees a vulnerable function, in both
# modes: a scratch module that calls golang.org/x/text/language.Parse of v0.3.5
# (GO-2021-0113, fixed in v0.3.7) must be reported with exit code 3, scanned
# as source and, built, as a binary. It lives in tmp/_vuln, outside the
# module's packages; its go.sum pins what it fetches.
GOVULNCHECK    := go tool govulncheck
VULNCHECK_DB   ?= https://vuln.go.dev
VULN_WORK      := tmp/_vuln
VULN_CANARY    := $(VULN_WORK)/canary
VULN_CANARY_BIN := $(VULN_WORK)/canary.bin
VULN_CANARY_ID := GO-2021-0113
VULN_ALLOWLIST_113 := $(VULN_WORK)/allowlist-gen-1.13
VULN_ALLOWLIST_114 := $(VULN_WORK)/allowlist-gen-1.14

.PHONY: vulncheck
check-go-static: vulncheck

vulncheck:
	rm -rf $(VULN_CANARY) $(VULN_CANARY_BIN) && mkdir -p $(VULN_CANARY)
	printf 'module example.invalid/vulncheck-canary\n\ngo 1.27\n\nrequire golang.org/x/text v0.3.5\n' > $(VULN_CANARY)/go.mod
	printf '%s\n' \
	  'golang.org/x/text v0.3.5 h1:i6eZZ+zk0SOf0xgBpEpPD18qWcJda6q1sxt3S0kzyUQ=' \
	  'golang.org/x/text v0.3.5/go.mod h1:5Zoc/QRtKVWzQhOtBMvqHzDpF6irO9z98xDceosuGiQ=' \
	  'golang.org/x/tools v0.0.0-20180917221912-90fa682c2a6e/go.mod h1:n7NCudcB/nEzxVGmLbDWY5pfWTLqBcC2KZ6jyYvM4mQ=' \
	  > $(VULN_CANARY)/go.sum
	printf 'package main\n\nimport (\n\t"fmt"\n\n\t"golang.org/x/text/language"\n)\n\nfunc main() { fmt.Println(language.Parse("en")) }\n' > $(VULN_CANARY)/main.go
	go build -C $(VULN_CANARY) -o $(CURDIR)/$(VULN_CANARY_BIN) .
	ok=1; \
	canary() { \
	  mode=$$1; shift; out=$(VULN_WORK)/canary-$$mode.txt; rc=0; \
	  $(GOVULNCHECK) -db '$(VULNCHECK_DB)' "$$@" > $$out 2>&1 || rc=$$?; \
	  if [ "$$rc" -ne 3 ] || ! grep -q '^Vulnerability #[0-9]*: $(VULN_CANARY_ID)$$' $$out; then \
	    cat $$out; \
	    echo "vulncheck: the canary's $(VULN_CANARY_ID) was not reported in $$mode mode (exit $$rc); this gate cannot tell a vulnerable function from none"; \
	    if [ "$$rc" -ne 0 ] && [ "$$rc" -ne 3 ]; then echo "vulncheck: is $(VULNCHECK_DB) reachable? see the Makefile for a local copy of the database"; fi; \
	    ok=0; return; fi; \
	  echo "vulncheck: the canary's $(VULN_CANARY_ID) is reported in $$mode mode (exit 3), so this scan can fail"; }; \
	canary source -C $(VULN_CANARY) ./...; \
	canary binary -mode binary $(VULN_CANARY_BIN); \
	if [ "$$ok" -ne 1 ]; then exit 1; fi
	go build -modfile=tools/allowlist-gen/talos-v1.13.mod -tags talos113,devtool -o $(VULN_ALLOWLIST_113) ./tools/allowlist-gen
	go build -modfile=tools/allowlist-gen/talos-v1.14.mod -tags devtool -o $(VULN_ALLOWLIST_114) ./tools/allowlist-gen
	fail=0; \
	verdict() { \
	  case $$1 in \
	  0) echo "vulncheck: $$2 $$3 no function with a known vulnerability";; \
	  3) echo "vulncheck: $$2 $$3 a function with a known vulnerability (above); raise the module or the toolchain to the version that fixes it"; fail=1;; \
	  *) echo "vulncheck: govulncheck could not check $$2 (exit $$1); is $(VULNCHECK_DB) reachable?"; fail=1;; \
	  esac; }; \
	rc=0; $(GOVULNCHECK) -db '$(VULNCHECK_DB)' ./... || rc=$$?; verdict $$rc "the module (./..., source)" calls; \
	rc=0; $(GOVULNCHECK) -db '$(VULNCHECK_DB)' -tags devtool,devserver ./tools/allowlist-gen ./tools/unpackzip ./web/devserver || rc=$$?; \
	  verdict $$rc "the development tools (allow-list generator on the module's machinery, development server; source)" call; \
	rc=0; $(GOVULNCHECK) -db '$(VULNCHECK_DB)' -mode binary $(VULN_ALLOWLIST_113) || rc=$$?; \
	  verdict $$rc "the Talos 1.13 allow-list generator (binary)" links; \
	rc=0; $(GOVULNCHECK) -db '$(VULNCHECK_DB)' -mode binary $(VULN_ALLOWLIST_114) || rc=$$?; \
	  verdict $$rc "the Talos 1.14 allow-list generator (binary)" links; \
	if [ "$$fail" -ne 0 ]; then exit 1; fi

# The licences of the dependencies: every licence file that covers a package
# built here, on every platform and with every build tag, is a text someone
# has read (tools/licences/texts.txt), and no module comes from the places
# ADR 0001 rules out. The interface's npm packages are held by web-check.
.PHONY: licences
check-go-static: licences
licences:
	go run -tags devtool ./tools/licences

# ---------------------------------------------------------------------------
# The agent link's protocol (proto/): generated Go code that is committed.
#
#   make proto-gen     regenerate the Go code of proto/
#   make proto-check   fail if the generated Go code differs from the tree
#
# protoc is a release archive, downloaded once into .tools/ and checked
# against the pinned sha256 of the build for this platform. The two
# generators are tools in go.mod, built into .tools/ at the pinned versions.
PROTOC_VERSION := 36.2
ifeq ($(UNAME_SM),Linux-x86_64)
  PROTOC_OSARCH := linux-x86_64
  PROTOC_SHA256 := 121f6c7afe1d4d0e3ea6aab9432038599250134cbf4474cb1167d2c7decd4278
else ifeq ($(UNAME_SM),Linux-aarch64)
  PROTOC_OSARCH := linux-aarch_64
  PROTOC_SHA256 := 8b8f18bd2b30346efbc698dd5a73dd7c805f3ef8380f6dfc95c768f3f1852f6a
else ifeq ($(UNAME_SM),Darwin-arm64)
  PROTOC_OSARCH := osx-aarch_64
  PROTOC_SHA256 := 9cd98a532c5c5e0c4161314de0225de27e4c8a323917b6ea7b1b714d3ae23466
else ifeq ($(UNAME_SM),Darwin-x86_64)
  PROTOC_OSARCH := osx-x86_64
  PROTOC_SHA256 := 228cc7add4616cc14ca5e80dee83209d44449a7aee95a914ae748fa374efb078
endif
PROTOC_URL   := https://github.com/protocolbuffers/protobuf/releases/download/v$(PROTOC_VERSION)/protoc-$(PROTOC_VERSION)-$(PROTOC_OSARCH).zip
PROTOC_DIR   := .tools/protoc-$(PROTOC_VERSION)
PROTOC       := $(PROTOC_DIR)/bin/protoc
PROTO_PLUGINS := .tools/proto-plugins
PROTO_DIR    := proto
PROTO_FILES  := $(shell find proto -name '*.proto' 2>/dev/null | sort)
PROTO_MODULE := github.com/minosfleet/minosd
PROTO_GO_DIR := internal/link/linkv1alpha1
PROTO_WORK   := tmp/_proto

.PHONY: proto-gen proto-check proto-plugins

check-go-static: proto-check

# A download that does not match the pinned checksum is deleted, never run.
# The archive is unpacked beside its place and moved there whole: a download
# or an unpack that fails leaves no partial tree that a later run would take
# for the tool.
$(PROTOC):
	@[ -n "$(PROTOC_SHA256)" ] || { echo "no pinned build of protoc for $(UNAME_SM)"; exit 1; }
	rm -rf $(PROTOC_DIR).unpacking && mkdir -p $(PROTOC_DIR).unpacking
	$(FETCH_CURL) -o $(PROTOC_DIR).unpacking/download.zip $(PROTOC_URL) || { rm -rf $(PROTOC_DIR).unpacking; exit 1; }; \
	if ! $(call sha256-is,$(PROTOC_DIR).unpacking/download.zip,$(PROTOC_SHA256)); then \
	  rm -rf $(PROTOC_DIR).unpacking; echo "checksum mismatch for $(PROTOC_URL)"; exit 1; fi; \
	mkdir $(PROTOC_DIR).unpacking/tree || exit 1; \
	go run -tags devtool ./tools/unpackzip $(PROTOC_DIR).unpacking/download.zip $(PROTOC_DIR).unpacking/tree bin/protoc include/ \
	  || { rm -rf $(PROTOC_DIR).unpacking; exit 1; }; \
	rm -rf $(PROTOC_DIR) && mv $(PROTOC_DIR).unpacking/tree $(PROTOC_DIR) && rm -rf $(PROTOC_DIR).unpacking || exit 1; \
	touch $@

# Built on every run: the go command decides whether anything changed.
proto-plugins:
	go build -o $(PROTO_PLUGINS)/protoc-gen-go google.golang.org/protobuf/cmd/protoc-gen-go
	go build -o $(PROTO_PLUGINS)/protoc-gen-connect-go connectrpc.com/connect/cmd/protoc-gen-connect-go

# $(call protoc-go,DIR): generate the Go code of every file of proto/ under DIR.
define protoc-go
$(PROTOC) -I $(PROTO_DIR) \
  --plugin=protoc-gen-go=$(PROTO_PLUGINS)/protoc-gen-go \
  --plugin=protoc-gen-connect-go=$(PROTO_PLUGINS)/protoc-gen-connect-go \
  --go_out=$(1) --go_opt=module=$(PROTO_MODULE) \
  --connect-go_out=$(1) --connect-go_opt=module=$(PROTO_MODULE) \
  $(PROTO_FILES)
endef

proto-gen: $(PROTOC) proto-plugins
	@[ -n "$(PROTO_FILES)" ] || { echo "proto-gen: no .proto file under $(PROTO_DIR)"; exit 1; }
	$(call protoc-go,.)
	@echo "proto-gen: $(PROTO_GO_DIR) regenerated"

# Regenerate into $(PROTO_WORK) and compare with the tree, both ways: a
# generated file that differs fails, and so does one that is in the tree and
# is no longer generated.
proto-check: $(PROTOC) proto-plugins
	@[ -n "$(PROTO_FILES)" ] || { echo "proto-check: no .proto file under $(PROTO_DIR)"; exit 1; }
	rm -rf $(PROTO_WORK) && mkdir -p $(PROTO_WORK)
	$(call protoc-go,$(PROTO_WORK))
	if ! diff -ru $(PROTO_GO_DIR) $(PROTO_WORK)/$(PROTO_GO_DIR); then \
	  echo "proto-check: $(PROTO_GO_DIR) differs from what $(PROTO_DIR) generates; run make proto-gen"; exit 1; fi; \
	echo "proto-check: generated Go code matches the tree"

include docs/design/link-protocol.mk
