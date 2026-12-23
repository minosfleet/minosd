# 0237. A description over a generated base takes the settings' tags, and renders as the hub does

Date: 2026-12-23

## Context

A description of `base: generated` is kept as an intent of the settings
form ([0219](0219-a-description-of-base-generated-covers-its-described-machines.md)),
but its layers were checked and rendered as Talos patches. So the tags of
settings (`!replace`, `!remove`, `!kept`) were refused in a layer, and
settings that hold one, as nearly every imported cluster's do, could not
become files. And `describe render` was not what the machine got: Talos
appends a narrower layer's list, settings replace the broader one.

Terraform (`ignore_changes`), Argo CD (`ignoreDifferences`), Flux and
Crossplane say "leave this as it is" in a list apart from the value. Argo CD
could not name an element of a list so until its 3.6, and has open reports of
an ignored field's neighbours not applied. CloudFormation and Ansible say it at the value.
Custom YAML tags are common in kept files (`!Ref`, `!secret`); an editor has
to be told of them, and strict loaders refuse them.

## Decision

- A layer over a generated base is judged as settings, offline and on the
  hub, with the tags the intent's own text has. There is no second way to
  write it, and no list of paths apart from the values.
- `render` merges the layers with the code the agent merges them with, and
  holds the merge to Talos's patcher applying them in turn, as the agent
  does. A merge the agent would refuse is refused offline, and so is a
  removal Talos keeps.
- `--patches` writes what the merged layers remove, what they set, and the
  maps a removal emptied, for `talosctl`.
- `!kept` is taken from the machine's configuration in `--base DIR`; without
  one the render names the paths and writes nothing.
- `replace:` in the file stays for an imported base. Over a generated one a
  render reads it as `!replace`; a hub refuses it and names the tag.

## Consequences

- The same files render otherwise where two layers set one list: as the
  machine is configured.
- The patches of a machine are no longer one file per layer over a generated
  base.
- The files `render` writes hold the kept secrets, beside the cluster's keys.
