# 0145. A conflict the cluster's machines hold is an error of the validation

Date: 2026-12-13

## Context

The hub validates an intent's text on configurations it generates, per
role and per Talos line a machine may first have been configured on. A
message of Talos seen on some of them only was a warning: the hub did not
know which kind of machine the cluster has. `cluster.apiServer` on a
cluster whose control planes hold a KubeAPIServerConfig was a warning,
said "Talos still takes it", and every apply of it was refused.

## Decision

- The hub keeps, per machine, the kinds of the documents its
  configuration holds, from the agent's report; no value of them.
- For a conflict seen on some configurations only, the hub takes the
  documents out of a configuration it was seen on, one at a time; a
  document whose absence makes the conflict go is its cause.
- When a machine the text reaches, of that role and line, holds a cause,
  the conflict is an error that names how many machines hold it, and the
  schema's word that Talos still takes the path is corrected.
- A conflict caused by a field, not a document, stays a warning.

## Consequences

- The console keeps Apply closed on such a text, as on every error of the
  validation; Save stays open.
- Until the agent reports after an upgrade of the hub, no machine's
  documents are known and conflicts stay warnings.
- Validation of a text does a few more of Talos's checks when a partial
  conflict is found.
