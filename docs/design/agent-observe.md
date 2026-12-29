# What the agent observes, and what may leave the cluster

The agent reads its cluster with an `os:admin` credential
([ADR-0012](../adr/0012-agent-holds-os-admin.md)), so it sees every secret
the cluster has. This page says what it reads, how each value is decided
before it may leave, and which test fails when a control is removed. The
decisions are [ADR-0015](../adr/0015-allow-list-and-digests.md),
[ADR-0018](../adr/0018-allow-list-from-machinery-types.md) and, for what was
fixed while building it, [ADR-0025](../adr/0025-agent-observation.md).

Not on this page: the link to the hub, which is on
[the link protocol](README-link-protocol.md). The observation hands the link a `Snapshot` through the `Sink` interface
and sends nothing by itself.

## Where the code is

| Package | What it does |
|---|---|
| `internal/agent/allowlist` | The walk over the Talos configuration types, the rules that classify a path, the forms a clear value must have, and the committed lists in `data/` |
| `internal/agent/allowlist/gen`, `tools/allowlist-gen` | Generate the list of a Talos line from that line's Talos machinery |
| `internal/agent/observe` | The reads from the Talos API, the pipeline for the machine configuration, the digest key and its Secret, the `Snapshot` |

## What is read

All through the Talos API at the address in the credential file (in a pod:
`talos.default`, with the credential the cluster issues and mounts at
`/var/run/secrets/talos.dev/config`). The file is read for each pass and
never written; a pass opens a client, reads and closes it, so a renewed
certificate is picked up by the next pass. Beside `talos.default` the
client dials the API servers' addresses the agent learned from Talos,
and spreads its calls over every endpoint that answers, so that it
reaches Talos while the cluster's DNS is down; they are kept in memory and
never sent
([ADR-0119](../adr/0119-talos-without-cluster-dns.md)).

| What | Call | In the snapshot as |
|---|---|---|
| The machines of the cluster | resource `Members` | `talos/member` |
| What each machine runs | `Version` | `talos/version` |
| The release of its running kernel | `Read` of the one file `/proc/sys/kernel/osrelease` (needs `os:admin`; a test holds the agent to that path) | field `kernel` of `talos/version`, to a hub that takes it |
| When it booted | `SystemStat`, its `boot_time` only | field `bootTime` of `talos/machine-status`, to a hub that takes it |
| Its stage and what keeps it from ready | resource `MachineStatus` | `talos/machine-status` |
| Its services and their health | `ServiceList` | `talos/service` |
| etcd members, on control plane machines | `EtcdMemberList` | `talos/etcd-member` |
| Its machine configuration | resource `MachineConfig` (needs `os:admin`) | one `config/<kind>` object per document |
| The API servers' addresses, by the learner of each pod while the agent has not stopped, never from the members | resource `Endpoints` `kube-apiserver` in the namespace `controlplane`, read by that id (the test of Talos reads pins it), its addresses only | nothing: they only say where Talos is reached |
| The settings the manage mode may change, from the same configuration | none of its own | one `settings/<kind>` object per document that has any, each field with its kind ([ADR-0084](../adr/0084-cluster-settings.md)) |
| The node IP a machine is named by | resource `NodeIPs` `kubelet`, its addresses only | nothing of its own: it chooses the member's address (below) |
| Its static pods' status, never the static pods | resource `StaticPodStatuses` | `talos/static-pod` |
| The kubelet's image, on Talos 1.14, never its spec | resource `KubeletStatuses` | `talos/kubelet-status` |
| What etcd says of itself, on control planes, never the errors' text | `EtcdStatus` | `talos/etcd-status` |
| The Deployments and DaemonSets of `kube-system` | Kubernetes `list` as a Table, without the objects | `kube/deployment`, `kube/daemonset` |
| A machine's keys, only while the intent has a layer that names its machine by keys | resources `HostnameStatus`, `LinkStatus` (physical links' permanent or hardware address) and `SystemInformation` (its serial only) | nothing: matched in the agent; the hub hears which machines' addresses matched |

Nothing else is called. The observe code has no call that changes a
machine, and one call that writes to Kubernetes: filling its own, empty
digest key Secret (below). Outside it, the agent updates its Lease and the
Secret of its link identity (`internal/agent/kube`), each by name under its
own Role. The manage mode is another image, built with the tag `manage`,
and is described in [the agent](../manage.md); only that build also reads
the pods disruption budgets hold and the pods a drain cannot move
(`kube/drain-hold`, `kube/pinned-pod`).

A pass has limits of its own. All reads of one machine share a deadline
(30 seconds unless the collector is told otherwise), so a machine that
accepts a call and never answers costs that long and no other machine its
turn: sixteen machines are read side by side, so a pass costs at most one
deadline for the member list and one for every sixteen machines, beside the
lists read from Kubernetes. About 64 machines that do not answer at once
make a pass of two minutes again, and the hub shows the cluster stale. One configuration is decoded at a time, for
the memory it takes. One pass reads at most 1,024 machines (the package's default;
the shipped agent asks for at most 256, the most the hub takes of one
view: `internal/agent/run`), 256 services and 64 etcd
members per machine, and a configuration of at most 8 MiB; what is over a
limit is not in the snapshot, and a problem (`too-many`, `too-large`) says
so. A pass that is called off gives no snapshot at all. What was read is
joined in the order of the members, so the snapshot of a cluster that did
not change is the same, whichever machine answered first.

## A value has three possible forms

- **clear**: the text of the value. Only for a path on the allow-list, and
  only when the value has the form the list names for that path.
- **digest**: HMAC-SHA256 of the value under the cluster's digest key, with
  the key's generation. The default for everything.
- **withheld**: the field is set, and nothing derived from it is carried,
  not even a digest. For every field that the Talos machinery's own
  redaction changes: the secrets Talos itself defines.

The zero value is none of the three, so a value that was never decided is
not in clear.

## The pipeline for the machine configuration

In this order, in `observe.ConfigObjects`:

1. **Decode** with the Talos machinery, strictly. A configuration that this
   build cannot decode (a machine newer than the agent, for example) sends
   nothing of itself: the snapshot carries the problem
   `config-not-understood`. The machinery's error is dropped, because it
   quotes the lines it could not read.
2. **Redact** with the machinery's `RedactSecrets`. Each field is compared
   before and after: one that the redaction changed, added or removed is
   **withheld**. The pipeline does not look for a replacement text.
3. **Allow-list.** Each remaining leaf is looked up by document kind and
   path in the list of the machine's Talos line. It is **clear** when the
   entry says so and the value has the entry's form.
4. **Digest** in every other case: no entry, a digest entry, a value that
   does not have the form, a machine whose Talos line has no list.

A free-form subtree (kubelet `extraConfig`, an audit policy, a static pod)
is one value: one digest for all of it. The key of a map entry is the
owner's text; it appears in a field's path as a digest, `{#...}`. The one
exception is the named rows below: there a key in its form appears as
itself, `{=...}`, to a hub whose session says it takes it.

The digest covers the document kind and the path as well as the value.
Equal values at the same place on two machines have the same digest, so
machines can be grouped; equal values at different places have not, so a
password used twice does not show.

## The allow-list

One list per supported Talos line, committed in
`internal/agent/allowlist/data/`: every leaf path of every document kind
that line's Talos machinery registers (746 paths for v1.13.12, 1,098 for
v1.14.5, the keys of maps counted as paths of their own).

A path is classified by rules, in this order:

1. **By its Go type alone.** Booleans, numbers and durations are clear. So
   is a type of an integer kind that writes itself as text: an enumeration,
   whose text comes from code. A type that writes itself in any other way is
   classified by name in a table in `rules.go`: clear only for addresses,
   subnets, hardware addresses, port ranges and sizes, which are parsed
   again before they are sent; a digest for URLs, expressions, arguments and
   certificates. **A self-writing type that is not in the table stops the
   generator.**
2. **Strings are digests**, unless the path is on the reviewed list,
   `data/reviewed.tsv` (272 entries: the kind and name of each document,
   image references, a few words of fixed sets, addresses and subnets that
   Talos keeps as strings). A reviewed path also names a form.
3. **Everything else is a digest**: bytes, free-form subtrees, map keys
   other than the named rows.

The forms of reviewed strings:

| Form | What passes |
|---|---|
| `kind` | a document kind that the Talos machinery registers, and nothing else |
| `apiversion` | `v1alpha1`, and nothing else |
| `name` | at most 63 lower-case letters, digits, `-`, `.` and `_` |
| `keyword` | one of a closed list of words that Talos defines (`controlplane`, `nftables`, `flannel`, ...) |
| `image` | an image reference with a registry host |
| `ip`, `cidr` | an address, a subnet; parsed, and printed from the parsed value |
| `kernelparam` | parts of lower-case letters, digits, `_`, `-` and `:`, joined by `.` or `/`, at most 253 characters |
| `registryhost` | `*`, or a host name in its strict DNS form with an optional port |

### The named rows

Six paths may carry owner text in clear that the rules below would refuse,
each only in its own form, and fixed in code (`namedRows` in `rules.go`),
not on the reviewed list:

- the keys of `machine.sysctls`, `machine.sysfs` and of the `params` of
  `SysctlConfig` and `SysfsConfig`, as `kernelparam`. They name kernel
  parameters, paths under `/proc/sys` and `/sys`. Talos does not redact
  them; a parameter that holds a secret (the TCP Fast Open key) holds it in
  its value, which stays a digest;
- the name of a `RegistryMirrorConfig` and the keys of
  `machine.registries.mirrors`, as `registryhost`: the first part of an
  image reference, which leaves in clear with every image. The mirror's
  endpoints stay digests.

The agent sends them in clear only to a hub whose session says it takes
them; a hub of an earlier release would refuse the chunk, and is sent their
digests. The names of `RegistryAuthConfig` and `RegistryTLSConfig` stay
digests: those documents may carry a secret.

The fields that select a document's type are closed in this way because
Talos does not check all of them: the `version` of the legacy document can
hold any text on a running machine. It is in clear only as `v1alpha1`. A
document with another `apiVersion` or `kind` is not loaded, and then nothing
of the configuration is sent.

### What the reviewed list can never hold

No test can tell a well-chosen row of the reviewed list from a badly chosen
one, so the list has a fixed part that it cannot grow past (`NeverClear` in
`rules.go`). The generator stops at such a row, and a committed list that
holds one does not load, which leaves that Talos line with digests only:

- nothing under a map, keys included, but the named rows;
- no path that names a host name, an argument, a command, the environment,
  a file or its content, a manifest, a patch, a URL, an endpoint, a
  certificate or key, a credential, a label, an annotation or a taint; nor
  the cluster's name or identifier;
- the name of a registry's credentials or TLS document (a host name) and
  of an `EtcFileConfig` (a file name);
- each form only where it belongs: `name` is the name of a document and
  never of something inside one, `image` is a field called `image`, `kind`
  and `apiversion` are the selecting fields, `kernelparam` and
  `registryhost` are the named rows'.

Inside these rules a row is still right only because someone read what the
field holds. `TestCommittedLists` therefore pins the sha256 of
`reviewed.tsv`: a change of the list fails until the sum is replaced in the
same change, where a reviewer sees it.

### What this does not hide

- **A document's name, an image reference, an address, a kernel
  parameter's name and a registry's host are sent as they are.** A reviewed
  path or a named row sends whatever has its form. Someone who names a
  volume `hunter2` has sent that name, and a secret written as the tag of an
  image reference leaves with the reference. The fields were chosen because
  they are structural; a name is still the owner's text.
- **A secret that Talos does not treat as one is a digest, not withheld.**
  "Withheld" covers what the machinery's redaction changes. The URL of a
  `SideroLinkConfig` (it can carry a join token), a registry mirror URL, a
  KMS endpoint and the cluster's identifier are not redacted by Talos; they
  leave as keyed digests, like every other value. The digest key never
  leaves the cluster, so the digest tells equal from different and nothing
  else.
- **Existence and position.** The hub sees which paths are set, how long
  lists are, and that a value changed.
- **Equality inside one cluster.** Two machines with the same value at the
  same path have the same digest. That is the purpose.
- **A certificate that shares a leaf with its key is withheld with it.** The
  machinery keeps a certificate and its key as one value, so the public
  certificate of a CA is not shown either.

## The digest key

- 32 random bytes, generated by the agent in the cluster, with a random
  16-character generation name that is not derived from the key.
- Kept in one Secret of the agent's namespace. The attach manifest creates
  the Secret empty; the agent fills it once; detach removes it. That is
  done by attach and detach, not by this package: see "What attach and
  detach owe" below.
- The agent never creates, replaces or deletes the Secret, and never
  overwrites a key. It refuses a missing Secret, half a key, a key of the
  wrong size and a Secret that holds anything else.
- Two agents starting together agree on one key: the update names the
  version that was read, the API server refuses the second one, and the
  loser reads the winner's key.
- Every digest carries the generation. Digests of two generations cannot be
  compared, and the hub must not try.
- The key has no path into a snapshot: its type has no method that returns
  the bytes, and it prints as its generation, with every verb, as a pointer
  and as a copy of the value.
- A request for the Secret times out after 30 seconds.

### What attach and detach owe

The agent of the observe mode creates nothing in a cluster (the manage
mode's image creates Events, under a Role of its own), and refuses a missing
Secret instead of making one: an agent that could create its Secret would create it again
after a detach that left the agent running for a moment. That puts three
things outside this package, and all three are built:

- the attach manifest creates the empty Secret, a Role that allows `get` and
  `update` on that one Secret by name and nothing else, and its RoleBinding;
- all three are in the published [attach inventory](../attach.md);
- `make stand-check` and `make stand-e2e` find none of them after detach
  ([how this is checked](../attach.md)).

Without a key there is no snapshot.

## What Talos reports about itself

Versions, service states and stages are not the configuration, but the same
rule holds: a text is clear only in the form expected at its place (a
version as Talos prints its own, the name of a service, one short word), and
a digest otherwise. Health messages and the reasons of unmet conditions are
sentences and always digests. An error of a read enters a snapshot as a code
(`read-failed`, `permission-denied`), never as its text.

**A host name leaves in clear only in the form of a DNS name.** The
`hostname` of a member and of an etcd member, as Talos reports it, is sent
in clear when it has the strict form of a DNS name: labels of lower-case
letters, digits and inner `-`, each of 1 to 63 characters, joined by dots,
at most 253 characters in all, no trailing dot, and a last label that is
not all digits (so that a name never has the form of another machine's
address). Any other text is a digest: a host name is the owner's text,
and the form leaves no room for a sentence, a URL, a PEM block or a
key=value pair, though a token of lower-case letters and digits would fit.
The hub holds a clear host name to the same form and refuses a report that
holds other text there. An agent sends it in clear only to a hub whose
session says it takes it; an older hub is sent its digest. The member's id (the
node name) is a digest, and in the configuration a host name is a digest
too ([ADR-0094](../adr/0094-member-host-names-in-clear.md)). A machine is
named by its host name and read at its node IP, the address Talos gives the kubelet and Kubernetes shows as
the node's `InternalIP` (the resource `NodeIPs.kubernetes.talos.dev`, read
at the member's first address), when that is one of the addresses the
member's object sends in clear; otherwise by the first of its addresses
that has no zone. An answer that names only addresses the member does not
have is another machine's (a virtual IP that moved): the member's next
address is asked then, and one that does not answer names the member. When
another machine answers at every address, the member is shown with the
problems of one that does not answer and nothing is read there. A
read that fails keeps the node IP of the last read
that answered, held in the agent's memory by member id. A second member at
an address already named sends no member object (the hub refuses a machine
with two): the problem `too-many` of the kind member stands at that machine
([ADR-0068](../adr/0068-machine-named-by-node-ip.md)). **An address
with a zone is a digest** and is never the address a machine is read at:
the zone is free text. A member without such an address is not in the snapshot, and the
problem `no-usable-address` says that one is missing.

Discovery forgets a machine that is gone for half an hour while its Node
stays, and the list is then made from the Nodes
([ADR-0180](../adr/0180-machines-listed-without-talos-discovery.md)). The
machines discovery still names keep the host name and the addresses it
gives them (`TestAGoneMachineDoesNotRenameTheOthers`), only in a list that
comes with an error, which the apply and upgrade engines refuse, and never
a role.

## Controls and their tests

Each test was seen failing once with the control removed.

| Control | Test | Seen red by |
|---|---|---|
| No free text and no secret leaves the pipeline, for each Talos line | `TestMarkers`: a configuration from `talosctl gen config` of the line and one from the machinery, a document of every kind added, a distinct marker in every place the types take a string (401 to 744 markers per configuration); the output is searched as bytes for every marker, for PEM blocks and for the value of every field the machinery redacts, and every such field must be withheld | a pipeline that sends every value in clear; a pipeline that skips `RedactSecrets`; while it was being built, a `keyword` form that took any word |
| The checks of that test can fail | `TestMarkerChecksSeeLeaks` runs them on both broken pipelines in every run | - |
| The fields that select a document's type are in clear only with the values Talos knows | the selector check in `TestMarkers`, which plants the legacy `version` like any other field; `TestSelectorFields` | an `apiversion` form that took any word |
| The reviewed list cannot hold a path of the fixed "never" rules, and does not change unread | `TestReviewedRefuses`; the pinned sha256 in `TestCommittedLists`; the generator | host name, cluster name, environment and file path rows added to the list; a row added without the new sum |
| No host name out of the form of a DNS name and no zone of an address in clear; a member without a usable address is a problem | `TestCollectMembers`, `TestCollectSendsAHostNameInClearOnlyInForm`; in the hub, `TestWhatAChunkMayNotCarry` | host names by the looser form of names; host names always in clear; zones allowed |
| A configuration's host name, as Talos reports it of the member, is the one marker that leaves, only in the form of a DNS name, and only at the `hostname` of a member and an etcd member | `TestTheHostNameIsTheOneExceptionOfTheMarkers` | host names always in clear |
| A member is named by its node IP when that is one of its own addresses without a zone, by its first address otherwise; nothing of a node IP that is not the member's leaves | `TestCollectNamesAMachineByItsNodeIP`, `TestCollectNamesOnlyBySentAddresses` | the node IP not read; a node IP taken that is not the member's, has a zone, or is past the sent addresses |
| A machine that is gone is not shown with the answers of the one that took its address: a member whose address another machine answers at is asked at its next address, and keeps its name when none answers | `TestADeadHolderOfTheVirtualIPIsNotShownAlive`, `TestAskNodeIP` | the member named by its first address whoever answers there |
| A failed node IP read does not rename a machine; a kept node IP is used only while the member has it, forgotten when the member leaves the list, kept when the list cannot be read; the read has a quarter of the machine's deadline | `TestAMachineKeepsItsNameWhenItsNodeIPCannotBeRead`, `TestTheKeptNodeIPs`, `TestASlowNodeIPLeavesTheMachineItsDeadline` | the kept node IP not used; used without the member's addresses; never forgotten; forgotten on a failed list; the whole deadline |
| Two members at one address: one machine, one member object, the problem `too-many` of the kind member there; the hub takes the snapshot whole | `TestTwoMembersAtOneNodeIP`, `TestTheHubTakesTwoMembersAtOneAddress` | the second member read at its first address; a second member object |
| A list that misses machines says `members-partial`, and the hub keeps the machines it knew; `read-failed` goes with a whole list where a machine did not say its role | `TestCollectSaysAListThatMissesMachines`, `TestAPartialListIsNoMachineLeaving` | the list told as `read-failed`; the code not read by the hub |
| One silent machine does not hold a pass; answers are bounded | `TestCollectLimits` | no deadline per machine (the test does not end) |
| Ten machines that do not answer do not make a pass longer than the hub waits; the snapshot does not depend on who answers first | `TestARackThatDoesNotAnswerLeavesTheOthersSeen`, `TestASnapshotDoesNotDependOnWhoAnswersFirst` | the machines read one after another; joined as they end |
| Text of an allowed form leaves only at paths the list allows | `TestShapedMarkers` | - |
| Every path that can hold text got a marker | the coverage check in `TestMarkers` | a planter that skipped self-reading lists |
| A new or changed path is noticed | `make allowlist-check` for both lines; `TestCommittedListMatchesLinkedMachinery` for the newest | a path deleted from a committed list; a self-writing type removed from the table |
| The lists are consistent | `TestCommittedLists`: no clear string outside the reviewed list, no free-form subtree in clear, the two lines agree on shared paths | - |
| The observe code makes no write call | `TestObserveMakesNoWriteCall`, on this package and the packages of this module it imports. Five lists, and anything outside its list fails: every import; every use of a function of a watched package (the Talos client, the resource API, gRPC, client-go, `net`, `net/http`, `os`, `os/exec`), read calls only; every interface with methods that this module declares, with its exact methods, none without a name; every call of an interface method and every type assertion to an interface. A method called by name through reflection is refused. The Secret update must be used once, in `keystore.go` | a planted `Reboot`; a second Secret update; a `Reboot`, a `Reset` and a Secret `Delete` behind interfaces declared in the package and behind a type assertion |
| What the agent takes from where it runs (`internal/agent/form`, its form `pod`) writes nothing | `TestTheFormsMakeNoWriteCall`: the same lists, a few entries of the forms' own, from the forms' roots. It skips `kube` and `linkclient`; every name of theirs a form uses must be listed, by the package using it. `TestObserveMakesNoWriteCall`'s root skips nothing | an identity saved and a Lease's terms run from a form, and from observe |
| That check can fail | `TestNoWriteCheckSeesWrites` on `testdata/writes` (direct calls), `TestNoWriteCheckSeesIndirectWrites` on `testdata/sneaks` (interfaces, assertions, reflection, an unlisted package), `TestTheFormsCheckSeesWritesThroughWhatItSkips` on `testdata/formwrites` | - |
| Talos is reached through the API servers' learned addresses beside the credential's own endpoint; none learned leaves the client as it was; only the `kube-apiserver` endpoint resource is a source, never the members, and no other id of it is read; at most 32 dialable addresses; a failed or empty read keeps the set; every pod learns on its timer, Lease or not, each read bounded; a stopped agent's learner reads nothing; a learned address serving a certificate of another CA, or of the CA for another address, is refused; every Talos client of both builds is given the set | `TestTheClientDialsTheContextsEndpointAndTheLearnedOnes`, `TestALearnedAddressServesWhenTheNameCannotBeResolved` (a TLS server for 127.0.0.1 answers through a learned address while the credential's name cannot be resolved), `TestALearnedAddressIsVerified`, `TestLearnTakesOnlyTheAPIServersAddresses`, `TestTheLearnedSetIsBoundedAndNeverEmptied`, `TestTheLearnerReadsOnItsTimer`, `TestAStoppedAgentMakesNoLearnerRead`, `TestTheLearnersReadIsBounded`, `TestTheTalosTypeCheckSeesForbiddenReads` (a read of the `discovery` id), `TestAPodLearnsWithoutTheLease`, `TestEveryTalosClientDialsTheLearnedAddresses` and `TestTheLearnerFollowsTheAgent` (cmd/minosd-agent) | no override passed; a member's address learned; the set emptied on a failed or empty read; the learning started only with the Lease; a pod's life not waiting for its learner; a learner that reads once, reads while stopped or reads unbounded; certificate checks switched off; a client opened with nil |
| The key store refuses what it cannot be sure of | `TestSecretKeyStore` | - |
| A failed read, an undecodable configuration and a panic send nothing of the configuration | `TestCollectFailsClosed` | - |
| All of it on real machines | `make stand-test` (below) | the pipeline that sends every value in clear |

### The stand test

`make stand-test` is not part of `make check`: it needs two local Talos
clusters in Docker, v1.13 and v1.14, and their `talosconfig` and
`kubeconfig` files under `$(STAND_DIR)/<name>/`. From the host it:

- makes a namespace and an empty Secret, and gets the digest key through
  the real API server, including the refused stale update;
- collects a snapshot of each stand and holds it to the checks of the
  marker test;
- plants markers with `talosctl patch machineconfig --mode=no-reboot` (a
  `StaticHostConfig` document on both lines, and a node annotation in the
  legacy document on v1.13), collects again, and requires the markers'
  digests in the snapshot and the markers nowhere;
- removes the patch and the namespace, and requires the configuration
  objects to be what they were.

`talosctl patch` rewrites a machine's stored configuration without its
comments. That is the tool's behaviour, and it stays after the test.

The test refuses a stand whose name does not start with `minosd`, and names
the context on every call: `<name>` in the `talosconfig` file for `talosctl`
and for the Talos client, `admin@<name>` in the `kubeconfig` file. A file
that does not hold that context gives no client. A run that was killed
leaves the test's host entry and namespace behind; the next run removes
both, which are its own by address and by name, before it compares
anything. A leftover node annotation on the v1.13 stand is not recognised:
the test then plants none and still passes.

## Limits

- **A machine newer than the agent's Talos machinery** may have a
  configuration the agent cannot decode. Nothing of it is sent, and the
  machine's other data is. There is no fallback that reads the raw text.
- **A Talos line without a list** (older than 1.13, newer than 1.14) has its
  configuration sent as digests and withheld fields only.
- **The observe build reads two things of Kubernetes**: the Nodes' names
  and internal addresses, when Talos discovery does not name every machine
  ([ADR-0180](../adr/0180-machines-listed-without-talos-discovery.md)), and the
  Deployments and DaemonSets of `kube-system`, as Tables without the
  objects (name, ready and desired counts, images;
  [ADR-0063](../adr/0063-system-components.md)). Node
  conditions are not in the snapshot. The kubelet's image reference is, as
  part of the configuration, and on Talos 1.14 from Talos's kubelet status.
- **Deltas are not computed here.** A snapshot is the whole view.
- **The marker test ends at the `Snapshot`.** That no marker is in the bytes
  the link sends, its error texts and its log lines included, has to be
  shown where the link turns a snapshot into its messages. Until that test
  exists, "no marker in the agent's outbound traffic" is shown for the
  snapshot only.
- **The digest key Secret, its Role and their removal on detach are not in
  this package.** See "What attach and detach owe".
- **The no-write test does not see** a value handed to a function of a
  listed, unwatched package that calls the value's methods itself (as
  `io.Copy` calls `Write`), nor code reached through `unsafe` or a linker
  directive. The package does neither, and `io` and `unsafe` are not on its
  list of imports.
- **A host name out of the form of a DNS name** (upper case, an
  underscore) leaves as a digest: the machine is then shown by its
  address. A host name in that form leaves whatever it says, a short
  token of lower-case letters and digits included.
- **`make test` and `make race` download `talosctl` of both lines** (about 100 MB each),
  once, into `.tools/`, checked against the releases' sha256 sums.
