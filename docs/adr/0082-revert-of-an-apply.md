# 0082. The revert of an apply: the earlier version again, with field removals only the hub writes

Date: 2026-11-29

Status: accepted. Builds on [ADR-0067](0067-apply-requests.md),
[ADR-0075](0075-intent-versions.md) and
[ADR-0078](0078-agent-takes-layers.md).

## Context

Owners asked for a way back from an apply. Comparable tools revert by
applying an old version as a new one (Argo CD's rollback, `kubectl rollout
undo`, a reverted commit under Terraform); none derives an undo from a
patch. Talos keeps no history beyond a try's own rollback.

Going back to the earlier version is not enough with Talos's strategic
merge: a field the reverted version added stays on the machines when the
earlier text simply does not name it. Undoing an add needs Talos's
`$patch: delete` on that field. Undoing a change needs the earlier value,
which the hub has only when the earlier version named the field. The
intent refuses `$patch: delete` and every other strategic-merge directive
in any text a client writes, so that a text says what a machine has.

Whether the reverted version added a field or changed one the machine
already had cannot be read from the two versions: it depends on the
machines.

## Decision

- **An API operation.** `POST /clusters/{clusterId}/intent/reverts`
  (`revertClusterIntent`) takes the latest apply: an ended request on which
  at least one machine ended confirmed, whose version is the intent's
  current one (409 `notConfirmed` or `notLatest` otherwise; an older change
  is reverted by reverting the later ones first). It makes a new
  version of the intent from the version before the one it applied: that
  version's text and layers, plus a removal for each path the reverted
  version added where no machine had the field. `dryRun: true` says per
  path, by layer, what the revert does (remove, restore, unnamed, unknown,
  documentAdded) and makes nothing. Operator on the cluster, like a save;
  If-Match on the intent's current etag, also on a dry run; a stale one gets
  412. The new version is applied as any version.
- **Added or changed is decided from the machines.** When an apply request
  is made, the hub keeps, for each path of the intent, whether some machine
  had the field, from the reports then current (paths and states, never a
  value), and whether every machine of the cluster had a current report. A path the reverted version added is removed only when its value there is
  a scalar (a string, number or boolean, also a map key holding one), the
  record is complete, and no machine had the path present under any part of
  the intent (the text or any layer: a removal in one part reaches machines
  that named the path under another). A report older than ten minutes
  before the request counts as none. A machine that had it, an incomplete or
  old record, a request made before this hub kept one, a field the reverted
  version had itself removed, and a map or a list make the path unknown; a
  map or a list can only be left or written, never removed (deleting it
  would take the machines' own values there besides). A dry run makes every
  check the revert makes.
  Unknown paths are said, and the request chooses for each: leave it as it
  is, remove it, or write a value (then the new text is checked as any
  save). The hub never guesses a value.
- **Removals sit beside the text, never in it.** A removal is kept with the
  part it belongs to (the intent's text, or a layer) as a list of document
  identities and field names, in a column of its own that only this
  operation writes. No client field writes one, and a text that holds
  `$patch: delete` is refused as before (`patchDirective`), so nothing a
  client sends can stand for a removal. Any write of a part (the text; a layer's target, text or position) drops
  that part's removals; a write of another part keeps them.
- **Only fields.** A removal names a field of a document: never the main
  v1alpha1 document, never another document whole, never inside a list
  element (paths of the intent never go into one), never a document's
  identity or a field where a secret usually lives. A path inside a document
  the reverted version added is left alone (`documentAdded`): a revert
  removes no document; the owner removes it with `talosctl`.
- **The agent.** It applies a removal with Talos's own patcher as
  `$patch: delete` on that field, only where the machine has the field
  (Talos refuses to delete a map key that is not there), and only a scalar:
  a removal whose field on the machine is a map or a list is invalid there,
  whatever the hub says. The comparison applies it on the configuration's
  bytes, as the engine does, and judges a removal met when the field is
  absent or the delete changes nothing, differing otherwise. Every
  refusal and gate of the engine applies to the result: the line's live
  list, the locks, the secrets check, try mode and the health gates.
- **Older agents.** An agent says in its Hello that it takes removals
  (`intent_removals`); the hub keeps the epoch, as for layers. An agent that
  did not say so is given no intent that has removals, and an apply request
  on one is refused at create and failed at the offer
  (`agentCannotRemove`). A set with removals is named by a digest form of
  its own; a set without any keeps its digest.
- **The console.** "Revert…" on an ended apply in the History tab opens a
  side panel with the dry run's paths and a choice for each unknown one;
  "Make the new version" makes it; the owner applies it from the Intent tab.

## Consequences

- The manage mode can now delete scalar fields of a cluster's
  configuration (a value or a map key holding one), only through a version
  the hub wrote, only where the reverted version set them and no machine had
  them before, or where the owner chose to; never a map, a list or a
  document. What the agent may write is otherwise unchanged.
- A revert covers what the intent named. A value changed by hand since the
  apply, or one the intent never named, is not brought back.
- Two hand-offs are stated: the record is taken when the request is made, so
  a hand change between that and the apply is not seen; and a layer whose
  target the reverted version changed refuses the revert (409).
- No inverse is kept in the cluster: nothing is added to the attach
  inventory.

Later (2026-11-30): a report's age is that of its last receipt. The hub kept no new
time for a report equal to the kept one, so a record went old ten minutes
after the reports settled while the agent kept sending them; the same
report received again now moves the kept time, at most once a minute and
with no event, and a silent agent's record still ages. An agent whose
snapshot period is longer than ten minutes gives a record that is
current only in the ten minutes after each receipt; at other times its
added paths are unknown. A kept time later than now (a hub clock that ran
ahead) is no record, and the next receipt writes it back to now.
