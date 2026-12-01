# 0062. Attach takes the join token by value, writes into a directory of its own per run, and reports in one line

Date: 2026-11-25

Status: accepted. Refines [ADR-0026](0026-attach-with-the-owners-tools.md)
and [ADR-0036](0036-detach-needs-the-owners-record.md).

## Context

An owner attaching a cluster by hand failed three times before attach ran:
`minosctl attach` took the join token only as a file, refused a file of
mode 0644 without saying what to do, and needed an empty `--out` directory
made by hand. When it ran, it printed every step, and the line that
mattered was lost among them. Detach acts on a machine only where the
owner's own record files agree with the cluster's record (ADR-0036), so
those files must be easy to keep and to find.

## Decision

- **The join token by value, with `--apply` only**: `--join-token -`
  (standard input, refused when it is a terminal), `MINOSD_JOIN_TOKEN`, or
  `--join-token VALUE`, which says that a command line lands in the shell's
  history and the list of processes. Exactly one way of the three and the
  file. The value must have the hub's form. It reaches the cluster as the
  same Secret the file makes, through `kubectl apply -f -` on its standard
  input, whose output is dropped; it is never on a command line minosctl
  runs, never in a file, and every way the program prints it prints
  "not shown". The variable is removed from minosctl's environment once
  read and from every tool's. Without `--apply` only the file is taken:
  `STEPS.md` reads the token from a file.
- **A token file the group or others may read is still refused**: it is a
  secret, and a group is more people than its owner. The refusal gives
  `chmod 600 FILE` and the other way.
- **A directory per run**: without `--out`, every run writes into a new
  directory, `~/.local/state/minosd/attach/CLUSTER-ID/<UTC time>[-n]`
  (`$XDG_STATE_HOME` when it is absolute), mode 0700, on every system. A
  named `--out` that holds anything is still refused; nothing is
  overwritten.
- **`minosctl detach --cluster-id CLUSTER-ID`** takes every
  `attach-record.yaml` there, as if each were given with `--record-file`,
  under these conditions, and otherwise changes nothing:
  - the cluster the kube context names is that cluster by the
    `--cluster-id` its agent's Deployment (attach's, by name and mark) was
    started with; when no such Deployment is there, `--record-file` is
    the way;
  - at least one record file is found;
  - the cluster's directory, each run's directory and each record file
    belong to the user and nobody else may write them; a link in place of
    a run's directory is refused. On a system where minosctl cannot read a
    file's owner (Windows) `--cluster-id` is refused.

  After a detach that ended well the directory of every run whose record
  file it took is renamed to `<run>.detached`, which `--cluster-id` no
  longer takes. Detach removes the agent first, so after a detach that
  did not finish `--cluster-id` is refused; that run prints the command to
  go on with each record file named. The
  id is taken only in the hub's form, because it becomes a path.
- **One last line**: `✓ Attached ID. It should show as connected in the
  hub in about 120 s; if not, see the agent's log: ...` (attach does not
  wait for the agent to enrol), `✓ Detached the cluster of the kube context
  NAME (ID), with N record files from DIR. ...` on standard output,
  or `✗ Failed: why. What to do.` on standard error. The steps go to
  standard error with `--verbose`, and are printed anyway when the command
  fails. What must be read (a machine detach will leave on, a machine the
  record file does not name, a Talos line not tried) is printed in any
  case. Colour only on a terminal, never with `NO_COLOR` or `TERM=dumb`.
  Exit codes are unchanged.

## Consequences

- minosctl holds a join token in memory when it is given by value; before,
  it never read one. The token still goes to one place, the cluster's
  Secret. A value typed on the command line is visible to others on the
  machine while the command runs; the help and the command say so.
- Detach finds the record files of every attach that used the default
  directory without being told their paths. The check of the agent's id
  tells clusters apart for an owner who mistyped a context; it is not proof
  against someone who edits the Deployment, and the record files are still
  compared with the cluster's record machine by machine. A record file written into a
  directory named with `--out` is not found by `--cluster-id`.
- The connected time attach prints, about 120 s, is two periods of the
  agent's default report; a test holds the period to the agent's.
- Every command of minosctl masks in its output anything that looks like
  a join token, and no program minosctl starts (kubectl, talosctl, the
  browser opener) inherits `MINOSD_JOIN_TOKEN`.
