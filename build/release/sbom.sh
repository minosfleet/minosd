#!/usr/bin/env bash
# The SPDX SBOM of one release archive; goreleaser runs it for each archive
# (see goreleaser.yaml).
#
#   build/release/sbom.sh <syft> <archive> <document> <commit date>
#
# syft writes two fields that differ on every run: a random document
# namespace and the time of the run. Both are replaced, so that the SBOM
# depends on the archive and the commit only: the namespace names the
# archive and its sha256, and the creation time is the commit's.
set -euo pipefail

syft=${1:?usage: $0 <syft> <archive> <document> <commit date>}
archive=${2:?}
document=${3:?}
created=${4:?}

fail() { echo "sbom: $*" >&2; exit 1; }

[[ $created =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
  fail "commit date '$created' is not an RFC 3339 time in UTC"
name=$(basename "$archive")
[[ $name =~ ^[A-Za-z0-9._-]+$ ]] || fail "archive name '$name' has characters this script does not pass"

if command -v sha256sum >/dev/null 2>&1; then
  digest=$(sha256sum "$archive" | cut -d' ' -f1)
else
  digest=$(shasum -a 256 "$archive" | cut -d' ' -f1)
fi
namespace="https://github.com/minosfleet/minosd/spdx/$name-$digest"

raw="$document.syft"
"$syft" scan "$archive" --quiet --output "spdx-json=$raw"

# Each field must be there exactly once, so that nothing else is replaced.
for field in documentNamespace created; do
  n=$(grep -o "\"$field\": *\"[^\"]*\"" "$raw" | wc -l | tr -d ' ')
  [ "$n" = 1 ] || fail "$raw has $n $field fields, expected one"
done
sed -E -e "s#\"documentNamespace\": *\"[^\"]*\"#\"documentNamespace\":\"$namespace\"#" \
  -e "s#\"created\": *\"[^\"]*\"#\"created\":\"$created\"#" "$raw" >"$document"
rm -f "$raw"
