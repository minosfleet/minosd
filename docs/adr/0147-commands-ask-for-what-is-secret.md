# 0147. The console's commands ask for what is secret and name the cluster's files

Date: 2026-12-13

## Context

The add wizard put the one-time attach link on the command line, which
minosctl itself warns against. The join token dialog read the token with
`read -rs` into the environment, filled the cluster's files by hand-edited
placeholders and saved the hub's CA through a browser download. The
contexts were guessed from the record's name (`admin@NAME`, `NAME`) and
looked like real values. The checks "from a terminal" named no file or
context, so they ran against whatever context was current. minosctl took
`/dev/null` for a terminal.

## Decision

- `--link -` and `--join-token -` ask on a terminal for the value and do
  not echo it; from a pipe or a file they read it as before. What was
  pasted after the value, and anything typed before a y/N question, is
  dropped unread: a pasted `y` answers nothing and runs nothing; where the
  terminal cannot drop it, minosctl does not ask. The wizard
  and the join token dialog give one command each with `-`, and the link
  or token to copy beside it.
- The join token dialog asks the cluster's four fields as the add wizard
  does, and writes the hub's link CA certificate with a quoted heredoc
  command; text that is not plainly a certificate, or that would end the
  heredoc, gives no command.
- Contexts start empty: a command shows `KUBE_CONTEXT` and
  `TALOS_CONTEXT` until the person types them.
- Every "Check it from a terminal" command carries the cluster's
  talosconfig and kubeconfig with their contexts.
- The Remove wizard says what to do after an attach by hand.
- minosctl asks the terminal driver whether standard input is a terminal.

## Consequences

Nothing secret is on a command line, in a shell history or in a file the
console asked for. Typed values are remembered per cluster in the browser
as before. A script that piped a link or token keeps working; one that
gave `/dev/null` as input to a command that asks now gets the refusal
that says to pass `--yes`.
