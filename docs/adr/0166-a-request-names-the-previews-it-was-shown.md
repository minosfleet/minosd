# 0166. A request names the previews it was shown

Date: 2026-12-15

## Context

A whole-form request bound to a config import (ADR 0161) holds each
machine to its read and to the differences its comparison names when the
request is made. The preview the owner looked at may be older than that
comparison. A node's labels can move after the preview, so that another
label layer reaches the machine. The read is then unchanged, the new
comparison names the new layer's differences, and the request was judged
on them: the machine would take values no preview showed.

## Decision

- A preview carries `previewDigest`: the hub's digest of the import, the
  intent's version and digest, and the differences the machine's
  comparison names, which carry the layer that set each one.
- A request may name the previews it was shown (`previewed`, a machine
  and its digest, each machine once, only beside `configImportId`).
- The hub computes the same digest from the comparison it judges the
  request on. It refuses the request with `previewChanged` when a named
  machine's digest differs, or the machine is not of the request.
- The console sends every preview it loaded for the machines of the
  request, and loads them again after such a refusal.

## Consequences

- A machine whose preview was shown changes only as that preview showed
  it, layers included.
- A machine of the request that was not previewed (the console loads
  more than 32 previews only as they are opened; an API client may send
  none) stays bound as ADR 0161 says.
- The hub keeps no copy of the digest: the request's own differences,
  stored as before, are what the agent checks.
