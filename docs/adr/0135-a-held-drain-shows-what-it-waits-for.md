# 0135. A held drain shows what it waits for

Date: 2026-12-12

## Context

A disruption budget can hold a drain for up to the request's drain
timeout before the upgrade pauses on it. During that wait the page said
only that the machine was draining, or that a budget held it: not which
pod, which budget, or when the pause would come. Inside the drain the
agent named the pods only at the pause. The pause's hint said "a second
replica" also where no replica count could help.

## Decision

- While the agent waits for holds, before the cordon or inside the
  drain, it says the held pods on the machine's step, as the pause names
  them (names and the budget's counts), with `heldUntil`: when it stops
  waiting, by its clock. The drain reads the budgets once per change of
  the pods they refuse.
- `heldUntil` is said only where the wait can end in a pause. It is not
  said when the request does not pause on held drains, or when a machine
  of the request keeps a cordon that is not the request's; it is
  withdrawn if that happens during the wait. The hub shows it only on a
  running request.
- The page shows the wait under the machine's row, as the pause does,
  without boxes. The hint follows the budget's counts: a budget that
  never lets the pod go, one short of healthy pods, two budgets over one
  pod.

## Consequences

- An agent of an earlier release sends no `heldUntil`; the page then
  shows what it showed before.
- The counts shown are those read when the set of refused pods last
  changed.
- "In 7 min" is the browser's clock against the agent's time.
- The held pause's word budget is 133 words, for the hint.
