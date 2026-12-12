# 0137. The join token dialog gives the command

Date: 2026-12-12

## Context

A join token is for attaching without an attach link. The console's dialog
said only "give it to minosctl attach". The command also needs the
cluster's id, the address agents dial, the hub's link CA file and the
agent's image, so a person could not use the token without the docs. The
console could read all but the address, which only attach links carried.

## Decision

- The link CA read (`GET /link-ca`), public as the certificate is, also
  gives `address`: the hub's `link-public-address`, the value of
  `minosctl attach --hub-url`. Absent when the hub was not given it.
- The dialog shows two lines. `read -rs MINOSD_JOIN_TOKEN && export
  MINOSD_JOIN_TOKEN` reads the token without echo and outside the shell's
  history; minosctl refuses `--join-token -` from a terminal. Then
  `minosctl attach --apply` with the cluster id, `--hub-url`,
  `--hub-ca-file hub-ca.pem`, `--agent-image` and the cluster's files as
  this browser remembers them.
- A button saves the CA certificate as `hub-ca.pem`, with its fingerprint
  shown as the hub logs it.
- A value the hub did not give, or gave in a form a command cannot carry,
  stands as a placeholder.

## Consequences

- The token itself is never in the command.
- The variable stays set in that shell until it is closed or unset.
