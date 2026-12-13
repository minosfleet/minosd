# 0151. The management slider says what the cluster says; a pause is resumed where it is said

Date: 2026-12-13

## Context

The slider of [0070](0070-management-slider.md) read "switching…" as soon
as its panel opened, before any command ran or any setting was written.
On a paused cluster ("on · applying paused") it opened the panel of off,
and the reasons an apply or an upgrade could not start sent people to the
Attachment tab to resume, though the switch beside it there did not.
Three placements of resume were weighed: a button beside each reason, a
link to where the switch is, and text naming the header switch.

## Decision

- The slider's state comes only from the agent's reported mode and the
  hub's `apply`: off, on, or paused. No "switching".
- Paused stands half way. Moving it opens the panel of on, whose one step
  left is Apply on request; on moves towards off; the Attachment tab keeps
  "Switch to observe…" for a paused cluster.
- The switch is the one way to resume. Beside every "Applying is paused"
  and "Requests are paused" reason an operator gets a link, "Resume it on
  the Attachment tab", to that cluster's Attachment page, where the switch
  is; a viewer gets the reason alone. A button in each of those places
  would make one more way to do the same thing for every screen that says
  the reason, against the console's rule of one way for each thing.

## Consequences

- The header never claims a switch the hub cannot see.
- Resuming from a reason takes one click more than a button would.
- A paused cluster is turned off from the Attachment tab, not the header.
