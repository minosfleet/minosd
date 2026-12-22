# 0077. A text is validated per Talos line on request: Talos's own checks on generated configurations, the line's schema for what it no longer describes

Date: 2026-11-27

## Context

An owner writes the intent's text, or a layer's, by hand. Until the agent
compares it on the machines nothing says that a field is misspelled, a value
refused, or that Talos 1.14 moved a field. Talos's decoder refuses unknown
fields and its `Validate` checks values without a node; its per-line JSON
schema omits deprecated fields Talos still takes.

## Decision

- `POST /clusters/{clusterId}/intent/validation` takes a text, optionally
  its layer target and Talos lines, and answers per line a list of problems:
  document, path, line of the text, severity (`error`, `warning`), kind
  (`unknownField`, `unknownDocument`, `invalidValue`, `conflict`,
  `deprecated`, `moved`; open), Talos's message and a hint. Readers are the intent's; a text a save would refuse gets the same
  422.
- Per line the text is patched with Talos's patcher onto configurations the
  hub generates (a control plane and a worker; on 1.14 also one upgraded
  from 1.13), loaded with the strict decoder and validated. What fails on
  every one is an error, on some a warning naming which.
- Each document is also checked against the line's schema, embedded in the
  hub and read with `santhosh-tekuri/jsonschema` v6: a field the schema
  lacks is an error when the decoder refuses it, otherwise a warning.
- Advice, not a gate: a save refuses nothing more. The agent's comparison
  stays the last word. Nothing is kept; the generated configurations use
  secrets drawn for them alone.
- At most 256 KiB, 10 s, four at once per hub process.

## Consequences

- Problems from a machine's own configuration are not seen here; the
  agent's comparison sees them.
- A text written for 1.13 shows deprecation warnings on 1.14.
Later: 2026-12-22: the check is told the form of the intent a text goes to
(`form`) and refuses what a save of that form refuses. Of settings it takes
what they remove from the configurations tried, then sets their values. An
empty list or a null in patches gets the warning `noEffect`: Talos merges
it, so it removes nothing.
