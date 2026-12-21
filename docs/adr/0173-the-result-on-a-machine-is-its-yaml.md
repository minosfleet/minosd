# 0173. The result on a machine is its YAML, each field's line naming its part

Date: 2026-12-15

## Context

The intent's editor of the whole form shows what one machine is given
from the text and the layers that reach it. It was a table of paths and
the part that set each: no values, so "why does this node get this
value?" took reading the parts. The read of a machine's rendering
already returns its text, values included, and each field's source, but
not where in the text each field is.

## Decision

- Each field of `renderClusterIntent` gains `line`: the line of the
  rendered text, from 1, that holds the field's key. The hub reads its
  own text back to find it. It is absent when the hub cannot place a
  field.
- "Result on" shows the rendered text as YAML, in colour, with a kept
  value as its badge. At the end of each field's line it names the part
  that set it ("Base", the layer's target), or "kept" for a value the
  machine keeps.
- A line that only opens a map names no part: the parts set fields, not
  maps.

## Consequences

- The same read, one field more; nothing new leaves a cluster.
- A long configuration is one scrolling text, not a table that pages.

Later: 2026-12-21, ADR 0211 moves "Result on" from the editor to the
configuration page's Machine configuration view.
