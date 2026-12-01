# 0032. Dependency updates: version updates follow rules, security updates are never held back

Date: 2026-11-22

Status: accepted.

## Context

The dependency bot (`.github/dependabot.yml`) proposes version updates
once a week, grouped per ecosystem, for releases at least 14 days old, and
never a major version. gRPC and the COSI runtime are pinned by the Talos
machinery that minosd talks to the nodes with; raised alone, they could
make the client speak an API the nodes do not.

Found on 2026-11-22 and checked by a second reader:

- **The documentation.** GitHub documents that an `ignore` entry naming a
  dependency stops its security updates as well as its version updates
  ("ignore those dependencies when it opens pull requests for version
  updates and security updates").
- **The bot's code.** Which parts of an `ignore` entry apply to a security
  update is in the bot's own code, dependabot-core
  (`common/lib/dependabot/config/ignore_condition.rb`). In a security-only
  run it applies the entry's `versions` and skips its `update-types`.
- **`allow`.** GitHub documents "update-types only affects version
  updates, not security updates" for `allow`. An `allow` list itself also
  filters security updates.
- **The repository's settings.** Dependabot alerts and security updates
  were switched off, so no advisory would have raised anything. The
  cooldown does not apply to security updates.

## Decision

- **Dependabot alerts and security updates are on** for the repository.
  They were switched on with the repository settings API on 2026-11-22.
- **Every `ignore` entry names its `update-types`, and none names
  `versions`.** The entries for gRPC and the COSI runtime list all three
  version-update types: their version updates are raised with the
  machinery, never alone, while their security updates still come as pull
  requests. Such a pull request is reviewed against the machinery's pin
  like any other change: it is merged when the checks pass, or it is closed
  with a recorded reason and the fix waits for the machinery.
- **There is no `allow` list.**
- **`tools/dependabot`, part of `make test`, fails on a breach of these
  rules:**
  - an `ignore` entry without `update-types`, or with `versions`;
  - an update type that is not one of the three documented
    version-update types;
  - any `allow` entry;
  - a missing hold on gRPC or the COSI runtime.
- **`make vulncheck` stays the independent net.** It sees what the bot does
  not raise, and fails only on what the code calls.

## Consequences

- A security fix in a dependency the bot reads reaches a pull request
  without waiting for the cooldown or the weekly schedule. It comes only
  when GitHub's advisory database has an advisory with a fixed version, and
  GitHub keeps at most ten security pull requests open at a time.
- The bot does not read everything this repository depends on. Among what
  it does not read are:
  - the module file of the Talos 1.13 allow-list generator;
  - the tools the `Makefile` downloads and pins by checksum;
  - Node.js itself.

  `docs/dependencies.md` lists them, with how each is kept current. Of
  these, `make vulncheck` scans the Go code only.
- The rule rests on the bot's documented behaviour and its current code.
  How GitHub's service expands an entry with a name alone is not public.
  The vulnerability gate does not depend on the bot.

Later (2026-12-02): the hold stops the bot from proposing gRPC alone, not
from raising it inside a group when another module requires a newer
version: the Go group of that week raised gRPC to v1.85.0 because `goose`
v3.30 requires it. A group is therefore taken module by module after
`go mod graph`, and a module that would raise gRPC or the COSI runtime
apart from the machinery is held with them, unless it brings a security
fix that affects us (`docs/dependencies.md` records each case).
