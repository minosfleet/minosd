# 0201. The import proposes settings, each placed once

Date: 2026-12-20

## Context

A config import now carries each machine's settings and their contract
(ADR 0198). The hub has to turn them into the intent's parts: a common
text and layers for a role or a machine. The whole form's import already
places a configuration's values this way.

## Decision

- The hub places each setting once, with the whole form's placement:
  every machine alike goes to the common part, a role alike to its
  layer, otherwise to the machine's own layer. A list is one value. A
  value tagged `!replace` is one value, and a tag travels with its
  value: two machines are alike only with the same value and the same
  tag. A document removed whole is one value at the document.
- Settings are proposed only when every machine has them and they name
  one contract. Otherwise the proposal gives no parts and says which:
  the machines without settings with their reason, or the contracts
  named.
- A proposal is checked before it is given. For every machine, the
  parts that reach it, narrower over broader, give back exactly its
  settings, compared parsed, tags included.

## Consequences

- The proposal's contract is the machines' contract; nothing is
  guessed when they differ.
- The API's proposal stays the whole form's until the API carries the
  contract and a save in the one model: a save of settings in the whole
  form would apply a difference as a whole configuration.
