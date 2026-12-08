# 0048. Enum values in responses are open

Date: 2026-11-24

## Context

The goodbye adds the attachment state `detached`. oasdiff rates a value
added to a response enum as breaking, so every new state would need a
hand-written exception. `x-extensible-enum` would make the set open, but the
Zalando guidelines that introduced it dropped it in November 2025 and
neither oapi-codegen nor orval reads it. GitHub and Stripe keep plain `enum`
and treat an added value as additive.

## Decision

- Every enum in a response is open: the contract says a later version may
  add a value and a client must handle one it does not know.
- The schemas keep plain `enum`, so generated constants stay.
- `api/baseline/severity-levels.txt` lowers oasdiff's two checks for an
  added response enum value to information; removing or renaming a value,
  and any request enum change, stay breaks.
- Our Go client and console already handle unknown values.

## Consequences

- A new state needs no exception in `accepted-breaks.md`.
- A client mapping enums to a closed type breaks on a new value; the
  contract warns it.
- The rule is global; no enum needs to stay closed now.
