# 0150. Kernel parameter names and registry hosts leave the cluster in clear

Date: 2026-12-13

## Context

A sysctl set by hand showed in Changes as `machine.sysctls{#4d2b...}`, and a
registry mirror as `RegistryMirrorConfig[#8254...]`: nobody could tell which
setting changed without `talosctl`. Every map key and every registry's name
left as a digest ([0015](0015-allow-list-and-digests.md),
[0025](0025-agent-observation.md)). A kernel parameter's name is a path the
kernel defines; a registry mirror's name is the first part of an image
reference, which already leaves in clear with every image. Talos redacts
neither, and neither gives power over the cluster.

## Decision

- Six paths are named rows, fixed in the allow-list's code: the keys of
  `machine.sysctls`, `machine.sysfs` and of the `params` of `SysctlConfig`
  and `SysfsConfig`, in the form `kernelparam`; the name of a
  `RegistryMirrorConfig` and the keys of `machine.registries.mirrors`, in the
  form `registryhost`. Each form stands nowhere else, and no other map key
  may be in clear.
- `kernelparam`: lower-case letters, digits, `_`, `-`, `:`, parts joined by
  `.` or `/`, at most 253 characters. `registryhost`: `*`, or a DNS name with
  an optional port. Any other text stays a digest.
- Every value under those keys stays a digest; so do the names of
  `RegistryAuthConfig` and `RegistryTLSConfig`.
- The agent sends them in clear only to a hub whose session says it takes
  them (`config_names`); an older hub gets the digests.

## Consequences

- Changes and Recent changes name the sysctl and the registry.
- Owner text that fits a form leaves in clear, as a document's name does.
- After the hub and the agent are upgraded, each such path shows once as
  removed and added: its form changed, not the cluster.
- A test pins the named rows; a marker test shows text in these forms
  leaves only there, and free text nowhere.
