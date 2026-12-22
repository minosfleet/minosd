# 0159. A whole-form apply is bound to what was shown

Date: 2026-12-15

## Context

ADR 0158 applied an intent of the whole form, judged by what each
machine's comparison named. A field changed by hand after that
comparison was overwritten without being shown. A document that came
or went without a field of its own was not named, so the agent refused
it with no word that said why.

## Decision

- The comparison names a document that is on one side only, by its
  id and an empty path: absent when the text adds it, extra when the
  text removes it. Its fields are named besides.
- The agent adds or removes a document only when the comparison named
  that document. Otherwise it refuses `documentNotShown`.
- When a request is made, the hub keeps, per machine, a digest of the
  differences the machine's comparison named: paths, states and the
  layer whose value takes effect, no value. A machine judged on only
  some of its paths gets no digest. The offer carries it. The agent computes the digest again from
  the machine before it changes anything, and refuses a machine whose
  differences are others, or that has no digest, with
  `changedSinceCompared`.
- A kept value inside a list item the text moves is refused with
  `keptValueMoved`.
- The intent's read counts, per Talos line, the machines whose
  comparison is not current: its warnings leave them out.

## Consequences

- A document of its header alone can be added and removed.
- A machine whose differences changed after the comparison the request
  was judged on is refused; the owner makes a new request after the next comparison.
  The binding is to paths, not values: a hand change at a path the
  comparison already showed as differing (a list included) is
  overwritten with the text's value.
- A machine refused when the rollout is judged halts it before any
  machine is changed; one refused at its own turn halts what is left.

Later: a request that names a config import is also bound to its read
of each machine, values included
([0161](0161-a-whole-form-request-is-bound-to-the-read-it-was-shown.md)).

Later (2026-12-22): every request is also bound to the values its
machines were compared with
([0223](0223-an-apply-is-bound-to-the-values-its-machines-were-compared-with.md)).
