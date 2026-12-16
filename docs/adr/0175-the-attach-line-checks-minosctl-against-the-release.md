# 0175. The attach line checks minosctl against sums of the release

Date: 2026-12-16

## Context

The attach line is to start from one command a person pastes: it must
fetch the `minosctl` of the hub's release from the hub (0174), check it
before it runs, and need nothing but `sh`, `curl`, `tar` and a SHA-256
tool, on a laptop or a bastion. A hub can be taken over; the line must
not run what such a hub serves.

## Decision

- Each release publishes `attach.sh`, a POSIX script that holds the
  release's version and the SHA-256 of its three `minosctl` archives.
  The release workflow writes it from the list the hub's image carries,
  lists it in `checksums.txt` (so the signature and the attestation
  cover it), and fails unless it holds the sums of the archives it
  publishes.
- The line is `sh -c "$(curl -fsSL <release>/attach.sh)" attach LINK
  [--pin sha256//...]`. The script fetches the archive of its own version
  from the hub the link names, with the pin when given, refuses one whose
  sum differs, keeps `minosctl` in `~/.cache/minosd/<version>/` (0700)
  and runs `minosctl attach --wizard` with the link in its environment
  (`MINOSD_ATTACH_LINK`), not on its command line. The script itself takes
  the link as an argument or from that variable.
- A hub of another version answers 404, and the script says to copy the
  line from that hub's own panel. It reads no hub version.
- The body is one function called on its last line: a cut download runs
  nothing.
- The hub serves its own copy at `/attach.sh`, written for the archives
  it carries. That copy says it compares with the hub's list only and
  asks before it fetches.

## Consequences

- When the line fetches the script from the project's release address
  (`github.com/minosfleet/minosd/releases/...`, which the line shows), a
  bad `minosctl` needs both the hub and the project's release; a hub
  alone can only make the line fail. A line that names another address,
  or the hub's own copy, is as trusted as that address.
- No cosign or gh on the person's machine. The script is as trusted as
  the GitHub release it comes from.
- Windows and Intel Macs are refused: no `minosctl` is built for them.
