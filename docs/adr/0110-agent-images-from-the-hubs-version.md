# 0110. The hub's agent images follow the hub's version: the tag is the hub's, the digest is resolved and its signature checked by the hub; the settings override

Date: 2026-12-06

Status: accepted. Amends [ADR-0089](0089-published-images-and-chart.md)
and [ADR-0096](0096-agent-update.md).

## Context

The agent images a hub hands to clusters (the observe image of attach
links, the manage image of the manage switch and of agent updates) were
settings: `agent-image` and `agent-manage-image`. The chart of a release
wrote its own release's images into its values. A hub upgraded by
replacing its binary, or a chart upgraded with `--reuse-values`, kept the
earlier release's images and went on handing them out, saying nothing:
an owner who updated an agent from the console got the old one.

Comparable projects that hand their own component to other places name
it by their own version: Rancher's server names its agent image by its
own version; Linkerd, Istio, Talos and Flux do the same for their
components. None found links a component's digest into its binary at
build time: the images are built after the binaries, and a build cannot
take another build's digest. A tag alone is not enough here: attach and
agent updates need a digest, and a registry could move a tag.

## Decision

- **The tag is the hub's version.** A hub of a release version vX knows,
  built in, the names `minosd-agent` and `minosd-agent-manage` under
  `ghcr.io/minosfleet`, or under a mirror named by the new setting
  `agent-registry`.
- **The digest is resolved, and its signature checked, by the hub.** At
  its start, in the background, the hub resolves `<name>:vX` to a digest
  (an anonymous HEAD), reads the digest's cosign signature (OCI
  referrers, or the `sha256-<hex>` tag; `agent-manage-image-bundle-file`
  stands in for the manage image's), and checks it with the agent's own
  check (`internal/agent/signature`, the same built-in Sigstore root):
  this repository's release workflow at the tag vX, exactly that digest,
  the image's own signed name, and the signed version vX. Only then is
  `<registry>/<name>:vX@<digest>` handed out. Until an image passes the hub
  has no image of that kind: it makes no attach link, offers no agent
  update (an update already asked waits rather than failing), says why,
  and tries again after 10 s, doubling up to 5 minutes.
- **The settings override.** `agent-image` and `agent-manage-image` are
  handed out as set, for registries the hub cannot read and images of the
  owner's own. The hub reads their signatures too: an override signed by
  this project's release as the other agent image is not handed out (an
  observe cluster would otherwise run the manage agent's code); an
  override whose signed version is older than the hub is handed out and
  warned about in the log and on the console's Agent card, through a new
  read-only field `olderSettings` of `GET /api/v1alpha1/agent-images`,
  naming the setting to clear. `agent-registry` is refused beside both
  overrides.
- **The chart of a release names no agent image.** Its values are empty by
  default, which means "the hub's own"; the release no longer writes them,
  and checks that the packaged chart names none. The chart gains
  `hub.agentRegistry`.
- **A build of no release version** (from the tree; a release version is
  `vX.Y.Z` or `vX.Y.Z-alpha.N`, `-beta.N`, `-rc.N`, and `git describe`
  forms are not) has no images of its own and asks no registry, as before: both are given as settings.

## Consequences

- A new hub brings its own agents: upgrading the hub alone, by binary or
  by chart, makes it hand out the images of its own release, which it has
  checked as an agent would.
- A hub of a release needs its registry or a mirror at its start (HTTPS to
  `ghcr.io` by default); without it, it has no images until it reaches
  one, and an owner without a way out sets both overrides. This is stated
  in the limits.
- The hub links sigstore-go (it already linked go-containerregistry); the
  agent's observe build still does not.
- A mirror must carry the signatures with the images (as `cosign copy`
  does), or the manage image's bundle as a file; the observe image under a
  mirror without its signature has no default.
- The trusted root is the one built into the hub; a signature made with a
  key Sigstore adds later fails closed until a newer hub.
