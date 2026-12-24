# 0249. The console speaks in short, usual words

Date: 2026-12-24

## Context

The console had words of its own (intent, layer, lead, goodbye, silent, taken,
passed over) and sentences that explained the mechanism. A person who knows
Kubernetes and Talos had to learn them. A test of one release's screens and a
comparison with the texts of comparable consoles and of four published style
guides found that none uses such words, and that labels there are one to three
words and hints one sentence.

## Decision

- One word for one thing, taken from Kubernetes and Talos, or from what
  comparable consoles say: configuration, patch, configuration file, managed by
  Git, attached, detached, offline, out of sync, version N not applied.
- A state is one to three words. A hint is one sentence that says what to do.
  A mechanism is explained in the documentation, not on the screen.
- A danger keeps its reason: a confirmation says what is lost, in one sentence.
- The names in the API stay (`intent`, `layers`, `lead`): a rename there would
  break its clients and gives a reader of the console nothing.
- A test reads every text of the console through the TypeScript parser and
  refuses the words that were dropped. Word caps of the screens stay.

## Consequences

- The names of the API and of the console differ; the documentation says once
  that the configuration is `intent` in the API.
- Reasons the hub writes are reworded by the console only where they carry a
  machine-readable code. The others keep their older wording for now.
