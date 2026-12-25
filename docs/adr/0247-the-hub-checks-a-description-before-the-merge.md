# 0247. The hub checks a description before the merge

Date: 2026-12-24

## Context

A pipeline ran `describe plan` on a merge request. It printed which files
changed, not which settings on which machines. It checked the layers without
the cluster, so a layer that a machine cannot take, because its
configuration already holds the document that owns the field, passed. After
the merge the hub refused every apply of that version.

## Decision

- `POST /clusters/{id}/description/check` judges a description and saves
  nothing. What a save refuses it refuses with the same words. Then the
  layers of each described machine are merged as the agent merges them and
  validated with Talos for its role, its Talos line and the documents its
  agent reported. A problem names the layer file, the line and the machines.
- Machines the hub cannot tell or does not know are named, not guessed.
- A viewer may ask, and a token limited to the description: the files are
  the caller's own.
- `describe plan` exits 1 on an error, and when the check was refused or did
  not end. `describe push` saves nothing then; `--allow-errors` overrides it.
  An older hub answers 404: the plan says that nothing was checked.
- `minosctl` compares the fields itself, from the hub's description and the
  files. A value is printed only when it cannot be the owner's text: a
  number, a yes or no, a node's label or taint, or a field the reviewed list
  shows in clear. An error of the check is Talos's sentence as it stands, which
  may quote the value it refuses: without it nobody could tell what to mend.

## Rejected

- The validation of one text per layer: two layers can be right alone and
  wrong together, and it takes one target at a time.
- A comparison by the agent before the save: the agent would read a
  configuration nobody accepted.

## Consequences

- The agent's comparison still has the last word: only it has the machine's
  configuration whole.
- The plan compares with the hub's description, so a change made by hand on
  a machine is not in it.

Later: 2026-12-25: judged over the contract's defaults ([0252](0252-a-removal-counts-where-the-setting-is.md)).
