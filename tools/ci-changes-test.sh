#!/bin/sh
# The table test of tools/ci-changes.sh (make ci-changes-test): one case
# for each row of its table, unknown paths and an empty list run
# everything, a rename lists the path it left, every package the
# development server is built from is sent to the web group, and so is every
# file outside web/ that a check of the interface reads, and every
# Markdown file that a Go file of the repository names
# (os.ReadFile("../../docs/hub.md")) is sent to the Go group.
set -eu
cd "$(dirname "$0")/.."
root=$(pwd)
fail=0
want() {
  desc=$1
  expect=$2
  shift 2
  got=$(printf '%s\n' "$@" | tools/ci-changes.sh | grep -v _pr= | tr '\n' ' ' | sed 's/ $//')
  if [ "$got" = "$expect" ]; then
    echo "  ok   $desc"
  else
    echo "  FAIL $desc: got '$got', want '$expect'"
    fail=1
  fi
}
# want_pr is the same for what a pull request's own run repeats of the
# queue's entry.
want_pr() {
  desc=$1
  expect=$2
  shift 2
  got=$(printf '%s\n' "$@" | tools/ci-changes.sh | grep _pr= | tr '\n' ' ' | sed 's/ $//')
  if [ "$got" = "$expect" ]; then
    echo "  ok   on the pull request: $desc"
  else
    echo "  FAIL on the pull request: $desc: got '$got', want '$expect'"
    fail=1
  fi
}
ALL='go=true stores=true web=true hub=true'
GO='go=true stores=true web=true hub=true'
AGENT='go=true stores=true web=false hub=true'
GO_ONLY='go=true stores=false web=false hub=false'
WEB='go=false stores=false web=true hub=true'
WEB_GO='go=true stores=false web=true hub=true'
NONE='go=false stores=false web=false hub=false'

# What every group is built from.
want "the Makefile" "$ALL" Makefile
want "the protocol model's make file" "$ALL" docs/design/link-protocol.mk
want "a workflow" "$ALL" .github/workflows/ci.yml
want "Dependabot's settings" "$ALL" .github/dependabot.yml
want "the Go module" "$ALL" go.mod
want "the Go sums" "$ALL" go.sum
want "the API contract" "$ALL" api/main.tsp
want "the API's README (its own row first)" "$ALL" api/README.md
want "the tools" "$ALL" tools/ci-changes.sh
# Documents that Go tests read.
want "the attach inventory's document" "$GO_ONLY" docs/attach.md
want "the hub's headers document" "$GO_ONLY" docs/hub.md
# Go code.
want "the hub's code" "$GO" internal/hub/hub.go
want "a command" "$GO" cmd/minosctl/main.go
want "the agent, which the development server does not hold" "$AGENT" internal/agent/apply/build.go
want "the agent's lists, which it holds" "$GO" internal/agent/allowlist/list.go
want "the agent's file a test of the interface reads" "$GO" internal/agent/apply/events.go
want "the agent and the interface" "$ALL" internal/agent/apply/build.go web/src/main.tsx
want "a schema README beside Go code" "$GO" internal/intent/validate/schemas/README.md
want "the protocol" "$GO" proto/minosd/link/v1alpha1/link.proto
want "a new protocol file" "$GO" proto/x.proto
want "the search the development server answers with" "$GO" internal/api/search/x.go
# The interface.
want "the interface's handler" "$WEB_GO" web/handler.go
want "the development server" "$WEB_GO" web/devserver/main.go
want "a screen" "$WEB" web/src/screens/Clusters.tsx
want "the interface's lock file" "$WEB" web/package-lock.json
want "the interface's README" "$WEB" web/README.md
# Documentation alone.
want "the README" "$NONE" README.md
want "a document" "$NONE" docs/install.md
want "an ADR" "$NONE" docs/adr/0008-web-interface.md
want "the ADR on attach's objects" "$NONE" docs/adr/0026-attach-with-the-owners-tools.md
want "a document's image" "$NONE" docs/brand/logo.svg
want "docs alone, several" "$NONE" README.md docs/faq.md docs/limits.md
# Mixed lists: each path adds what it needs.
want "web and docs" "$WEB" web/src/main.tsx docs/faq.md
want "Go and web" "$ALL" internal/hub/hub.go web/src/main.tsx
want "docs and an unknown path" "$ALL" docs/faq.md LICENSE
# Unknown paths and no list.
want "the licence (unknown)" "$ALL" LICENSE
want "the chart (unknown)" "$ALL" deploy/helm/minosd/values.yaml
want "the build scripts (unknown)" "$ALL" build/interface-check.sh
want "a new top-level file (unknown)" "$ALL" .gitignore
want "no paths at all" "$ALL"
# The stores and the release on the pull request's own run.
want_pr "the hub's code runs neither" 'go_pr=false stores_pr=false release_pr=false' internal/hub/hub.go api/main.tsp web/src/main.tsx
want_pr "the store" 'go_pr=false stores_pr=true release_pr=false' internal/store/store.go docs/faq.md
want_pr "sign-in" 'go_pr=false stores_pr=true release_pr=false' internal/auth/idp.go
want_pr "the release's files" 'go_pr=false stores_pr=false release_pr=true' build/release/goreleaser.yaml
want_pr "a command" 'go_pr=false stores_pr=false release_pr=true' cmd/minosctl/main.go
want_pr "the Makefile, how both run" 'go_pr=false stores_pr=true release_pr=true' internal/hub/hub.go Makefile
want_pr "a workflow" 'go_pr=false stores_pr=true release_pr=true' .github/workflows/ci.yml
want_pr "the Go module" 'go_pr=true stores_pr=true release_pr=true' go.mod
want_pr "the Go sums with a package" 'go_pr=true stores_pr=true release_pr=true' internal/hub/hub.go go.sum
want_pr "no paths at all" 'go_pr=true stores_pr=true release_pr=true'

# The list as the workflow makes it: moving a Go file into docs/ must still
# run the Go group for the place it left.
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
(
  cd "$repo"
  git init -q
  git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m base
  mkdir -p internal/x docs
  printf 'package x\n\n// A long enough body for git to see a rename.\nconst Text = "one two three four five six seven eight nine ten"\n' >internal/x/x.go
  git add -A
  git -c user.name=t -c user.email=t@example.invalid commit -q -m one
  git mv internal/x/x.go docs/x.md
  git -c user.name=t -c user.email=t@example.invalid commit -q -m two
  git diff --name-only --no-renames HEAD~1...HEAD
) >"$repo.list"
got=$(tools/ci-changes.sh <"$repo.list" | grep -v _pr= | tr '\n' ' ' | sed 's/ $//')
rm -f "$repo.list"
if [ "$got" = "$GO" ]; then
  echo "  ok   a Go file moved into docs/ runs the Go group"
else
  echo "  FAIL a Go file moved into docs/ runs the Go group: got '$got', want '$GO'"
  fail=1
fi

# Every package the development server is built from must reach the web
# group: the browser checks of check-web run against it. Without a go
# command (a bare shell) this part cannot run and fails.
module=$(go list -m) || { echo "  FAIL go list -m"; exit 1; }
deps=$(go list -tags devserver -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./web/devserver) ||
  { echo "  FAIL go list -deps ./web/devserver"; exit 1; }
own=0
for pkg in $deps; do
  case "$pkg" in "$module"/*) ;; *) continue ;; esac
  dir=${pkg#"$module"/}
  own=$((own + 1))
  case "$(printf '%s\n' "$dir/x.go" | tools/ci-changes.sh)" in
    *web=true*) ;;
    *) echo "  FAIL the development server is built from $dir, which does not run the web group"; fail=1 ;;
  esac
done
if [ "$own" -eq 0 ]; then
  echo "  FAIL go list names no package of $module under ./web/devserver"
  fail=1
else
  echo "  ok   the $own packages the development server is built from run the web group"
fi

# Every file outside web/ that a check of the interface names, as a path
# from its own directory, must reach the web group.
read=0
for pair in $(git grep -o '"\(\.\./\)\{1,\}\(internal\|cmd\|proto\)/[^"]*"' -- 'web/*.ts' 'web/*.tsx' 'web/*.mjs' | tr -d '"'); do
  webfile=${pair%%:*}
  lit=${pair#*:}
  dir=$(dirname "$webfile")
  [ -e "$dir/$lit" ] || { echo "  FAIL $webfile names $lit, which is not there"; fail=1; continue; }
  abs=$(cd "$(dirname "$dir/$lit")" && pwd)/$(basename "$lit")
  path=${abs#"$root"/}
  read=$((read + 1))
  case "$(printf '%s\n' "$path" | tools/ci-changes.sh)" in
    *web=true*) ;;
    *) echo "  FAIL $webfile reads $path, which does not run the web group"; fail=1 ;;
  esac
done
if [ "$read" -eq 0 ]; then
  echo "  FAIL no check of the interface names a Go file: the search above finds nothing"
  fail=1
else
  echo "  ok   the $read files the interface's checks read run the web group"
fi

# Every Markdown file a Go file names, as a path from its own directory
# (how a test reads one), must reach the Go group: a document a test reads
# is not documentation alone. tools/doclinks and tools/docwords are
# excluded, and so are the two docs_test.go files: they are the tests behind
# make docs-links, make docs-words and make docs-tests, which run on every
# change.
named=0
for gofile in $(git ls-files '*.go'); do
  case "$gofile" in tools/doclinks/* | tools/docwords/* | cmd/minosctl/docs_test.go | internal/hub/docs_test.go) continue ;; esac
  dir=$(dirname "$gofile")
  for lit in $(grep -o '"[^" ]*\.md"' "$gofile" | tr -d '"'); do
    [ -f "$dir/$lit" ] || continue
    abs=$(cd "$(dirname "$dir/$lit")" && pwd)/$(basename "$lit")
    path=${abs#"$root"/}
    named=$((named + 1))
    case "$(printf '%s\n' "$path" | tools/ci-changes.sh)" in
      *go=true*) ;;
      *) echo "  FAIL $gofile reads $path, which does not run the Go group"; fail=1 ;;
    esac
  done
done
if [ "$named" -eq 0 ]; then
  echo "  FAIL no Go file names a Markdown file: the search above finds nothing"
  fail=1
else
  echo "  ok   the $named Markdown files Go files name run the Go group"
fi

if [ "$fail" -ne 0 ]; then
  echo "ci-changes-test: failed"
  exit 1
fi
echo "ci-changes-test: every case passed"
