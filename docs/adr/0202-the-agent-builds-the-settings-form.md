# 0202. The agent builds an intent of the settings form

Date: 2026-12-20

## Context

ADR 0197 makes a machine's configuration Talos's generated base with the
owner's settings patched in. Read as differences from the base, a stored
patch over the live configuration would send every value it does not
restate back to a Talos default.

## Decision

- An intent has a third form, `settings`, with its contract. The link
  gives it only to an agent that builds it, and the agent refuses one
  without a contract it knows. The other forms keep their builds.
- A machine's settings are the text and the layers that reach it, merged
  narrower over broader; a narrower list replaces the broader one whole,
  where talosctl appends; a narrower removal leaves the map it empties,
  as Talos does. The agent also applies the parts one after another with
  Talos's patcher and refuses the machine where the two results differ
  elsewhere, naming the paths in the agent's log; the hub's reason word
  comes later. `!replace` or `!remove` says such a value exactly. A
  removal emptying a whole document is refused.
  The text reaches every machine.
- The agent makes the base from the machine's own inputs, the contract
  and the cluster's secrets bundle from a control plane. It patches
  the merged settings in and takes the fields upgrades own from the
  machine.
- The result is read as an import reads a machine: Talos's redaction
  first, every secret `!kept`. It is compared and applied on the whole
  form's path, with its checks. Every secret of the result is the
  machine's.
- A `!kept` value the machine does not hold, in a list element too,
  refuses the machine.

## Consequences

- A setting deleted from the text returns to Talos's default: the
  comparison names the machine's value as extra, and an apply removes it.
- Without a readable control plane nothing is compared or applied.
- Reports have the whole form's shape; the hub tells from the parts
  which paths come from the base.
- A missing `!kept` value is refused as "cannot be compared" until the
  API has a word of its own.

Later: 2026-12-20. ADR 0207 sends both refusals to the hub as invalid
entries with fixed messages, at the settings' paths.
