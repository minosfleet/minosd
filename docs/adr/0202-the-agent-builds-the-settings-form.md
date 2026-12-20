# 0202. The agent builds an intent of the settings form

Date: 2026-12-20

## Context

ADR 0197 makes a machine's configuration Talos's generated base with the
owner's settings patched in. Stored intents are patches over the live
configuration or the whole form. Read as differences from the base, a
stored patch would send every value it does not restate back to a Talos
default.

## Decision

- An intent has a third form, `settings`, with its contract. The link
  gives it only to an agent that builds it, and the agent refuses one
  without a contract it knows. The other forms keep their builds.
- A machine's settings are the text and the layers that reach it, merged
  narrower over broader as applying them in turn with talosctl would,
  except that a narrower list replaces the broader one whole where
  talosctl appends. A narrower value replaces a broader one at its path
  and under it; under a broader map replaced whole it is set inside;
  maps merge key by key; a zero value changes nothing. A key under a
  broader scalar or list refuses the intent. The text reaches every
  machine.
- The agent makes the base from the machine's own inputs, the contract
  and the cluster's secrets bundle, read from a control plane. It patches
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
