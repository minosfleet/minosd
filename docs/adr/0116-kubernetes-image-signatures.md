# 0116. The agent checks the signatures of the Kubernetes images an upgrade sets, before any machine changes; an image it cannot check is refused

Date: 2026-12-07

## Context

In the manage mode the hub chooses the code that runs in the cluster. The
agent checks signatures of updates and installers itself, but a Kubernetes
request's images were named by tag in any repository and not checked. The
Kubernetes project signs `registry.k8s.io` control-plane and kube-proxy
images in cosign's older `.sig` form. Sidero Labs signs
`ghcr.io/siderolabs/kubelet` with Sigstore bundles under the referrers tag.

## Decision

- Before any machine changes, the manage agent checks every distinct image
  the plan names, the kube-proxy image the sync may roll out
  included. A change applies only an image that passed.
- Each image must be of its field's upstream repository
  (`registry.k8s.io/kube-apiserver`, `-controller-manager`, `-scheduler`,
  `kube-proxy`, `ghcr.io/siderolabs/kubelet`), resolved to a digest there,
  and its signature checked offline against the agent's built-in Sigstore
  root, the identity exactly.
- No override: another repository, a missing tag or signature, an invalid
  one or another identity's refuse the whole request. A registry is retried
  for up to a minute (`imageRegistryUnreachable`). An override in the
  request was rejected: a compromised hub could send it.
- Every read is anonymous and bounded (128 KiB per answer). Nothing of a
  signature reaches the hub; the log names the field, machine and word.

## Consequences

- A request names only the five upstream repositories, each tag resolving to
  a digest the project signed. What a machine pulls is still governed by the
  tag, its registry mirrors (which an apply can change) and Talos's
  `ImageVerificationConfig`.
- Private repositories and mirror paths are upgraded with `talosctl`.
- A signature binds a digest, not a version: an older signed image under the
  new tag passes. Pinning `tag@digest` is later work.
- A takeover checks again; an unreachable registry then ends a half-done
  rollout `machineFailed`.
