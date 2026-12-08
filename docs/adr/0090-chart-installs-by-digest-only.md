# 0090. The chart installs images only by digest, and says what it installed

Date: 2026-12-01

## Context

[0089](0089-published-images-and-chart.md) made a release's chart name its
images by digest, but the tree's chart still rendered with an empty digest
and ran the hub by a movable tag. Nothing told an operator which image ran
or what real use still needed. `helm upgrade --reuse-values` keeps the old
chart's defaults, so a new chart would run old images silently.

## Decision

- The chart refuses to render, naming the value and the fix, when
  `image.digest` is not `sha256:` and 64 hex digits, or an agent image
  override lacks `@sha256:`. The schema and the templates both refuse, so
  `--skip-schema-validation` does not pass.
- `image.allowTagOnly: true` is the one escape, for local development: only
  in the tree's chart (`0.0.0-dev`), with a warning; a release's chart
  refuses it, also when carried over by `--reuse-values`.
- `NOTES.txt` names the version and digest, how to see the hub ready, reach
  the console, verify the release, and each setting real use still needs,
  and tells to upgrade with `--reset-then-reuse-values`.
- `Chart.yaml` carries Artifact Hub's licence, links and `prerelease`.
- The chart's checks render each case with `helm template` and assert in
  shell (`build/chart/render-test.sh`). helm-unittest was not taken: one
  active maintainer, where our rule asks for more.

## Consequences

- Installing the tree's chart needs a digest or the escape.
- `--reuse-values` from one release to the next still runs the old images;
  the notes and README say so.
