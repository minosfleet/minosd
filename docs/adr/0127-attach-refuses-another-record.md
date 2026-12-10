# 0127. `minosctl attach` refuses a cluster whose agent runs for another record

Date: 2026-12-10

Status: accepted.

## Context

A record's attach command run against a cluster attached already under
another record rolled the agent to the new record. The agent kept the other
record's identity and enrolled with neither, and minosctl said the cluster
was attached: both records were lost until a repair by hand.

## Decision

- Before the one-time link is fetched and before any change, attach reads
  the agent's Deployment (as `detach --cluster-id` does). When it names
  another cluster id, attach stops and names that record and how to detach
  it. A dry run stops the same way.
- Attach's Deployment whose cluster id cannot be read (not one container,
  no id, two, or one not of the hub's form) stops attach as well.
- The same record goes on: attaching it again repairs it.
- The Deployment is believed only to tell clusters apart; it proves nothing.

## Consequences

- Nothing changes in a cluster, the API or the hub; attach reads one object
  more.
- A cluster whose Deployment is gone while the other record's kept identity
  stays (a detach cut after its first step) is not yet caught.

Later: 2026-12-10, attach also stops when the agent's kept identity for a
hub holds keys and no agent Deployment is there to say whose it is.
- To move a cluster to another record, detach it first.
