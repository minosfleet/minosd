# 0137. The join token dialog gives the command

Date: 2026-12-12

## Context

A join token is for attaching without an attach link. The console's dialog
said only "give it to minosctl attach". The command also needs the
cluster's id, the address agents dial, the hub's link CA file and the
agent's image, so a person could not use the token without the docs. The
console could read all but the address, which only attach links carried.

## Decision

- The link CA read (`GET /link-ca`), open to every signed-in viewer, also
  gives `address`: the hub's `link-public-address`, the value of
  `minosctl attach --hub-url`. Absent when the hub was not given it.
- The dialog shows three commands, each with its own Copy: pasted
  together, `read` would take the next line as the token.
  - `read -rs MINOSD_JOIN_TOKEN && export MINOSD_JOIN_TOKEN` reads the
    token without echo and outside the shell's history (bash or zsh);
    minosctl refuses `--join-token -` from a terminal.
  - `minosctl attach --apply` with the cluster id, `--hub-url`,
    `--hub-ca-file hub-ca.pem`, `--agent-image` and the cluster's files
    as this browser remembers them.
  - `unset MINOSD_JOIN_TOKEN`.
- `--agent-image` there is the hub's choice, so `attach --apply` now
  checks it as a link's image (0130): the release's signed observe agent,
  or the image the owner types with `--trust-agent-image`, which the
  console never gives. The check comes before the cluster is read.
- A button saves the CA certificate as `hub-ca.pem` to the browser's
  downloads; the dialog says to move it where the commands run. Its whole SHA-256 fingerprint is shown as the hub
  logs it.
- A value the hub did not give, or gave in a form a command cannot carry,
  stands as a placeholder.

## Consequences

- The token itself is never in the command.
- The variable is exported: programs started from that shell inherit the
  token until `unset`, also after a failed attach, while it stays valid.
- Attach without a link and with `--apply` reads the image's registry,
  as a link already did; a private build needs `--trust-agent-image`.
