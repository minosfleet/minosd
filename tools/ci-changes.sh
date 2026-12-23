#!/bin/sh
# Which groups of "make check" a change needs, from the paths it changed
# (one per line on stdin, as "git diff --name-only --no-renames" prints
# them). Prints key=value lines for $GITHUB_OUTPUT:
#
#   go=true|false      make check-go: format, vet, the tests under the race
#                      detector, the tests the race run cannot hold, the
#                      generated store and protocol code, the allow-list,
#                      govulncheck
#   stores=true|false  make check-stores: the PostgreSQL store, sign-in at Dex
#   web=true|false     make check-web: the interface's lint, types, unit
#                      tests, build, size budget, smoke and timing in a browser
#                      (against the development server, built from internal/)
#   hub=true|false     make check-hub: the hub binary with the interface
#                      embedded, its Go tests and browser smoke, what ships,
#                      the attach inventory of the interface; and
#                      make release-reproducible
#   go_pr=true|false, stores_pr=true|false, release_pr=true|false
#                      whether the Go test shards, check-stores, and
#                      release-reproducible, run on the pull request's own
#                      run too. They are the longest jobs, and the merge queue's entry runs them
#                      for every change that needs them: a pull request
#                      runs them itself only when it changes what they are
#                      about, or how they run. The shards: only for the Go
#                      module, whose update may break a test of any package.
#
# make check-contract (the API contract, the lint of the workflows, the
# links and word caps of the docs, the tests of their commands and settings
# (make docs-tests), the chart, this table's test, the test of
# tools/go-shard.sh, the release's references) runs on every change and is
# not listed here.
#
# The rows below are tried in order and the first that matches a path
# decides for it. Skipping is only for what is certainly untouched: a path
# no row knows, an empty list or no list at all runs everything, and so
# does a change of what every group is built from (the Makefile, the
# workflows, the Go module, the API contract, the tools). Documentation
# alone runs only check-contract, which checks its links; Go code runs every
# group (the agent's own packages all but the interface's); the interface alone skips the Go tests and the stores; the documents
# that Go tests read are named in a row of their own, and
# tools/ci-changes-test.sh fails when a Go file names a Markdown file that
# this table does not send to the Go group.
set -eu

go=false
stores=false
web=false
hub=false
go_pr=false
stores_pr=false
release_pr=false
all=false
any=false
while IFS= read -r f; do
  [ -n "$f" ] || continue
  any=true
  case "$f" in
    go.mod | go.sum) go_pr=true ;;
  esac
  case "$f" in
    Makefile | .github/* | go.mod | go.sum | tools/ci-changes.sh) stores_pr=true; release_pr=true ;;
    internal/store/* | internal/auth/*) stores_pr=true ;;
    build/* | cmd/*) release_pr=true ;;
  esac
  case "$f" in
    # What every group is built from.
    Makefile | *.mk | .github/* | go.mod | go.sum | api/* | tools/*) all=true ;;
    # Documents that Go tests read: the attach inventory and the hub's
    # headers are compared with them.
    docs/attach.md | docs/hub.md) go=true ;;
    # Go code, and what Go tests read beside it (testdata, schemas). The
    # hub's binary is built from it and the interface's attach inventory is
    # generated from internal/attach: the hub group runs too. The browser
    # checks of check-web run against the development server, which is built
    # from internal/ (the API, search, intents, history, the protocol): the
    # web group runs too. tools/ci-changes-test.sh fails when the development
    # server is built from a package this table does not send to web.
    # The rest of the agent is not in that server; two of its files are
    # read by a test of the interface.
    internal/agent/allowlist/* | internal/agent/livelist/* | internal/agent/apply/engine.go | internal/agent/apply/events.go) go=true; stores=true; web=true; hub=true ;;
    internal/agent/*) go=true; stores=true; hub=true ;;
    cmd/* | internal/* | proto/*) go=true; stores=true; web=true; hub=true ;;
    # The interface's Go: the handler that serves it (tested with and
    # without the build embedded) and its development server (a tagged test,
    # and the API the browser checks run against).
    web/*.go | web/devserver/*) go=true; web=true; hub=true ;;
    # The interface: the hub embeds its build.
    web/*) web=true; hub=true ;;
    # Documentation alone: its links are checked by check-contract.
    docs/* | *.md) ;;
    *) all=true ;;
  esac
done
if [ "$any" = false ] || [ "$all" = true ]; then
  go=true
  stores=true
  web=true
  hub=true
fi
if [ "$any" = false ]; then
  go_pr=true
  stores_pr=true
  release_pr=true
fi
echo "go=$go"
echo "stores=$stores"
echo "web=$web"
echo "hub=$hub"
echo "go_pr=$go_pr"
echo "stores_pr=$stores_pr"
echo "release_pr=$release_pr"
