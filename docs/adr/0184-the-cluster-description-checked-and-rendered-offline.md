# 0184. The cluster description, checked and rendered offline

Date: 2026-12-18

## Context

Owners keep their clusters' configuration in Git or files, and the hub
will take a description of a cluster: its versions, its machines by a
stable key, and layers of Talos documents. The format comes first, with
tools that need no hub, so that a description can be checked in CI and
turned into plain Talos configurations at any time.

## Decision

- The format is `minosd.io/v1alpha1`, `kind: Cluster`: a name, the
  endpoint, the versions and the contract, a reference to the secrets
  bundle, the base (`generated` or `imported`), machines matched by one
  key, layers for all, a role, a group or a machine, and variables.
  Unknown fields are refused; fields that nothing acts on yet are not
  in it.
- A layer is plain Talos YAML. It is refused where the hub refuses a
  secret, and validated by Talos for the contract's line. It is never
  re-modelled.
- A machine's configuration is its base, then the layers that reach it
  by rank (all, role, group, machine; within a rank the file's order),
  each applied once with Talos's patcher. `replace` deletes paths before
  its layer, with Talos's own `$patch: delete`. The result must pass
  Talos's validation and is written with its SHA-256, in a directory and
  files only the owner reads.
- An imported base must be of the machine's role and the cluster's
  name, and its endpoint when given. The Talos version is checked,
  not rendered: the generated base names no installer image.
- `minosctl describe validate` and `render` run on the owner's machine
  only. The secrets bundle is read there and sent nowhere; a sops bundle
  is given with `sops exec-file`. `render --patches` writes the patches
  that give the same configuration with `talosctl`.

## Consequences

- A description can be checked in CI and rendered without a hub, and
  left at any time with plain Talos files.
- The hub's resources for descriptions, the rollout, image schematics,
  label-selected groups and the downgrade guard follow, each as its own
  change.
- A JSON Schema of the format waits for a generator that passes the
  dependency rules.

Later: built: [0186](0186-describe-plan-refuses-an-older-version.md), [0188](0188-the-hub-keeps-a-description-as-written.md). Layers are validated for `versions.talos`: [0252](0252-a-removal-counts-where-the-setting-is.md).
