# 0253. The Talos library may be of a line not yet supported

Date: 2026-12-29

## Context

The agent that Talos 1.15 runs itself has to be built on the Talos 1.15
library, before minosd supports that line. The library knows 1.15
everywhere: its compatibility tables allow upgrades to 1.15, its loader
takes the 1.15 document kinds, and its generator makes 1.15
configurations. Until now the library's own line was the newest supported
one, and much of minosd took "the library knows it" for "minosd supports
it".

## Decision

- The supported Talos lines are named in one place, `internal/talosline`.
  A line is opened there, and only there, once its tables exist; no build
  flag or setting opens one. Every table kept per line is held to that list
  by a test.
- Every use of the library that would accept a newer line asks the list
  first: the upgrade targets the hub offers and the agent's upgrade plan,
  a Kubernetes upgrade of a machine of that line, the document kinds an
  intent may hold, and the observation of a machine's configuration (one
  with a document of a newer line is not read, as a library of the
  supported lines could not decode it).
- Talos's own redaction of the newer line's kinds is still held to
  minosd's tables of secret fields, so that opening the line does not open
  a secret.
- Rules a target line brings (the extension mount paths and the volumes the
  kubelet waits for, of 1.15) are asked of the whole line, not of the
  library's release alone.

## Consequences

- A release built on the 1.15 library refuses 1.15 as one built on the
  1.14 library did: attach, upgrades, applies and the configuration's
  documents.
- The installer's full check of a configuration runs only for the
  library's own release, which no supported target is: for 1.13 and 1.14
  targets only the kernel arguments are checked, until the line is opened.
- Fixtures that stood for the library's current contract now name the
  newest supported line.
