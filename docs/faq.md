# Questions an operator asks

Each answer says which part is **built** (in the code, with a test),
**decided** (in an accepted record in [docs/adr](adr/README.md), not built
yet) or **not decided**. Nothing here is a promise about what is not built.
minosd observes by default and manages a cluster only where its owner
switched the manage mode on, which is experimental; the
[limits](limits.md) page lists what is missing.

One thing to know before the answers: **the agent's link to the hub is
built**, as far as this version uses it
([ADR-0017](adr/0017-agent-link.md),
[ADR-0038](adr/0038-enrolment-and-sessions.md),
[ADR-0039](adr/0039-snapshot-commits.md)). The agent dials out over HTTPS,
spends a single-use join token and sends a certificate request on first
contact, and gets a client certificate bound to the cluster that lives
seven days and is renewed over mutual TLS
([ADR-0035](adr/0035-link-ca.md)). It sends whole snapshots: deltas and
heartbeats are not built. In a cluster it has run only in the stand tests
([the agent](agent.md)).

## The hub is down for a day. What happens to my clusters?

**Nothing changes in them.** The hub is not a hop any cluster needs: not
its Kubernetes API, not its Talos API, not a key or discovery service.
Workloads, upgrades, `talosctl` and `kubectl` work as before, with your own
files. *Decided* ([ADR-0003](adr/0003-a-layer-over-the-clusters.md)).
Detach needs no hub either: `minosctl detach` runs with your own tools.
*Built* ([attach](attach.md)).

The agent's Talos certificate is issued and renewed by the cluster itself,
not by the hub, so it keeps renewing while the hub is away. *Decided*
([ADR-0012](adr/0012-agent-holds-os-admin.md)).

What you lose for that day:

- the hub's view, its API, the interface and the audit log;
- the steps of the changes made during that day (the end result is not
  lost). The agent keeps nothing for a hub that is away: it reads the
  whole cluster every period, tries a snapshot it could not send again
  for one period, and then reads the cluster anew. When the hub is back it sees the cluster as it is then,
  and its history of changes holds what differs from its last view, not
  every step in between. *Built* ([ADR-0040](adr/0040-agent-process.md)).

The agent's certificate for the hub is short-lived and renewed over mutual
TLS. *Decided* ([ADR-0017](adr/0017-agent-link.md)). It lives seven days,
and a cluster whose agent's certificate ran out while the hub was away is
attached again with a new join token. *Decided*
([ADR-0035](adr/0035-link-ca.md)). *Built*: the link, its enrolment and
renewal ([the agent](agent.md)).

## The hub lost its state. What now?

"Lost its state" means its database file is gone: a deleted volume, a
Helm install with `persistence.enabled: false`, a disk failure.

**The clusters lose nothing.** No cluster secret and nothing a cluster
needs was in the hub. *Built* for the hub's store: every table is marked,
and the hub refuses to start on one that is not
([the hub](hub.md#what-is-in-the-store)).

What is gone with the file, because the hub was its only keeper:

- users, role bindings, hub tokens and sessions;
- join tokens and the record of which clusters are attached;
- the audit log;
- the history of changes before the loss.

What comes back: the current view of each cluster, which its agent reports
again once the cluster is attached to the new hub. *Built* and seen on a
stand: `make stand-wipe` deletes the store, attaches the cluster again as
below, and finds the same view, less the hub's own ids and times
([the stand check](design/wipe-stand.md)).

The hub's link CA, two files beside the database, is the other thing to
know about ([install](install.md#the-store-and-its-backup)). If the files
are gone with the database, the new hub makes a new CA. If you restored
the database and not the two files, the hub does not start: it names the
CA it expects, and without a backup of the files you start over as the
refusal says. Either way every cluster is attached again, which a lost
database needs anyway.

How to get there:

1. Start the hub with an empty store and set up the first admin again
   ([install](install.md#the-first-admin)).
2. The new hub has no record of your clusters. For each one, create the
   cluster and a join token in the new hub through its API
   (`createCluster`, `createJoinToken`), run `minosctl detach` on the
   cluster, which needs no hub, and then `minosctl attach --apply` with the
   new cluster's id and join token ([attach](attach.md)), with the hub's
   CA certificate file. *Built*, and tested on a stand both with the CA's
   files kept and with them lost. The API does not return the CA
   certificate yet: take it from the hub's files
   ([limits](limits.md#not-built-yet)).

A copy of the file avoids most of this: see
[the store and its backup](install.md#the-store-and-its-backup).

## The hub came back. What happens?

**With its store intact:** the hub knows its users, clusters and tokens as
before. The agent reports again by itself once it reaches the hub: a
whole snapshot of the cluster's current state. *Built*, and seen on a
stand with the hub stopped past the agent's longest backoff and started on
the same store ([faults on a stand](design/faults-stand.md)). Deltas are
*not built*. What the agent keeps while the hub is away is *decided* with
them: the changes it observes, numbered in its own memory and sent when
the hub is back, a full buffer marked as a gap, and nothing kept across a
restart of its pod ([ADR-0033](adr/0033-agent-link-protocol.md)). Until
deltas are built the agent keeps nothing, so a change that came and went
during the outage may be missing from the hub's history.

**With an old backup:** everything made after the backup (users, role
bindings, tokens, join tokens, attachments, audit entries) is missing, as
in the question above. Restoring a backup has not been tested by the
project.

## The agent restarted. Do I need to do anything?

No. What follows is *built* in the agent's command and tested against
the hub's link listener; in a cluster, `make stand-faults` deletes the
agent's pod on a stand and sees a new pod report without enrolling again
([faults on a stand](design/faults-stand.md), [the agent](agent.md)).

- **The container restarts, or the pod is replaced** (a node drained or
  lost, the pod evicted, the Deployment rolled out): nothing to do. The
  agent keeps its key and certificate for the hub in the Secret
  `minosd-system/minosd-agent-link` and reads them from there at every
  start; it spends no join token again.
- **The first report after a restart can take about two minutes** when
  the pod before stopped dead (or its machine did), when its hand-over was
  lost, or against a hub of an earlier release: the hub keeps the session
  of the stream before for 90 seconds after it last heard of it, and a pod
  that did not give its Lease up is waited for, up to 30 seconds more. A
  pod that ends in order hands its session over, and the next one reports
  within seconds. The agent waits and says so in its log.

Either way:

- **The digest key** is in a Secret of the agent's namespace and is read
  again on start, so digests made before and after are equal for equal
  values. A key is never overwritten. *Built*
  ([what the agent observes](design/agent-observe.md#the-digest-key)).
- **The Talos certificate** is in the Secret Talos keeps for the agent,
  mounted into the pod; the agent reads it again for each pass, so a
  renewed one is picked up. *Built* (same page, "What is read").

## Two agents of one cluster. Is that a problem?

It depends on how there came to be two.

- **Two pods of the one agent.** The Deployment runs two pods, so that
  one takes over when the other stops, and replaces them with a rolling
  update that starts a new pod before an old one goes. *Built* in the
  manifest. They agree on
  the digest key: if both find the key Secret empty, Kubernetes accepts
  only one of the two writes, and the other reads the winner's key.
  *Built* ([what the agent observes](design/agent-observe.md#the-digest-key)).
  The agent holds the Lease `minosd-system/minosd-agent` while it works:
  a second pod waits, sends nothing, reads only the control planes'
  addresses from Talos, and says in its log that it waits. If two still reached the hub at once, the hub gives the cluster's
  session to one stream and answers the other `Busy`. *Built*
  ([the agent](agent.md)).
- **A copy of the agent's key and certificate for the hub** (a backup of
  its volume, a cloned node) would stand for the agent towards the hub
  until the certificate runs out. The hub gives the session to one of
  the two; what the protocol holds and does not hold against a second
  holder of the key is in
  [the protocol's known limits](design/README-link-protocol.md#known-limits).
  Deleting the cluster in the hub makes it forget the cluster and delete
  its join tokens: *built* in the API. The agent is then answered
  `unknown` and stops reporting.
- **The cluster attached a second time** with a new join token: the
  enrolment with it replaces the binding of the first, whose agent is
  answered `revoked` and stops reporting. A stopped agent enrols again by
  itself when its own file holds a token the hub still takes, which
  replaces the binding in turn
  ([the agent](agent.md#the-join-token)). *Built*.
  `minosctl attach --apply` run again keeps the record of what the Talos
  configuration was before the first attach. *Built* ([attach](attach.md)).

Run one agent per cluster. The attach manifest installs exactly one.

## The network between the cluster and the hub is unstable.

- **The cluster does not care**: nothing in it depends on the link.
- **The agent dials out over HTTPS**, and the hub never dials the cluster.
  It speaks the Connect protocol alone, not gRPC. *Built*
  ([ADR-0038](adr/0038-enrolment-and-sessions.md)). The link is made for
  agents behind NAT and outbound-only egress, often open on port 443 only;
  it has not been tried on such a network.
- **A proxy that ends TLS breaks the link.** The agent trusts only the
  hub's own certificate authority, given at attach, and proves who it is
  with a client certificate, so the TLS connection must reach the hub
  itself. *Decided* ([ADR-0017](adr/0017-agent-link.md)).
- **The hub is to show when it last heard from the agent**: each cluster
  has an attachment state (`pending`, `connected`, `stale`,
  `disconnected`, `detached`) and a "last seen" time in the API. A cluster
  whose agent has not reported for `--agent-stale` (two minutes by
  default) is shown as stale, and what its agent reported as last known;
  after `--agent-silence` (three minutes by default) it is shown as
  disconnected; one whose agent said goodbye because its Deployment was
  deleted is shown as detached until its agent says Hello again. *Built*
  ([ADR-0041](adr/0041-disconnected-from-the-last-report.md),
  [ADR-0047](adr/0047-agent-goodbye.md),
  [ADR-0060](adr/0060-stale-and-last-known.md)).
- **An outage longer than the agent's certificate for the hub lives**
  (seven days): the hub refuses the expired certificate, and the agent
  logs a hint and keeps trying with pauses. Attach the cluster again with
  a new join token, then restart the agent's pod. *Built*
  ([ADR-0035](adr/0035-link-ca.md), [the agent](agent.md)).
- **The agent's own reads of Talos** have deadlines: a machine that never
  answers costs 30 seconds, and the pass goes on with the next. *Built*
  ([what the agent observes](design/agent-observe.md#what-is-read)).
- **The link retries** after every failure with a pause that doubles from
  1 second to 5 minutes, with jitter, and sends the snapshot again from
  the chunk whose answer did not come. The hub commits a repeated chunk
  at most once and refuses a snapshot that would take the view back.
  *Built* ([ADR-0033](adr/0033-agent-link-protocol.md),
  [ADR-0038](adr/0038-enrolment-and-sessions.md),
  [ADR-0039](adr/0039-snapshot-commits.md),
  [the agent](agent.md)).

## Can the hub change my cluster?

In the observe mode, the default, no. The agent's image is built without
the code that applies a configuration and refuses the manage mode, and the
observation makes no write to Talos or to your Kubernetes objects; a test
fails on any such call. Its one write is the agent's own digest key
Secret, once. *Built* ([the agent](agent.md#what-it-may-do),
[what the agent observes](design/agent-observe.md)).

In the manage mode, yes, because you allowed it. Only you switch it on, in
the cluster, with `minosctl manage on` or by applying `manage.yaml` with
your own kubeconfig; the hub cannot. An operator of the cluster in the hub
can then ask for an apply of the cluster's intent, when the cluster's
setting `apply` is `onRequest`. An apply changes only the fields Talos
changes on a running machine without a reboot (node labels, annotations
and taints, the kubelet, the network, registries, sysctls and others, and
the extra arguments of the control plane's components), one machine at a
time in Talos's try mode behind health gates; an apply refuses secrets,
the machine's CAs, its own access, installs and upgrades. The agent also
runs Talos upgrade requests, which drain and reboot the machines one at a
time ([upgrade requests](agent.md#upgrade-requests)), runs Kubernetes
upgrade requests ([upgrades of Kubernetes](agent.md#upgrades-of-kubernetes)),
and updates itself to an image this project's release signed. Whoever
controls the hub can then change the cluster within those fields, upgrade
its Talos, and move the control planes' static pods, the kube-proxy field
and every kubelet to another Kubernetes version, of the same or the next
minor and never a lower one, restarting them and draining nodes; the
agent takes only images of the upstream repositories whose tag names a
digest signed by the Kubernetes release (registry.k8s.io) or Sidero Labs (the kubelet). `minosctl manage off`
takes it back, also when the hub is gone, and so does detach. *Built*,
experimental ([the agent's manage mode](agent.md#the-manage-mode),
[apply requests](hub.md#apply-requests),
[limits](limits.md#the-manage-mode-experimental)).

What the agent keeps in its own namespace is in
[the attach inventory](attach.md).

## Does the hub hold my cluster's secrets?

No. Secrets that Talos defines are withheld in the cluster; other values
leave as keyed digests unless they are on a reviewed allow-list of
structural fields. The hub refuses any report that holds something shaped
like key material. *Built*. See [how minosd works](concepts.md) for the
whole rule and [limits](limits.md#what-leaves-a-cluster) for what it does
not hide.

## Someone copied the agent's Talos certificate.

Treat it as a compromise of the cluster. The certificate is an admin
credential for up to six hours, from anywhere that reaches the nodes, also
after detach, and Talos cannot revoke it. In that time it can make
credentials that last longer: it can read the cluster's CA keys from the
machine configuration, and ask Talos for a Kubernetes admin kubeconfig
(`system:masters`, valid for a year by default, not revocable). Rotate the
Talos and Kubernetes CAs (`talosctl rotate-ca`). Detaching does not end
it. The certificate and its key are in the agent's pod and in
the Secret `minosd-system/minosd-agent-talos-secrets`, so whoever can read
Secrets in that namespace can copy it. *Decided* and stated
([ADR-0012](adr/0012-agent-holds-os-admin.md),
[attach](attach.md#what-stays-and-why)).

## How do I leave minosd?

Run `minosctl detach` on the cluster, with `--dry-run` first. It removes
what attach added, the manage mode's Role and RoleBinding included,
talking to the Kubernetes and Talos APIs itself with your kubeconfig and
talosconfig, also when the hub no longer exists. Where `minosctl attach --apply` wrote its record in
the cluster, detach also puts the Talos configuration back to the form it
had before attach: give it every file `attach-record.yaml` that attach
wrote on your machine, each with `--record-file`. Without that record (attach by
hand, or the record was deleted) or without the file it leaves the Talos configuration as it is, prints the patch to
apply by hand, and exits with 1. Detach by hand is six commands
([detach by hand](attach.md#detach-by-hand)). *Built*
([attach](attach.md),
[ADR-0030](adr/0030-attach-records-what-the-feature-was.md)).

What stays is what Talos creates for its own feature, listed by name in
[the attach inventory](attach.md). Do not delete its
CustomResourceDefinition by hand
([why](attach.md#what-stays-and-why)).

Deleting the cluster in the hub only makes the hub forget it and delete
its join tokens, link bindings and session; it changes nothing in the
cluster. *Built* in the API. The agent's certificate is then answered
`unknown`, and the agent stops reporting.
