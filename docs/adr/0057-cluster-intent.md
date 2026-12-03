# 0057. The owner's intent for a cluster, compared in the agent on a redacted copy

Date: 2026-11-25

Status: accepted. Refines [ADR-0015](0015-allow-list-and-digests.md) and
[ADR-0040](0040-agent-process.md).

## Context

The hub shows what each machine of a cluster runs and how its configuration
changes over time. It cannot say whether a cluster is what its owner wants,
because it does not know what the owner wants. The owner states it the way
Talos itself does: strategic-merge patches of the machine configuration.

Where to compare is the question. Comparing on the hub needs the whole
configuration of every machine to leave the cluster, against the
allow-list of ADR-0015; Talos's redaction of secrets does not reach the
fields that hold users' own data (`machine.files`, `machine.env`,
`cluster.inlineManifests`, any `extraArgs`) and is not promised to be
complete (siderolabs/talos#8268). The text of Talos's own configuration diff
carries values of the configuration in its context lines, and its patch
output carries a whole changed list; in a trial on Talos 1.13 and 1.14
stands, 13 of 41 comparisons put a secret into one of them. A node's own
dry run of an apply answers with the same unredacted diff.

The same trial gave the rules a comparison needs. A list element applied
again by a merge is doubled (siderolabs/talos#12005), so a list cannot be
judged by merging and diffing. Talos 1.14 refuses fields of the v1alpha1
document that its newer documents replace, and a document kind may validate
with one Talos minor and be refused by the other. A field set explicitly to
its default is missing from a node's configuration, and would always
differ. JSON 6902 patches are refused by Talos on every configuration of
more than one document, which every machine of both stands had.

## Decision

- **The intent** is a resource of the contract: the owner's patches as YAML
  text, at most one per cluster, at `/clusters/{clusterId}/intent`. It is
  created with POST (Idempotency-Key, 409 when the cluster already has one),
  read, replaced with PUT and If-Match, and deleted. The server sets its id,
  a version (one more for each save that changes the text, never used twice
  for a cluster), the SHA-256 digest of the text, who saved it and when, and
  an etag. A sub-resource with its own address, like a cluster's health,
  gives a Terraform resource a stable id and every operation it needs, and
  an existing intent is adopted by reading that address. A collection with a
  rule of one per cluster would need a filter to adopt and a uniqueness
  error to explain.
- **The hub refuses** these classes and no others: key material anywhere in
  the text; fields whose type holds anything, environments, and the places
  of files, manifests, pods and request headers; fields Talos redacts (on
  the redacted copy they could only ever differ); and names, keys and URLs
  that carry a credential. It also refuses a JSON 6902 patch, a text that is
  not YAML, and a document that is not a Talos configuration document. Free
  text in a typed string field (an argument, a label) is not proven free of
  secrets (Talos's own maintainers declined that promise for their
  redaction): the owner keeps secrets out of the intent and sets them with
  `talosctl`, and only viewers of the cluster read it. The 422 is problem details with the refused parts, each with its
  line, its field path when known, and a reason from an open enum; it never
  carries a value of the text, and a map key that has the form of key
  material is never named.
- **The agent compares**, in the observe mode and with no write call. It
  reads each machine's configuration, removes the secrets from a copy at
  once with the Talos machinery's own redaction, applies the intent to that
  copy with Talos's own patcher, and validates the result locally. For each
  field path the intent names it decides a state:
  - `matches`; for a list, every element the intent names is present;
  - `differs`: the field has another value, or a list lacks an element; a
    list is judged by containment, never by merging and diffing;
  - `absent`: the machine's configuration does not have the field at all;
  - `invalid`: the patched configuration fails validation, or the machine's
    Talos minor does not know the document; decided from the machine's own
    version, not from the agent's machinery. Its message names fields only.
- **What leaves the cluster** is, per machine, the version and digest of
  the intent compared against, the machine's Talos version, the time, and
  per path the document, the path and the state, with the message for
  `invalid`. Never a value, never a path found only on the machine (map
  keys are data), never the text of a diff.
- **The reads** are a cache like machines and health:
  `/clusters/{clusterId}/intent/reports` lists one report per machine (a
  machine not compared yet, or compared against an earlier version, says
  so), `/machines/{machineId}/intent-report` reads one, and
  `/clusters/{clusterId}/intent/paths` lists the intent's paths with the
  number of machines in each state, counted by the hub against the current
  version. All states and reasons are open enums.
- **How the intent reaches the agent and how the reports reach the hub**
  are parts of the agent's link, decided with their implementation.

## Consequences

- An owner sees which machines differ from what they declared, and on what
  path, without any value of a machine's configuration leaving the cluster.
  A difference inside a value the redaction hides cannot be seen; the
  refusal of redacted paths says so at the save.
- The hub keeps the owner's declared intent, which is the hub's own: the
  cluster does not need it, and nothing is added to the cluster. Losing the
  hub loses the intent, which is the owner's to enter again; the reports
  come back from the agent.
- Comparing only reports. Applying the intent is a later step, under a
  mode the owner switches on in the cluster.
- The contract states its 422 with a schema that carries every property of
  the common problem details and the refused parts; the lint names it as
  the one such schema.
- The hub serves the intent from its first merge; until the agent reports
  against it, every machine's report is "not compared" and every path
  counts every machine of the cluster as not compared.
- Which fields Talos redacts is not a list of the hub's: each document of a
  text is loaded with the Talos machinery the hub is built with, redacted
  with its own `RedactSecrets`, and every field whose value changed is
  refused. A secret field of a later Talos is refused once the machinery is
  updated. A field left empty is not redacted by Talos and is not refused;
  it carries nothing.
- Key material: the whole text is scanned before it is parsed, comments
  and what follows `...` included: a PEM block, its base64 in each of the
  three alignments and with whitespace removed, and a bootstrap token are
  refused at their line, and so is a `!!binary` scalar.
- Names, keys and URLs that carry a credential: a URL with any user
  information (a scheme, `://`, then anything up to an `@` before the first
  `/` or whitespace), a query or fragment parameter, a `NAME=value` word or
  comma-separated item, or a
  field whose name contains `key`, `token`, `secret`, `password`,
  `passphrase`, `credential` or `auth` (compared after trimming spaces), or
  a value under a field so named. These are read loosely, never with a
  strict parser, in values, in map keys, kinds and names (anything a
  refusal could repeat), and after every `#` of a line. A map key that is
  named like a secret and is not a plain name is never repeated: the path
  stops at its parent. A kind or a name of that form refuses the whole text,
  and nothing of it is named.
- Only LF and CRLF line ends are accepted: a text with another line break,
  a byte-order mark, a control character or bytes that are not UTF-8 is
  refused as not YAML at that line, so YAML never reads a line or a
  character the scan did not see.
- Refused whatever they hold (`secretField`), by type: every field of the
  pinned machinery whose Go type holds anything (an untyped configuration
  object, an interface) or is an environment, and the typed places of
  files, manifests, pods and request headers. Among them `machine.files`,
  `machine.env`, `machine.pods`, `machine.kubelet.extraConfig`,
  `machine.baseRuntimeSpecOverrides`, registry auth and TLS, the
  control-plane components' `env` and configuration objects, and the Talos
  1.14 documents that take their places. A test walks every document kind
  the machinery registers and fails for such a field that is neither refused
  nor on an allow-list with its reason, and for a registered kind it cannot
  walk. The allow-list holds policies and quantities: admission and audit
  policies, structured authentication, seccomp profiles, resource requests
  and limits; the text rules still apply inside them.
- A refusal never names a map key that has the form of key material, on any
  pass. A kept text that a later hub refuses is listed by its refused parts,
  each marked, and must be replaced.
- A strategic-merge directive (`$patch: delete` and any other key that
  starts with `$`) is refused with its own reason: an intent says what a
  machine has, and containment has no meaning for a removal. YAML anchors
  and aliases and a key given twice are refused as YAML the hub does not
  take, so that every path and line of a refusal is the one written.
- Viewers of a cluster read its intent, its paths and its reports;
  operators of the cluster create, replace and delete it, as they rename
  the cluster. While the agent only compares, an intent changes nothing in
  a cluster.

Later: 2026-11-25. How the intent reaches the agent and how the reports
reach the hub is [ADR-0059](0059-intent-over-the-link.md).

Later: 2026-11-26. Measured on the output of `talosctl gen config` for
Talos 1.13 and 1.14 and on the patches owners write, the name rule refused
34 ordinary settings (`authorization-mode`, `anonymous-auth: "false"`,
`kernel.keys.maxkeys`, a disk encryption key's `slot`, a key size, a keyless
image rule) and 7 lines of the generated documentation comments (a link
after a sentence that names a key). A name is still searched whole, in lower
case and without format characters (also in a NAME=value), for a secret
word anywhere; in a plain
name, `authorization`, `authorize`, `authorized` or `authentication`
followed by `mode`, `config`, `webhook`, `policy`, `kubeconfig`, `always` or
`node`, between the start or a separator and the end or a separator, is
taken out first, and nothing else is. Under a name of a secret these values
pass, as they are not the form of a credential: a YAML boolean at a field,
and the text exactly `true` or `false` there, in a comment or in a
NAME=value (whose value runs on to the next item with an `=`), a duration of at most four descending
terms of at most five digits each with a fraction of at most five, an
absolute path in lower case under a root of the system, a
number of a kernel parameter, and the Talos fields named so that hold a
structure or a number, listed in the code and checked against the
machinery by a test. In a comment, the `:` of `http://` and `https://` is a
URL's, and a harmless value after a name passes. A save checks its text
before its transaction, and a read of the paths after its own; the verdict
of each text is kept for the life of the process by the text's own digest,
bounded by number and by bytes, so a hub built with another Talos machinery
judges every stored text again on its first read.

Later: 2026-11-26. A value that Talos's merge takes whole (a field it
replaces instead of merging into, or the value of an `extraArgs` key) is
judged by equality, not by its elements: see the later note of
[ADR-0059](0059-intent-over-the-link.md).

Later: 2026-11-26. Which fields Talos redacts is what the machinery the
hub is built with redacts, so a hub built with a later Talos may refuse a
stored text an earlier one kept. Such a text loses nothing silently, and
nothing of it is served to any reader, whatever rule refuses it (a
redacted field, a tag of its own, the probe budget, or any rule added
later): the text is then no longer readable through the API, and the
paths read lists its refused parts (`refused: redactedPath`, the
document and path, never a value) and nothing else; the intent's read
carries `refused` with those parts instead of `patches` and `digest` (an
unkeyed hash of the text would let a reader confirm a guessed value; the
etag is random, drawn at each save, and stays), and the owner replaces it
with the etag (the same text again is refused); the link
answers the agent `None` and gives nothing of it (a link without a judge of
the text gives none, and the hub does not start one; the warning is logged
once per text); no report stands against it, every machine counting as not
compared, and the reports kept against it are deleted when it is replaced.
An outdated report shows no states and no digest: the text it was made against is
no longer held, so the hub cannot judge it. The record of an
`Idempotency-Key` keeps the answer of a create without its text: a replay
takes the text from its own request, and is refused when the hub refuses
that text now (records written before this kept the text; they expire
after 24 hours). The console shows the refused part with its reason, and
its editor starts empty for such a text. An empty value at a field Talos
redacts is refused at save as that field: Talos's redaction skips an empty
value and its merge skips it too, so it says nothing an owner can mean;
the hub finds such places by filling each empty value with a probe and
redacting again, and a text whose empty values of other types it cannot
tell apart within 64 loads in all is refused as a limit, the reading
stopping there. A tag other than YAML's standard ones is refused as not
YAML. Tests give the check a later machinery's redaction as an input.

Later: 2026-11-27. Every saved version of the text is kept, the newest 100
per cluster, and read through the API without a way to change it; a kept
text this hub refuses is read like the intent, without text and digest
([ADR-0075](0075-intent-versions.md)).

Later: 2026-11-27. The text becomes optional and the intent gains targeted
layers for a role, node labels or one machine, each a resource of its own;
every write of a layer gives the intent its next version
([ADR-0076](0076-targeted-intent-layers.md)).

Later: 2026-12-03. A CRI fragment (`CRICustomizationConfig` content) is no
longer refused whatever it holds: it is admitted when it sets only reviewed
keys, typed: [ADR-0099](0099-cri-fragment-keys.md).

Later: 2026-12-03. The refusal classes are narrowed to the cluster's own
secrets: fields Talos redacts, the registry credential documents and
private keys; free-form fields are stored as written, and only operators
and admins of the cluster read the text ([ADR-0101](0101-owner-text.md)).
