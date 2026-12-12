# 0130. Attach by link checks the agent image the hub serves

Date: 2026-12-10

Status: accepted.

## Context

With a one-time link the hub chooses the agent's image. `minosctl attach
--link` checked that the served manifest is the one it writes for that
image, so the manifest's shape was its own, but the image itself was the
hub's word. The agent it starts holds `os:admin` of the cluster. A hub
compromised, or misconfigured, before an attach could have a cluster run
an image of its choosing; the second question showed the digest, and a
script answers it with `--yes`. The manage agent's updates already accept
only images this project's release workflow signed (0096).

## Decision

- After the fetch and before any change, minosctl reads the served
  image's signature from the image's own registry, anonymously, and checks
  it with the agent's own rules and built-in Sigstore root: signed by this
  project's release workflow at a release tag, for exactly that digest, as
  the observe agent's image. A release build of minosctl also wants that
  release to be its own version.
- `--trust-agent-image IMAGE@sha256:...`, with a link only, is the owner's
  word for an own build or a mirror: the served image must be exactly it,
  and its signature is not read.
- A refusal changes nothing in the cluster; the link is spent.

## Consequences

- The owner's machine reaches the image's registry over HTTPS at attach,
  anonymously, before the second question; a registry it would read over
  plain HTTP (a private or local address) is refused.
- A hub that serves another image, or another release's, stops attach.
- An air-gapped or mirrored install names its image with
  `--trust-agent-image`.
- Attach without a link is unchanged: the owner gives `--agent-image`.

Later: 2026-12-11, `minosctl manage on|off` checks its image the same way
(0131).

Later: 2026-12-12, `attach --apply` without a link checks `--agent-image`
the same way, as the console's join token dialog now prints the hub's
image into that command (0137).
