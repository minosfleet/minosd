# 0091. The link CA certificate is an API read

Date: 2026-12-02

Status: accepted. Builds on [ADR-0037](0037-link-ca-on-the-data-volume.md)
and [ADR-0061](0061-one-time-attach-link.md).

## Context

`minosctl attach --apply` takes the hub's link CA certificate with
`--hub-ca-file`. On an install from the chart that certificate is only on
the hub's data volume, the image has no shell, and the link port presents
only its leaf certificate. The one-time attach link was the only path that
worked, and the documented `--apply` path had no source for its file.

Other managers publish their CA certificate: k3s serves `/cacerts`, kubeadm
publishes `cluster-info` in `kube-public`, Rancher serves its `cacerts`
setting, each without authentication, and the joining side checks it
against a hash it got another way.

## Decision

- `GET /link-ca` (operation `getLinkCA`) returns the link CA certificate in
  PEM and its fingerprint: the SHA-256 of the certificate's DER bytes in
  lowercase hexadecimal, the form the hub logs at start ("the link CA was
  loaded", `fingerprint`). It is a singleton read for anyone with a grant,
  like the agent's images: stricter than the peers, since whoever attaches
  holds a credential anyway.
- The answer is built from the parsed certificate alone. The handler takes
  the certificate bytes the hub already holds for attach links (the CA's key
  never reaches the API), and refuses with a 500 anything that is not
  exactly one plain CA certificate: another block, a header, text before or
  after it. A hub that cannot read its certificate answers 404.
- `minosctl link-ca --out FILE` saves it and prints the fingerprint, to be
  compared with the hub's log before the file is trusted.

## Consequences

- The `--apply` path of attach works on a chart install without access to
  the data volume.
- The fingerprint is the check: a client that reads the certificate over a
  connection it does not trust compares it with the hub's log line.
- A test serves certificate bytes mixed with a key in seven ways and fails
  if any part of the key is in the answer.

Later: a process without the agent link serves the certificate from the
store, checked against the recorded fingerprint
([ADR-0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
