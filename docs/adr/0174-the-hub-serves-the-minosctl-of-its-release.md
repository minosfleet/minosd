# 0174. The hub serves the minosctl of its own release

Date: 2026-12-16

## Context

Attaching a cluster starts with `minosctl`, which is in no package
manager: a person finds the release, picks the archive of the hub's
version and verifies it before the first command. The attach line is to
fetch the right `minosctl` itself, also on a bastion that cannot reach
GitHub, and check it against sums written in a script of the release.

## Decision

- The hub's image carries the three `minosctl` archives of its release
  and their lines of the release's `checksums.txt`, in ko's data
  directory (`/var/run/ko/clients`). The release workflow builds them
  with goreleaser before the image and, after building the release,
  fails when they differ from the archives it publishes.
- The hub serves `GET /clients/checksums.txt` and
  `GET /clients/minosctl_<version>_<os>_<arch>.tar.gz`, outside the API
  and its credentials, like an attach link. Only its own version, only
  exact names, nothing listed, never a redirect, with a limit per source
  address.
- `clients-dir` names the directory; empty is the image's own when the
  hub runs from it; `none` serves nothing. At the start the hub reads
  every archive of its version that the list names and refuses to start
  when one is missing or differs; it serves each from the file it read,
  held open, not another put in its place. A directory that was named must exist; one whose list names
  no archive of the hub's version leaves `/clients/` off with a warning.

## Consequences

- The image grows by the three archives, about 59 MB.
- `/clients/checksums.txt` tells anyone who can reach the hub its
  version; `none` hides it, and the attach line then cannot fetch from
  that hub.
- Images built without `IMAGE_CLIENTS` carry no archives; a check holds
  each build to what it was given.
