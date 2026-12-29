# 0263. The agent's update on Talos 1.15: one machine at a time, with a way back

Date: 2026-12-29

Status: accepted, not built. On Talos 1.15 it amends
[0120](0120-two-agent-pods.md).

## Context

When the new image is on the machine, Talos destroys the old container
before it starts the new one: on one control plane an image that does not
start leaves nothing reporting. Where Git or Terraform writes whole
configurations, the owner's next apply removes our documents or names an
older digest, and an agent that updated again would alternate with it.

## Decision

- Observe mode: `minosctl attach --update`, one control plane at a time. It
  waits three minutes for the agent to report that it runs the document's
  digest, else puts the previous digest back: an unpullable image leaves the
  old container healthy, with an error field.
- Manage mode: `agent-updates` stays the API's operation; the active agent
  carries it out in its term, writing each document whole. It takes only an
  image of the pair's repository, signed by the release workflow, newer than
  itself and not older than the document names; never a tag. Standing-by
  machines first, its own last: on each, the observing pair, then the
  managing one, each waited for. A document whose new image never ran gets
  back the digest that runs, and the rollout stops.
- On one control plane in the manage mode the two containers watch each
  other: the observing pair goes first and is set back if it fails. If the
  managing image fails, the observing agent says so; `minosctl manage on`
  with the previous image is the way back.
- `--updates=owner`, set at attach, means no agent writes an image; the hub
  shows what to put into the owner's source.
- Each agent remembers in its directory the highest version that ran on its
  machine. One that starts below it reports that its documents are led
  elsewhere, and updates nothing until the owner clears it with `minosctl`.
- `minosctl config render --base` copies our documents from machines.

## Consequences

- An outside revert costs one update at most; then the agent steps back.
- In the observe mode, an image that fails after the wait leaves its control
  plane silent.
- Untried: an image that does not start on one control plane; a
  configuration from Git that reverts an update.
