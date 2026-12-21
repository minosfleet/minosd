# 0211. The configuration page has three views

Date: 2026-12-21

## Context

The configuration page held, in one column, what is written (the parts and
their texts), where the machines differ (who is reached, each path against
the machines), and, in the editor of the whole form only, what one machine
gets. A person had to learn which panel answered which question, and the
result on a machine was found only while editing.

## Decision

- The page has three views, in this order, each at its own address
  (`?view=settings`, `machine`, `differences`):
  - Settings: the parts and their texts;
  - Machine configuration: what a chosen machine gets ("Result on"); for
    the settings form, only what the settings set, or everything, Talos's
    defaults included, from the newest ready config import;
  - Differences: who each part reaches and each path against the machines.
- Without a view in the address the page opens on Differences when a
  machine differs, and on Settings otherwise.
- The first line, the bands of machines that differ and the version's
  panel with Apply stay above and beside every view.
- The result on a machine is shown there only: the editor no longer
  shows it.
- Machine configuration is offered for the whole and the settings form,
  the forms the hub renders.

## Consequences

- Each question has one place, and a link can open it.
- A test or a link that relied on the one column names its view.

Later: 2026-12-21, in Differences a machine under a path says why it
differs when the comparison knows: changed outside minosd (talosctl, a
person), and since when. The values themselves stay out: reports carry
paths, not the owner's text.
