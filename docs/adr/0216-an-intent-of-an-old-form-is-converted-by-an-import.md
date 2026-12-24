# 0216. An intent of an old form is converted by an import

Date: 2026-12-21

## Context

minosd keeps a cluster's configuration as settings: what differs from
Talos's defaults (0197). Intents saved before are of the patches or the
whole form, and those forms are to leave the API. Refusing them now would
strand two kinds of cluster: one whose agent is older than the settings
form, and one whose machines give no settings yet (a configuration Talos
does not give back from its defaults, a read too large, machines of
different contracts). The import still falls back to the whole form for
those.

## Decision

- The configuration page says when the intent is of the patches or the
  whole form, and offers an operator "Convert: import the cluster". The
  import opens on its proposal, settings first (0213), and the owner
  saves it. A viewer is told that an operator converts it.
- Nothing is refused. An intent of an old form stays readable,
  comparable, editable and appliable, and saving the import changes no
  machine until an Apply.
- The old forms leave the API, and their builds leave the agent, only
  when no supported agent lacks the settings form and the import has an
  answer for every machine that gives no settings.

## Consequences

- Each owner converts when ready. The page says how.
- Descriptions in Git keep the patches form for now: the hub cannot
  rewrite the owner's repository.

Later: 2026-12-24: the old forms have left; such an intent is read-only ([0246](0246-settings-are-the-only-form.md)).
