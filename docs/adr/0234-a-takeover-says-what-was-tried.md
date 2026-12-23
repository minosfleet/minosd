# 0234. A takeover says what was tried, and when it stops

Date: 2026-12-23

## Context

An apply request is taken over by the agent's next session
([0143](0143-apply-requests-are-taken-over.md)). Three ends of it said
what was not so:

- A takeover refused whole named the machines of the last report beside
  the refusal. The hub takes a refusal only without machines, so the end
  was dropped: ten minutes later the request ended `agentLost`, with a
  machine applying in it for good.
- A change that leaves the only API server dead costs the session its
  Lease. The next one tried it again and took the server away for a second
  window. A check that failed then said `refused`: "nothing was sent".
- A session that ended between the try and the word of it left a machine
  shown as waiting. The next one refused it `tryPending`, for its own try.

## Decision

- A takeover refused whole, with a machine under a try in the last report,
  ends the machines: that one failed, one not reached skipped. Otherwise
  it is a refusal that names none.
- A change that restarts a control plane's static pods, and whose try the
  takeover finds gone or cannot judge in its window, is not tried again.
  The machine ends rolled back, `windowExpired`.
- A machine whose try went back and that may not be tried again ends
  rolled back, with the reason, never refused. One the last report tells
  no try of is judged as any other.
- A machine the last report shows waiting, under a try that is exactly
  what the intent builds on the configuration it keeps, is taken as under
  the request's try. Its time is not known: it is left to its window, then
  run again.

## Consequences

- A sound change of a control plane's pods, whose session was lost for
  another reason, may end rolled back and is applied again by a person.
- A request limited to chosen machines, one of them missing in the last
  report, still ends with the refusal alone.
- Hubs of any version take these ends.
