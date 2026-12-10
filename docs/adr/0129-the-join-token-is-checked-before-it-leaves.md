# 0129. The join token is checked before it leaves the owner's machine

Date: 2026-12-10

Status: accepted.

## Context

`minosctl attach --apply --join-token-file FILE` checked only the file's
type, mode and size; the bytes went into the cluster's Secret and, through
the agent, to the hub, which was the first to check that they were a join
token. A file chosen by mistake (a password, another credential) left the
owner's machine before anything refused it. The file was also opened twice,
by the check and later by the write, so it could change in between.

## Decision

- An attach that changes the cluster, or a dry run of one, first checks
  the file and refuses a mistaken one before the cluster is read. The
  value it applies is read in one open of its own, which checks the
  opened file (a regular file, the one the path named, mode 0600 or
  stricter, 1 to 1,024 bytes) and the form of a join token, before anything
  in the cluster changes. Only that checked value goes into the Secret, on
  the standard input of the apply, as a token given by value does.
- The agent checks the form again before its enrolment call: a Secret that
  does not hold a join token is never sent to the hub, and the agent
  stops as for a refused token until the Secret is made again.
- Writing the material and its steps still reads nothing of the file.

## Consequences

- A mistaken file stops on the owner's machine with an error that names
  the file and quotes nothing of it; the cluster and the hub see nothing.
- minosctl now holds the token in memory for the length of the apply, as
  it already did for `--join-token -`.
