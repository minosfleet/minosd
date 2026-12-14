# 0155. Config imports: the whole configuration, read on an operator's request

Date: 2026-12-14

## Context

The intent was a set of patches over each machine's configuration: an
owner who wanted minosd to hold the whole configuration had to write it
by hand, and could not remove a line by deleting it. The agent sent only
field paths, keyed digests and an allow-list of values.

## Decision

- A config import is a resource of the cluster with a state (`pending`,
  `reading`, `ready`, `failed`, `expired`), made by an operator for every
  machine or for chosen ones. The agent, in either mode, asks for one
  once a period and reads only machines of its own snapshot.
- The agent reads each machine's configuration and sends it in the
  whole form, after Talos's own `RedactSecrets` with a fresh marker:
  every field Talos redacts and every field of the cluster's identity is
  written `!kept`, and the image fields upgrades own are left out and
  listed. A marker anywhere else refuses the read; a private key Talos
  does not redact refuses that machine (`privateKey`); the result is
  checked as the hub checks a saved whole text.
- The owner forbids imports with `--config-import=forbidden` on the
  agent's Deployment; a switch of the mode keeps it. The Attachment says
  what the agent said.
- The hub keeps a ready read for at most an hour, serves it only to
  operators and admins, and proposes the intent from it: values every
  machine shares go to the text, those of a role to its layer, the rest
  to machines' layers. A saved proposal is an intent of the form `whole`.
- Until the agent renders and applies the whole form, the hub sends a
  whole intent to no agent and refuses its apply.

## Consequences

- The owner's free text (files, manifests, arguments) leaves the cluster
  on an operator's import as written, kept as intent text for operators.
  Values Talos redacts and the identity never leave.
- An agent whose machinery is older than the cluster's refuses a read
  whose redaction it does not know.
- An older agent says nothing: its imports fail `agentTooOld`.
