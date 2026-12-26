#!/bin/sh
# ci-free-disk.sh: makes room on a hosted runner. Its image comes about 85 %
# full (seen 2026-12-26: 12 GB free of 72), much of it toolchains no job of
# this repository uses. The paths are literal, and nothing a job installs is
# there (Go and Node are under /opt/hostedtoolcache). It takes about two
# minutes, so only a job that needs the room calls it.
set -eu
# Never on anybody's own machine: these are real toolchains there.
if [ "${GITHUB_ACTIONS:-}" != true ] || [ "${RUNNER_ENVIRONMENT:-}" != github-hosted ]; then
	echo "ci-free-disk: refused: not a GitHub-hosted runner; nothing was removed" >&2
	exit 1
fi
df -h /
sudo rm -rf /usr/local/lib/android /usr/share/dotnet /usr/local/.ghcup /usr/share/swift
df -h /
