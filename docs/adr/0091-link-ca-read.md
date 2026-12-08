# 0091. The link CA certificate is an API read

Date: 2026-12-02

## Context

`minosctl attach --apply` takes the hub's link CA with `--hub-ca-file`, but
on a chart install the certificate is only on the hub's volume, the image
has no shell, and the link port presents only its leaf. k3s serves
`/cacerts`, kubeadm publishes `cluster-info`, Rancher serves `cacerts`, each
checked by the joining side against a hash got another way.

## Decision

- `GET /link-ca` returns the link CA certificate in PEM and its SHA-256
  fingerprint, in the form the hub logs at start. Anyone with a grant may
  read it.
- The answer is built from the parsed certificate alone; the CA's key never
  reaches the API. Anything but exactly one plain CA certificate answers
  500; a hub that cannot read it answers 404.
- `minosctl link-ca --out FILE` saves it and prints the fingerprint, to be
  compared with the hub's log before the file is trusted.

## Consequences

- `--apply` works on a chart install.
- The fingerprint is the check over a connection not trusted.
- A test mixes the certificate with a key in seven ways and fails if any of
  the key is answered.

Later: a process without the agent link serves the certificate from the
store ([0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
