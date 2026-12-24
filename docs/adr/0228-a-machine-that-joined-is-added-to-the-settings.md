# 0228. A machine that joined later is added to the settings from its read

Date: 2026-12-22

## Context

An intent of the settings form ([0207](0207-the-settings-form-end-to-end.md))
covers the machines its import read. A machine that joined later was not
managed until the whole cluster was imported again, which replaces the text
and every layer the owner had arranged. The whole form could add one machine.
Other tools leave it to the owner to find what only that machine holds.

## Decision

- `addMachines` of an import's resolution works for settings. The import
  already brings each machine as the agent renders the current version for
  it, Talos's defaults included. What the machine holds otherwise becomes its
  own layer: a value set, a list or a map whole (`!replace`), a value taken
  out (`!remove`), a secret `!kept`. A zero, a false or an empty text over a
  value is `!replace` too: Talos's merge would leave the value there. A
  machine that differs in more than 2000 places is refused.
- So the version made changes nothing on that machine as it was read, no
  other part's text changes, and the version covers it besides the others. The hub holds the
  layer to that before it saves it: set over the rendering, nothing differs.
- The plan shows the layer first. A line the owner then deletes takes the
  shared value, by an Apply.
- `take` (one value of a read) stays with the whole form.

## Consequences

- Not added this way: a machine of an intent with layers by labels or by a
  machine's keys, which an import does not render, and of one whose machines a
  deleted description named by keys. The refusal says what to do.
- A machine changed by hand after its read is compared with what was read:
  the difference is shown, and an Apply asks before it overwrites it.
- An argument the machine holds with an empty value and no part sets is not
  seen by the comparison, so it is not taken into the layer.
- The console says of a machine settings do not cover that it is not in the
  configuration, with its import.

Later (2026-12-22): the layer leaves out images.

Later (2026-12-24): the console reads it and one control plane.
