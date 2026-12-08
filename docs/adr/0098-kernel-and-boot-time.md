# 0098. The agent reads a machine's kernel release and boot time from Talos

Date: 2026-12-03

## Context

The API has a machine's kernel version and boot time, and the console
columns for them, but nothing filled them. No Talos resource holds the
kernel release; the only source is `/proc/sys/kernel/osrelease` through
`MachineService/Read` (`os:admin`). The boot time is `boot_time` of
`MachineService/SystemStat`, the source of `talosctl dashboard`'s uptime.

## Decision

- The agent reads that one file, at most 64 bytes, and sends it in clear in
  the form of a kernel release, as a digest otherwise. A test holds its
  calls of `Read` to that constant path.
- It keeps only `boot_time` of `SystemStat`, in clear when between 2001 and
  5138.
- Each read has an eighth of the machine's deadline; a failure leaves its
  field out and nothing else.
- Both go only to a hub whose session takes them (`kernel_and_boot`).

## Consequences

- A machine whose clock was wrong at boot shows no boot time.
- A custom kernel's local version is owner text that leaves in clear, no
  wider than a host name in its form.
- A machine that always hangs on the reads costs up to a quarter of its
  deadline each pass.
- The check of the agent's Talos calls now also covers the gRPC clients
  reached through the Talos client.
