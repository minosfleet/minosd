# How minosd works

minosd is a hub for Kubernetes clusters that run on Talos Linux. It is
built for Talos Linux and is not affiliated with Sidero Labs.

This page is for the person who runs the clusters. It says what the hub is
to a cluster, what leaves a cluster and what never does, what detach
leaves, and what the hub keeps. Each statement, or the list it ends, says
whether it is **built** (in the code, with a test) or **decided** (an
accepted decision in [docs/adr](adr/README.md) that is not built yet).

## The hub is a layer over your clusters

- **Your cluster is the truth about itself.** The hub shows what the
  cluster reports. It is never the place where the cluster's identity,
  configuration or secrets live.
- **The hub is never a hop your cluster needs.** It is not the Kubernetes
  API endpoint, not the way to reach `talosctl` or `kubectl`, not a key
  server and not a discovery service. Your own `talosconfig` and
  `kubeconfig` keep working before, during and after attach. *Decided*
  ([ADR-0003](adr/0003-a-layer-over-the-clusters.md)).
- **The hub observes, unless the owner lets it manage.** It shows
  clusters, machines, versions, health and changes over time, and compares
  the machines with the owner's intent. It applies a configuration only to
  a cluster whose owner switched the agent to the manage mode in the
  cluster, and only when asked through the API. In that mode it also
  upgrades Talos when asked (an upgrade request: machines drained and
  rebooted one at a time), upgrades Kubernetes when asked (an upgrade
  request of kind kubernetes: the control planes' static pods, the
  kube-proxy field and every kubelet moved to a newer version of the same
  or the next minor, never a lower one, restarting them and draining
  nodes; the agent takes only images of the upstream repositories whose
  tag names a digest signed by the Kubernetes release (registry.k8s.io) or Sidero Labs (the kubelet)) and
  updates its agent to an image this project's release signed. Whoever
  controls the hub can then do all of this. It creates no cluster.
  *Built* ([the agent](agent.md#the-manage-mode),
  [ADR-0066](adr/0066-agent-apply-engine.md),
  [ADR-0067](adr/0067-apply-requests.md)); the manage mode is
  experimental ([limits](limits.md#the-manage-mode-experimental)).
- **If the hub disappears, the clusters do not notice.** Everything they
  run keeps running, and you manage them with `talosctl` and `kubectl` as
  before. What you lose is the hub's own view and records (see
  [What the hub keeps](#what-the-hub-keeps)). *Decided*
  ([ADR-0003](adr/0003-a-layer-over-the-clusters.md)).

## The agent

Attaching a cluster puts one agent, `minosd-agent`, into it, in its own
namespace. You attach with `minosctl attach`, which writes the files and,
with `--apply`, applies them itself through the Kubernetes and Talos APIs
with your kubeconfig and talosconfig, after it printed its plan and you
said yes; it does not talk to the hub. *Built*
([ADR-0072](adr/0072-minosctl-talks-to-the-apis-itself.md)). The full list of what attach adds, and
what detach removes, is [the attach inventory](attach.md).

The agent's command and its image are built ([the agent](agent.md)), and
each release publishes them (`ghcr.io/minosfleet/minosd-agent` and
`ghcr.io/minosfleet/minosd-agent-manage`): `minosctl attach`, with or
without `--apply`, needs an `--agent-image` pinned by digest, the
release's or one you built and pushed yourself. The agent was
run against the hub's link listener in tests, and in a cluster by the
stand tests: `make stand-e2e` on two stands of two virtual machines each
(one control plane, one worker), and on a cluster made for the run,
started by hand in CI ([the stand test in CI](design/stand-ci.md));
`make stand-faults` restarts the agent's pod and stops the hub on a stand
([faults on a stand](design/faults-stand.md)); `make stand-wipe` loses
the hub's store and attaches the cluster to a new hub
([how this is checked](attach.md#how-this-is-checked)).

- **The agent dials out to the hub.** The hub never connects to a cluster
  and never speaks the Talos API itself. Besides enrolling and renewing its
  certificate, the agent calls the hub over HTTPS for: hello, a snapshot
  sent in chunks, and leave; reading the intent and reporting the
  comparison with it; and, in the manage mode only, asking for an apply
  request, reporting its progress, and waiting for the hub's word that
  one was made or canceled. Every call is the agent's; the hub only
  answers. *Built*
  ([ADR-0017](adr/0017-agent-link.md),
  [ADR-0038](adr/0038-enrolment-and-sessions.md),
  [ADR-0039](adr/0039-snapshot-commits.md),
  [ADR-0047](adr/0047-agent-goodbye.md),
  [ADR-0059](adr/0059-intent-over-the-link.md),
  [ADR-0067](adr/0067-apply-requests.md),
  [ADR-0086](adr/0086-apply-word.md)). Deltas and heartbeats are not
  built: each report is a whole snapshot.
- **In the observe mode, the default, the agent cannot be made to change
  the cluster.** Its image is built without the code that applies a
  configuration, and refuses the manage mode; nothing the hub says can
  make it change a machine, even a hub that someone has taken over. Its
  one write is filling its own, empty digest key Secret, once; a test
  reads that code and fails on any other write call. *Built*
  ([the agent](agent.md#what-it-may-do),
  [ADR-0025](adr/0025-agent-observation.md),
  [what the agent observes](design/agent-observe.md)).
- **In the manage mode the agent applies the intent when the hub asks.**
  Only the owner switches it on, in the cluster: a second image of the
  agent and a Role that lets it record Events. The agent then also asks
  the hub for apply requests of its cluster and reports how each went;
  it applies only the version of the intent the request names, to the
  fields it may change, one machine at a time in Talos's try mode behind
  health gates. Whoever controls the hub can then change the cluster's
  configuration within those fields; the owner takes that back with
  `minosctl manage off`, also when the hub is gone. *Built*, experimental
  ([the agent's manage mode](agent.md#the-manage-mode),
  [ADR-0067](adr/0067-apply-requests.md)). What else the agent
  keeps in its own namespace is listed in [the attach inventory](attach.md).
- **First contact uses a join token.** The token is single use and
  short-lived. The agent makes its own key in the cluster and sends only a
  certificate request; the hub answers with a short-lived certificate for
  that one cluster, and renews it only over the link itself. The agent
  trusts only the hub's certificate authority given at attach, not the
  system's. *Built* ([ADR-0017](adr/0017-agent-link.md),
  [ADR-0038](adr/0038-enrolment-and-sessions.md),
  [ADR-0040](adr/0040-agent-process.md)).

## The agent's Talos credential never leaves the cluster

The agent reads the cluster with the stock Talos feature "Talos API access
from Kubernetes": the cluster itself issues a Talos certificate to the
agent's service account and renews it. *Built* in attach: it switches the
feature on and asks Talos for the certificate, and `make stand-check` sees
Talos issue it into the Secret below ([the attach inventory](attach.md)).
The agent reads with it ([the agent](agent.md)); `make stand-e2e` sees
it do so on a stand. The list below is *decided*, and *built* where it says so.

- The role is `os:admin`, because only that role can read the machine
  configuration, from which the versions and the changes are read.
- The certificate lives six hours and is renewed when about an hour is
  left. Both numbers are fixed in Talos.
- The certificate and its key stay in the cluster: in the Secret
  `minosd-system/minosd-agent-talos-secrets`, which Talos creates and
  renews, and in the agent's pod, which mounts it. They are in no message
  to the hub; the link has no field for them. Whoever can read Secrets in
  `minosd-system` can copy an `os:admin` credential, so grant that as you
  would grant `os:admin` itself
  ([the attach inventory](attach.md#what-stays-and-why)).
- What the agent may do with `os:admin` is held by its code, which you
  install at a version pinned by digest. In the observe mode the hub cannot
  change the agent's image. In the manage mode the hub can ask the agent to
  update itself to the hub's manage image; the agent takes it only when the
  image's signature, which it checks itself against a Sigstore root built
  into it, shows this project's release of the manage agent at a higher
  version than its own ([the agent](agent.md#the-manage-mode)). So a hub
  can move the agent only to a newer release, never back and never to code
  of its own.

*Decided* ([ADR-0012](adr/0012-agent-holds-os-admin.md)); the Secret,
its mount in the manifest and the pinned image are *built* in attach. The
stated cost:
Talos has no revocation, so a copy of that certificate, if one is ever
made, works for up to six hours from anywhere that reaches the nodes, and
in that time can make admin credentials that last much longer: a leak is a
compromise of the cluster (see [Limits](limits.md)).

## What leaves a cluster, and what never does

The agent reads the full machine configuration inside the cluster. Before
anything leaves, every value takes one of three forms. *Built*
([ADR-0015](adr/0015-allow-list-and-digests.md),
[ADR-0018](adr/0018-allow-list-from-machinery-types.md),
[ADR-0025](adr/0025-agent-observation.md)).

| Form | What leaves | Which values |
|---|---|---|
| **clear** | the value as it is | only a field on the reviewed allow-list, and only when the value has the form the list names: a document kind, a name, a version, an image reference, an address, a subnet, a number, a switch, or one word of a closed list that Talos defines; a machine's host name as Talos reports it, when it has the strict form of a DNS name; and a machine's kernel release (in the form `uname -r` prints) and the time it booted |
| **digest** | an HMAC-SHA256 of the value under the cluster's own key | every other value: free text, host names in the configuration and host names out of that form, URLs, arguments, files, manifests, the cluster's name and identifier, anything new or unknown |
| **withheld** | nothing, not even a digest | every field that Talos's own redaction treats as a secret: CA keys, tokens, the secrets bundle |

- **The allow-list is generated** from the Talos machinery's own types, per
  supported Talos line, and a path joins it only on review. A new field in
  a new Talos release is a digest until someone reviews it.
- **The digest key never leaves the cluster.** The agent makes it and keeps
  it in a Secret of its namespace; detach removes it. Equal values at the
  same place on two machines of one cluster have the same digest, so the
  hub can show "these three machines differ from the rest" without seeing
  the value. Digests of two clusters cannot be compared.
- **The hub checks every report** before it stores any of it, and refuses a
  report whole when it is too large, has the wrong shape, holds a value in
  clear at a path named like a secret (`key`, `token`, `secret`,
  `password`, `passphrase`) or holds anything that looks like key material
  (a PEM block, or its base64 text). This is a net under the agent's rule,
  not a second rule. *Built* ([ADR-0024](adr/0024-agent-reports-are-checked.md)).

What never leaves a cluster:

- its CA keys, tokens and secrets bundle;
- the agent's Talos certificate and key;
- the agent's own key for the link;
- the digest key;
- your `talosconfig` and `kubeconfig`: the hub never holds either.

*Built*, for what the observation hands on, for what the hub accepts, and
for the agent's key for the link, which the agent makes in the cluster
and keeps there ([ADR-0017](adr/0017-agent-link.md),
[ADR-0038](adr/0038-enrolment-and-sessions.md)).

What does leave, in clear, is the owner's text where it has an allowed
form: the name of a document, an image reference, an address, a machine's
host name in the form of a DNS name
([ADR-0094](adr/0094-member-host-names-in-clear.md)). A secret
written into an image tag leaves with the image reference. The exact
rules are on [what the agent observes](design/agent-observe.md).

The cluster's system components leave the same way. From Talos the agent
reads the status of the control plane's static pods (whether ready, their
images, how often restarted; never the static pods themselves, which hold
your arguments and environment), what etcd reports about itself (its
version, its member id, how many errors it reports and whether it knows a
leader; never the errors' text), and on Talos 1.14 the kubelet's image. From Kubernetes it lists the Deployments and
DaemonSets of `kube-system` only in the Table form, without the objects:
the columns `kubectl get` prints. No pod template and no environment value
reaches the agent. What leaves: names in the form of a Kubernetes name,
images in the form of an image, ready and desired counts, etcd's member id
in hexadecimal and its error count; anything else as a digest. Workloads outside `kube-system` are not read. *Built*
([ADR-0063](adr/0063-system-components.md)).

## Detach

Detach has two sides, and only one of them changes the cluster.

- **On the cluster: `minosctl detach` removes what attach added**: the
  agent, its namespace and everything attach put in it. Where
  `minosctl attach --apply` wrote its record, detach also puts the one
  change of the Talos configuration that let the agent in back to the form
  it had before attach, when it is given your own copy of the record
  (`--record-file attach-record.yaml`, once for every file attach wrote)
  and the two agree. Without that
  record (attach by hand, or the record was deleted) or without the file
  it leaves the Talos configuration as it is, prints the
  patch to apply by hand, and exits with 1. It runs with your own
  `kubectl` and `talosctl`, needs no hub and works when the hub is gone,
  and `--dry-run` lists what it would do. Detach by hand, without
  `minosctl`, is six commands
  ([detach by hand](attach.md#detach-by-hand)). *Built*
  ([attach](attach.md),
  [ADR-0030](adr/0030-attach-records-what-the-feature-was.md)).
- **In the hub: deleting the cluster** makes the hub forget it and what it
  observed, and deletes its join tokens and its link bindings and
  session. *Built* in the API. The agent's certificate is then answered
  `unknown` and the agent stops reporting. **Nothing changes in the cluster**: the agent, its namespace
  and the Talos change stay until you detach on the cluster side.
- **Detach leaves what Talos itself creates** when its feature is switched
  on: the CustomResourceDefinition `serviceaccounts.talos.dev` and its
  APIService, the Service `default/talos` with its EndpointSlices and
  IPAddress, and a key in the ConfigMap
  `kube-system/talos-bootstrap-manifests-inventory`. Switching the feature off
  removes none of them in Talos; a later `talosctl upgrade-k8s` with the
  feature off deletes the CustomResourceDefinition together with its key in
  Talos's record (seen on Talos 1.14.6), so that record stays true. These
  remains are listed by name in
  [the attach inventory](attach.md). Do not delete the
  CustomResourceDefinition by hand: Talos would not create it again, and
  the feature would be unusable ([why](attach.md#what-stays-and-why)).
  *Built*: `make stand-check` allows exactly these remains.
- **Any change through the Talos API rewrites a machine's stored
  configuration file**: its comments are lost. The configuration itself is
  the same after detach as before attach. *Built*: `make stand-check`
  compares the parsed configuration.

How attach and detach are run, step by step, and what is checked on real
Talos, is on [the attach page](attach.md)
([ADR-0013](adr/0013-what-detach-leaves.md),
[ADR-0026, attach with the owner's tools](adr/0026-attach-with-the-owners-tools.md)).

## What the hub keeps

The hub keeps one small store: one SQLite file, or a PostgreSQL database
([ADR-0049](adr/0049-postgresql-store.md)). Beside it, on the same data
volume, are the two files of the link CA (see below). Every table in it has one
of three marks, recorded in the database, and the hub refuses to start on
a table without one. *Built* ([the hub](hub.md#what-is-in-the-store),
[ADR-0020](adr/0020-storage.md)).

| Mark | What | Lost with the store? |
|---|---|---|
| **minosd-owned** | users and their groups, role bindings, hub tokens and sessions (as hashes), join tokens and attach links (as hashes), the audit log, operations, attachment records, the owner's intent of each cluster with its targeted layers and its newest 100 saved versions, apply requests and how each went, the history of observed changes, answers kept for retried creates, leases | yes: no cluster has a copy |
| **cache** | what the agents reported: machines, health, the observed part of a cluster, its system components and settings, the comparison with the intent | not from the clusters: a new hub reads it again from them when they are attached to it. *Built* ([ADR-0039](adr/0039-snapshot-commits.md)) |
| **delivery copy** | none: the intent and its versions are minosd-owned. What an apply delivered lives in the machines; the intent itself is declared again after a loss | - |

What the hub does not keep:

- a field Talos redacts or a registry credential document: an intent that
  sets one is refused, and so is one that holds a private key the hub
  recognises (by its PEM header, or one level of base64 of it; a key in
  another encoding, or a redacted value copied into a free-form field, is
  kept as your text, see [limits](limits.md)). What you write in an intent's free-form fields
  (files, environments, manifests) is your text and is kept as written;
  only operators and admins of the cluster read it back
  ([ADR-0101](adr/0101-owner-text.md));
- an access token of your identity provider, or anything of the provider
  in its store: it reads who signed in from the ID token; it keeps the ID
  token, and a refresh token to read the person's groups again, in memory
  only, never in the store or a log ([the hub](hub.md#groups-read-again));
- a token, join token or session in clear: only their hashes.

The hub's own secrets are the client secret of the identity provider and
the TLS key, files you give it, and the key of the link CA, which the hub
makes itself at its first start and keeps on its data volume. The link CA
key is a fleet-level secret: it signs every agent's certificate, so treat
the volume, and any copy of it, as you treat the key. The settings name
the paths and never hold the values. *Built*
([install](install.md#the-link-ca),
[ADR-0037](adr/0037-link-ca-on-the-data-volume.md)).

## Who may do what

Sign-in is OpenID Connect against your own identity provider. A person the
hub does not know yet can do nothing until a role binding names them or a
group they are in. Three roles: a viewer reads, except the text of an
intent, of which it sees the paths and their states; an operator also reads
that text, detaches
and refreshes the clusters of its grant, declares their intent and asks
for an apply, and attaches new ones when the grant is for the whole
fleet; an admin of the fleet also manages access.
"Detaches" here is the hub's side: forgetting a cluster. Tokens for
programs are issued by the hub, expire, and never grant
more than their creator holds at the moment of use. Every call that is not
a read and was made with an accepted credential is in an append-only audit
log, except a call that changes nothing (a check of a text, a dry run)
and a refused or failed call of a person or a token that is granted
nothing. Those calls, and calls without an accepted credential
(401), are only in the hub's log and its counters. *Built*
([the hub](hub.md#sign-in), [ADR-0022, permissions](adr/0022-permissions.md)).
