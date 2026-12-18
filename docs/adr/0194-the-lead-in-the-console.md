# 0194. The lead in the console and in minosctl

Date: 2026-12-18

## Context

The lead (ADR 0192) and taking the writer's version (ADR 0193) were API
operations only. An owner needs to see who changes a cluster's
configuration, move it to Git without writing requests by hand, and
take it back.

## Decision

- The cluster's Settings tab opens with "Who changes the configuration":
  this hub, Git through a CI, and Terraform (not released), the current
  one marked. Only operators of the cluster see its buttons.
- The move to Git is a panel of four steps: the description files, a CI
  token limited to the description and shown once, the CI's `describe
  plan` and `describe push` lines, then the move and the wait. A
  version that differs is listed with its differences; "Take it" sends
  `takeOffer` with the etag read with them.
- Taking the lead back, or cancelling a pending move, is one
  confirmation that names the token it deletes.
- While Git leads, the description card names the writer and links to
  Settings. Apply stays on request; only the edits are closed.
- Every change of the lead is a `clusterLead` event on the live stream.
- `minosctl lead show|external|take|hub`; `take` needs the etag `show`
  printed.

## Consequences

- An open console follows a move of the lead without a reload.
- A token created in the panel that was closed before the move stays,
  unused, under Access › Tokens.
