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
  the rendered layers. No text of it is kept. A new offer replaces the
  last and changes the lead's etag.
- The differences name machines' keys, so only those who read the
  description's text see them; viewers see the count.
- A person takes the offer with `takeOffer: true` on the same lead and
  the etag read with it. A newer offer gets 412, and no offer gets 409
  `noOffer`. The writer's next version with that fingerprint is saved
  and moves the lead. Any other is refused and becomes the new offer.
- A new label for the same writer keeps the lead's state.

## Consequences

- The CI job runs again after a take. Keeping the offered files to save
  them at once would store a second copy of text nobody accepted.
- What is taken is what was shown, held by the etag and the
  fingerprint.
