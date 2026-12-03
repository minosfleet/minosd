# 0098. The agent reads a machine's kernel release and boot time from Talos

Date: 2026-12-03

Status: accepted. Builds on [ADR-0025](0025-agent-observation.md) and
[ADR-0063](0063-system-components.md).

## Context

The API has a machine's kernel version and the time it booted, and the
console has columns for them, but nothing filled them. No Talos resource
and no field of a Talos call holds the kernel release (Talos v1.12 to
v1.14); the only Talos source is the file `/proc/sys/kernel/osrelease`,
read through `MachineService/Read`, which needs `os:admin`. The boot time
is `boot_time` of `MachineService/SystemStat` (the kernel's `btime`, wall
clock, whole seconds), the source of the uptime of `talosctl dashboard`.
The kubelet reports the kernel on the Node, but the agent holds no right
to read Nodes.

## Decision

- The agent reads the one file `/proc/sys/kernel/osrelease`, at most 64
  bytes, and sends it in clear when it has the form of a kernel release, as
  a digest otherwise. A test holds the agent's calls of `Read` to that
  constant path.
- The agent reads `SystemStat` and keeps `boot_time` only, sent in clear as
  whole seconds when it falls between 2001 and 5138.
- Both reads have an eighth of the machine's deadline each; a failed read
  leaves its field out and nothing else.
- They go to a hub whose session says it takes them (`kernel_and_boot`): an
  older hub refuses fields it does not know.

## Consequences

- An agent with no right to `Read` (none today: it holds `os:admin`) shows
  no kernel; nothing else changes.
- A machine whose clock was wrong at boot shows no boot time.
- A custom kernel's local version (up to 41 characters of letters,
  digits, ".", "_", "+", "-") is the owner's text and leaves in clear, no
  wider than a host name in its form.
- A read that fails or hangs leaves its field out with no problem and no
  log line; a machine that always hangs on it costs up to a quarter of its
  deadline each pass.
- The check of the agent's Talos calls now also covers methods of the gRPC
  clients reached through the Talos client's fields.
