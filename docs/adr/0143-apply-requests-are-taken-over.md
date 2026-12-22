# 0143. Apply requests are taken over by the next session

Date: 2026-12-12

## Context

An apply run lived only as long as the agent's Lease term. Restarting
the only API server costs the Lease under the try, so Talos took such a
change back at its window's end. Upgrade requests are already handed
over ([0105](0105-upgrade-takeover.md)).

## Decision

- A `Session` says `apply_takeover` when the hub hands a running apply
  request to the next session. An agent whose engine can take one over
  asks for it in its poll (`takes_takeover`).
- With that promise, a run that outlives its term is abandoned. It sends
  nothing more, reports nothing and writes no Event. The next term asks
  for nothing until it has stopped.
- The next session's poll gets the request with `takeover` and `last`,
  the last report the hub took. A canceled request ends canceled; one
  that can no longer be given fails. The poll is answered
  again until the session reports. The quiet bound counts again only
  after a session that reported.
- The engine keeps what `last` says ended. It judges each machine shown
  applying by what the machine holds:
  - a pending try that is exactly what the intent builds on the kept
    configuration is gated and kept, its time counted from the earliest
    the try may have begun; a time out of bounds is no time;
  - the intent held with no try pending is confirmed;
  - a try gone back runs again, once per machine;
  - another pending try fails as `overwritten`, untouched;
  - without the try's time, nothing is sent until the window ends.
- A `last` showing any other end means the run had stopped: machines
  under a try are judged, and no new one begins.

## Consequences

- A change restarting the only API server can be kept.
- Earlier agents and hubs keep the old way.
- What `last` says bounds the takeover; what the machine holds decides
  it. Without a kept configuration, "the request's try" means only that
  the machine holds the intent. A restarted pod's status since the try
  cannot be read; the full settling time stands in.

Later: 2026-12-22: a takeover that stops judges machines left under a
try; a try too late to judge is waited out.
