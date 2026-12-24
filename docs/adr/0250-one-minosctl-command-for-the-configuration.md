# 0250. One minosctl command for the configuration

Date: 2026-12-24

## Context

Three commands worked on a cluster's configuration: `minosctl describe` on
files, `lead` on who may change it, `intent` on the text of patches. Their
names were the hub's own words ([0249](0249-the-console-speaks-in-usual-words.md)),
and nothing said that they are about one thing. CI jobs of users call them.

## Decision

- `minosctl config` holds them all: `validate`, `render`, `plan`, `push`,
  `pull`, `convert` and `delete` for files, `source` for where the
  configuration is managed, `format` and `migrate` (was `intent rewrite`) for
  the text of patches.
- `describe`, `lead` and `intent` stay as names of the same commands: the same
  flags, output and exit codes. A test runs both names of each and compares.
  There is no date for their end.
- `push --replace-config` is the flag that was `--replace-intent`, which still
  works.
- What the commands print is in the console's words. Exit codes and the files
  they read and write are unchanged, `.minosd-description.json` included.
- The console shows the new names and says which minosctl has them.

## Rejected

- Leaving the old names out of the help and removing them in a later release: a
  CI job that breaks on an update costs its owner more than two lines of code
  cost us.

## Consequences

- A script that reads the printed sentences, not the exit code, may need a
  change: they were never a contract.
