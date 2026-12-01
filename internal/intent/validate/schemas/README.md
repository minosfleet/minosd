# Talos configuration schemas

The two JSON files here are copies, byte for byte, of the configuration
schema that Talos Linux publishes for each line, taken unchanged:

| File | Source | SHA-256 |
|---|---|---|
| `talos-1.13.schema.json` | `pkg/machinery/config/schemas/config.schema.json` of `github.com/siderolabs/talos` at tag `v1.13.12` | `3729ac38813c92a35d3159444402d9e7955b5b67aa28303969d5e1d1fa9d2d1d` |
| `talos-1.14.schema.json` | the same file of the module `github.com/siderolabs/talos/pkg/machinery` v1.14.5 | `5d83e2f743b0f3b36fcca62ffb72156684dcf0b476227971886c6f5f81c4822a` |

They are covered by the Mozilla Public License 2.0, whose text is in
`LICENSE` next to them, and carry its notice:

> This Source Code Form is subject to the terms of the Mozilla Public
> License, v. 2.0. If a copy of the MPL was not distributed with this
> file, You can obtain one at http://mozilla.org/MPL/2.0/.

JSON has no comments, so the notice is here instead of in the files. The
files are embedded in the hub by the package above and read, never
changed; a test checks their digests.
