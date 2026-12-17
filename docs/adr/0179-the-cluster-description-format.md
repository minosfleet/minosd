# 0179. A cluster description of our own, over Talos's documents

Date: 2026-12-17

## Context

Owners keep a cluster's configuration in Git, in one tool's format or
their own; the hub keeps an intent of its own; nothing ties the two. The
hub will also create clusters, which should be described like attached
ones. Elsewhere: tools that re-model Talos's fields fall behind its
releases; re-patching a live configuration appends lists twice; machines
are known by address; a stale version in a file puts old components back.

## Decision

- A description of a cluster: `apiVersion: minosd.io/v1alpha1`, `kind:
  Cluster`, one file or a directory. It holds:
  - target versions and the config contract;
  - a reference to the owner's secrets bundle, never a secret;
  - machines with a stable match key (UUID, host name, address, MAC,
    serial);
  - groups;
  - layers of Talos documents as written, applied all, role, group,
    machine (narrower wins), with an optional `replace` of a list;
  - the rollout.
- It is rendered from its inputs for every machine, never patched onto
  a live configuration. The same file gives the same result.
- A change of version is an upgrade request. An older version is
  refused unless the file allows it.
- The file is the API's description resources written out. The console,
  minosctl, CI and a future Terraform provider use the same resources.
- One writer per cluster: the hub or an external lead (Git through CI,
  or Terraform). While external leads, only its token sends versions;
  others get 409 with who leads. The lead moves from the hub to Git when
  the first version from Git equals the current one.
- `minosctl` renders plain Talos configurations and patches from a
  description, so an owner can leave and keep using `talosctl`.

## Consequences

- No field list of ours to keep in step with Talos.
- Today's intent becomes the description's layers, under the release
  rules for the API.
- Reporting machine keys changes what leaves a cluster: its own step.
- Built in steps; each adds a `Later:` line here.
