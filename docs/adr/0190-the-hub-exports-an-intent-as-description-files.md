# 0190. The hub exports an intent as description files

Date: 2026-12-18

## Context

A running cluster with an intent and no description has no file to
start from. Writing one by hand from the intent's layers is slow and
easy to get wrong. Other tools solve the same step with a generated
starting point that the owner reviews: Terraform's generated
configuration, Pulumi's import, Kubernetes' `kubectl get -o yaml`.

## Decision

- A read, `GET /clusters/{id}/description/export`, renders the
  cluster's intent as description files. Nothing is stored.
- The intent's own text becomes a layer `to: all`, a role layer `to:
  role`, and a layer for one machine `to: machine`. A layer by keys is
  exported only when the agent matched it to one machine.
- Every machine the hub sees is listed with its role. It is named and
  matched by its host name, or by its address when the name did not
  leave the cluster in clear or is shared.
- `base: imported`, with the newest released Talos and kubelet
  versions the machines run; without either, 409.
- What the format cannot say is not guessed: the whole form, a labels
  layer, removals, a text the hub now refuses, a layer whose machine
  cannot be named. Each is listed with a reason, and the export says it
  is partial.
- A viewer reads the paths without text, as for the description.
- `minosctl describe pull` writes the export when the hub keeps no
  description, and writes no pull record: the first push is a create,
  with `--replace-intent`.

## Consequences

- Pushed as it is, the export gives every listed machine the layers
  the intent gave it, in the same order, for what was exported. A test
  holds this on both servers.
- `to: all` comes back from a described cluster as its pair of role
  layers: the export renders what the intent holds, not the file it
  came from.
- The console's download of the files reads the same operation.

Later (2026-12-23): an intent of settings is exported as `base:
generated`, over its contract, with the machines it covers and its texts
with their tags ([0237](0237-a-generated-base-takes-the-settings-tags.md)).
It names no endpoint, which a hub does not know: a push needs none.
