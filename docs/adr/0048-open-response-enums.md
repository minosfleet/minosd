# 0048. Enum values in responses are open

Date: 2026-11-24

Status: accepted.

## Context

The agent's goodbye adds a new attachment state, `detached`. oasdiff rates
a value added to an enum in a response as a breaking change: a client
written against the older contract may not handle it. A hub that grows by
new resources and new states would hit the gate with every new state, and
each time the only remedy would be a hand-written exception.

oasdiff treats a set as open when the schema declares it with
`x-extensible-enum` instead of `enum`. That extension came from the Zalando
API guidelines, which replaced it with `examples` in November 2025. Neither
of our generators (oapi-codegen for Go, orval for the console) reads it: the
named constants of each enum would be lost. GitHub and Stripe keep plain
`enum` in their published descriptions, and GitHub lists adding an enum
value as an additive change. Google's AIP-180 allows adding values with
caution, since client code may not handle them.

## Decision

- Every enum carried by a response is open. The contract's description says
  so: a later version may add a value without a new API version, and a
  client must handle a value it does not know.
- The schemas keep plain `enum`; the generated code keeps its constants.
- `api/baseline/severity-levels.txt` lowers oasdiff's two checks for a value
  added to a response enum (`response-property-enum-value-added`,
  `response-mediatype-enum-value-added`) to information. Removing or
  renaming a value, and any change of an enum in a request, stay breaks.
- Our own clients already handle an unknown value: the Go client decodes an
  enum as a `string` type without checking it, and the console shows an
  unknown state as it is, in a neutral tone.

## Consequences

- A new state, kind or outcome does not need an exception in
  `accepted-breaks.md`.
- A client that maps enums to a closed type (a Java `enum`, an exhaustive
  `switch` with no default) breaks on a new value. The contract warns it;
  nothing can stop it.
- The rule is global: an enum that should stay closed cannot be marked so
  in the document. None is needed now.
