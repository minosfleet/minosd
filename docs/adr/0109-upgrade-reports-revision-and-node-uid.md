# 0109. Upgrade reports carry a number, a whole request's refusal word and the UID of the Node the run cordoned; the fence's timer has a generation

Date: 2026-12-06

## Context

Upgrade reports carried no order: a late copy of an older report could move
a stored machine back from `rebooting` to `installed`, and a takeover would
install it again. A refusal decided on no machine lost its word. The run
named a machine's Node by its address, so a Node made again there and
cordoned by someone else could be uncordoned. The fence's `AfterFunc`
callback could run after `Reset` and cut a renewed run.

## Decision

- The agent numbers a request's reports per session from 1. The hub keeps the highest taken; a report not higher is
  answered taken and changes nothing.
- A run ended refused sends the refusing word; the hub takes only a word of
  the agent's list for that end and gives it
  as the read-only `refusedBecause`.
- Cordon patches the Node with its `resourceVersion` and `uid` and gives the
  run the UID; `cordonedByRun` carries it and the hub returns it in a
  takeover. Every uncordon goes only to a Node of that UID; another UID
  keeps its cordon (`nodeReplaced`), a step without a UID keeps it
  (`cordonKept`), and the agent's log names `kubectl uncordon`.
- Each fence deadline is a generation; the callback cuts the fence only when
  its generation is the run's, under the run's lock.

## Consequences

- A late or repeated report never moves a machine back.
- The run never makes schedulable a Node it did not cordon; a node cordoned
  by an earlier agent and taken over stays cordoned.
- An earlier hub refuses `nodeReplaced` and `cordonKept`, ending the request
  `agentLost`: the hub is updated first.
