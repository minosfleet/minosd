# 0090. The chart installs images only by digest, and says what it installed

Date: 2026-12-01

Status: accepted.

## Context

[ADR-0089](0089-published-images-and-chart.md) made the chart of a release
name its three images by digest. The chart in the source tree still
rendered with an empty `image.digest`, and then ran the hub's image by a
tag, which a registry can move to another image. Nothing in the chart
told an operator which image ran, how to check that the hub was ready, or
which settings real use still needed. An upgrade with `helm upgrade
--reuse-values` keeps the old chart's defaults (Helm's `reuseValues`
replaces the new chart's values with the old ones), so a new chart would
run the old images without a word.

## Decision

- The chart refuses to render, with a message that starts with `minosd:`
  and names the value and the fix, when `image.digest` is empty or is not
  `sha256:` and 64 hex digits, and when `hub.agentImage` or
  `hub.agentManageImage` is set without `@sha256:`. The schema refuses the
  same; the templates refuse again, so that `--skip-schema-validation` does
  not pass them.
- `image.allowTagOnly: true` is the one escape: it runs
  `image.repository:image.tag` without a digest, for local development
  only, and the notes print a warning. Only the boolean `true` counts, and
  only in the chart of the source tree (version `0.0.0-dev`); the chart of
  a release refuses it, also when `--reuse-values` carries it over from a
  development install, and the release checks that refusal on the package.
- `NOTES.txt` names the version and the image by digest, the commands that
  show the hub is ready and the digest the node pulled, how to reach the
  console and the API without an Ingress, the sign-in setting (a client
  secret by its Secret's name only), the agent images the hub hands to
  clusters, where to verify a release, and a warning for each setting that
  real use still needs. It tells to upgrade with
  `--reset-then-reuse-values`.
- `Chart.yaml` carries `artifacthub.io/license`, `links` and `prerelease`;
  the release sets `prerelease` from the version (a hyphen is a
  pre-release).
- The chart's checks render each case with `helm template` and assert on
  the output in shell (`build/chart/render-test.sh`), the notes included.
  helm-unittest was considered and not taken. On 2026-12-01 it was MIT,
  with 1,414 stars and releases every few weeks (1.2.1 of 2026-10-03,
  1.3.0 of 2026-11-27), but 21 of its last 40 commits came from one
  maintainer, and the next largest contributor's last commit was of
  2025-08-09: one active maintainer, where our rule for dependencies asks
  for more than one.

## Consequences

- Installing the chart of the tree needs a digest, or the escape and its
  warning; the checks give the tree's chart a digest the way an installer
  must (`build/chart/image-values.yaml`).
- An upgrade with `--reuse-values` from a release to the next still runs
  the old images: the chart cannot tell an old default digest from one the
  operator chose. The notes and the README say to upgrade with
  `--reset-then-reuse-values`.
