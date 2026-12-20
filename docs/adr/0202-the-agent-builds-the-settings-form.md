# 0202. The agent builds an intent of the settings form

Date: 2026-12-20

## Context

ADR 0197 makes a machine's configuration Talos's generated base with the
owner's settings patched in. Stored intents are patches over the live
configuration or the whole form. Read as differences from the base, a
stored patch would send every value it does not restate back to a Talos
default. The new build needs its own form until stored intents are
converted.

## Decision

- An intent has a third form, `settings`, with its contract. The link
  gives it only to an agent that says it builds it, and the agent refuses
  one without a contract it knows. The patches and whole forms keep their
  builds.
- A machine's settings are the text and the layers that reach it, merged
  narrower over broader by the rule the import's check uses: a narrower
  value replaces a broader one at its path, under it or above it, a list
  whole; maps merge key by key. The text reaches every machine.
- The agent makes the base from the machine's own inputs, the contract
  and the cluster's secrets bundle, read from a control plane. It patches
  the merged settings in and takes the fields upgrades own from the
  machine.
- The result is read as an import reads a machine: Talos's redaction
  first, every secret `!kept`. It is compared and applied on the whole
  form's path, with its checks. Every secret of the result is the
  machine's.
- A `!kept` value the machine does not hold refuses the machine.

## Consequences

- A setting deleted from the text returns to Talos's default: the
  comparison names the machine's value as extra, and an apply removes it.
- Without a readable control plane nothing of this form is compared or
  applied.
- A report of this form has the whole form's shape and does not say
  which paths come from the base; the hub can tell from the parts.
- A `!kept` value the machine lacks is refused with the general "cannot
  be compared" reason until the API has a word of its own.
