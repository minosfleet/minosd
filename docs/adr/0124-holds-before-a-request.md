# 0124. Disruption budgets are reported before a request; one resume picks for every held machine; a held pause says since when

Date: 2026-12-09

Status: accepted. Amends [ADR-0123](0123-held-drain-pause-and-picked-pods.md).

## Context

After ADR-0123 a held drain was found only when the request reached the
machine. Several workers of a batch can be held at once, and the hub took
picks only for the machine the pause named. A held pause has no bound, and
nothing said it was waiting.

## Decision

- The manage agent reads every PodDisruptionBudget with each observation
  pass and sends one object per held pod (pod, budget and controller
  names, counts; never a pod's spec), only when its session and its Hello
  both say so; otherwise it reads none. It lists, in pages, only pods of
  namespaces where a budget could hold. Machines past 256, pods past
  20,000, or a held node the pass names no machine of are said as a
  problem, which is not the cluster's health.
- The hub keeps them beside the components and answers them in the
  upgrade targets as the check `budgets`: `pass`, `warn` with the held
  pods, or `unknown` when not reported, unreadable, or sent by an earlier
  session. It is advice: the agent still checks before each cordon.
- A resume may pick held pods of any machine the request is paused on;
  each pick keeps its machine.
- A paused request held by a budget says `pausedAt`, and the bell rings
  once per such pause (`upgradeHeld`); a pause a person asked for does
  not.
- A held pause still has no time bound: a timeout would end it with a
  person's decision unmade.

## Consequences

- Names of held pods, budgets and controllers leave the cluster in clear
  with every report of the manage mode.
- The observe agent sends none.
- A report is up to one period old; the run's own check decides.
