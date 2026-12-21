# 0193. Taking the writer's version that differs

Date: 2026-12-18

## Context

A move of the lead to an external writer waits for a version equal to
the hub's. When the repository is right and the hub is behind, the
owner must be able to say so, without accepting a version nobody saw.

## Decision

- A pending writer's version that differs is still refused and not
  saved. The lead keeps it as an offer: when, the differences (at most
  ten), and a SHA-256 fingerprint of what was compared, the versions and
  the rendered layers, with the fingerprint of the hub's side it was
  compared with. No text of it is kept. A new offer replaces the last
  and changes the lead's etag; the same version again moves only
  `offer.at`, under the same etag, so that CI on a timer cannot keep a
  take from landing.
- The differences name machines' keys, so only those who read the
  description's text see them; viewers see the count.
- A person takes the offer with `takeOffer: true` on the same lead and
  the etag read with it (not `*`). A newer offer gets 412. No offer, or
  a hub side changed since the offer, gets 409 `noOffer`. The writer's
  next version with that fingerprint, against the same hub side, is
  saved and moves the lead. Any other is refused and becomes the new
  offer.
- A new label for the same writer keeps the lead's state.

## Consequences

- The CI job runs again after a take. Keeping the offered files to save
  them at once would store a second copy of text nobody accepted.
- What is taken is what was shown, held by the etag and both
  fingerprints. A take binds what the equality compares, the versions
  and the rendered layers; the description's other fields (its name,
  endpoint, `allowDowngrade`, machines' roles) are saved as sent.

Later: 2026-12-22: a take also binds the `base` and a generated one's
machines, as the equality compares them ([0192](0192-who-leads-the-configuration.md)).
