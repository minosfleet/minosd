# 0026. Attach and detach run with the owner's own tools and files, and never read the join token

Date: 2026-11-22

Status: accepted.

## Context

Attach adds an agent and one change of the Talos configuration to a
cluster ([ADR-0002](0002-agent-in-the-cluster.md),
[ADR-0012](0012-agent-holds-os-admin.md)); detach removes them and leaves
what Talos itself created ([ADR-0013](0013-what-detach-leaves.md)). The hub
never holds a credential of a cluster, so whatever applies the change runs
on the owner's side, with the owner's `kubeconfig` and `talosconfig`. The
join token of [ADR-0017](0017-agent-link.md) is a secret that has to travel
from the owner's file into the cluster.

Found while this was built, on a Talos 1.14.5 cluster and in the Talos
source (the same code in 1.13.12): Talos keeps a record of the objects it
created and never creates again what is on record. A
CustomResourceDefinition `serviceaccounts.talos.dev` deleted by hand does
not come back when the feature is switched on again; the feature is then
unusable until the record is corrected.

## Decision

- **`minosctl attach` writes files and applies nothing** unless `--apply`
  is given: the patch of the Talos configuration for the cluster's line,
  the patch that removes it, two manifests and the steps to apply them by
  hand. Detach by hand is two commands and needs neither `minosctl` nor the
  hub.
- **`--apply` and `minosctl detach` run the owner's `kubectl` and
  `talosctl`** as child processes; neither Kubernetes nor Talos client code
  is linked into `minosctl`. Every call names the owner's files and the
  kube context. `KUBECONFIG`, `TALOSCONFIG`, default files and kubectl's
  preferences file are never used; of the talosconfig, the context the file
  marks as current is used unless another is named.
- **The two files are checked to be of one cluster** before anything is
  changed: each control plane machine reached through the talosconfig must
  call itself the node that the kubeconfig's cluster has at that address.
- **The join token is never opened by `minosctl`.** It checks the file from
  the outside and gives its path to `kubectl`, which creates the Secret;
  the output of that command goes to the next through a pipe of the
  operating system, and what the two print is dropped. The token is in no
  file attach writes.
- **The agent's image is pinned by digest**, and the hub's CA file may hold
  CA certificates only.
- **The inventory is data in the code.** `docs/attach.md` is generated from
  it and a test compares the two; another test fails when a manifest
  creates an object the inventory does not name. Detach deletes by exact
  kind and name from that list, plus objects in `minosd-system` that carry
  the label `app.kubernetes.io/part-of=minosd` and have no owner.
- **Fail closed.** Attach refuses, before any change, a cluster it cannot
  place: an unsupported or unsafe Talos release, a namespace `minosd-system`
  it did not create, the feature switched on by someone else in a form that
  does not let the agent in, the feature configured by someone else and
  switched off (Talos merges a patch into the lists that are there, so
  attach's patch would switch the owner's lists on and add to them), or
  Talos's CustomResourceDefinition deleted by hand. It never edits a
  feature someone else switched on or configured. Detach builds its whole
  list first, and a failed read of the Kubernetes side means no list and no
  change.
- **Detach is not held back by what has no part in the feature.** It asks
  only control plane machines through the Talos API, each on its own, and
  accepts any patch release. A control plane machine it cannot read, or one
  on a Talos line it knows no patch for, does not stop the rest: detach
  removes the Kubernetes objects, leaves that machine's configuration
  untouched, prints the patch to apply by hand, and exits with an error.
- **Detach removes the change in the form it has.** A cluster attached on
  Talos 1.13 keeps the field through an upgrade to 1.14; on 1.14 detach
  applies the delete patch of the document and that of the field. Talos
  refuses a configuration with both forms, and each patch changes nothing
  where its form is absent.
- **Detach decides about the Talos configuration when it changes it**: each
  machine and the Talos ServiceAccounts of others are read again
  immediately before the patch.
- **Detach leaves the Talos change in place** when other Talos
  ServiceAccounts exist or the feature allows anything but the agent's
  namespace and role, and says why. It leaves the namespace when it holds
  anything attach did not create.
- **`minosctl` does not correct Talos's record.** It tells the owner how.

## Consequences

- `minosctl attach --apply` and `detach` need `kubectl`, and a `talosctl`
  of the cluster's Talos line, on the owner's machine. The Talos patch is
  made by `talosctl` there, so a mismatched line is refused.
- The agent's Role allows creating Secrets and Leases in its namespace, and
  reading and updating only two named Secrets and one named Lease:
  Kubernetes cannot limit `create` to a name.
- The check on real clusters, `make stand-check`, is not part of `make
  check`: it needs a Talos cluster of each line and changes one of them. It
  compares a snapshot before attach with the cluster after detach and
  allows exactly what Talos leaves.
- Not built: the hub's side of detach, and reading the hub's CA from the
  hub's API; the API does not return it yet.

Later ([ADR-0030](0030-attach-records-what-the-feature-was.md)): attach
records the form of the Talos feature before it changes a machine, and
detach puts back exactly that. Four points above no longer hold as written.
Attach replaces a switched-off field instead of refusing it. Detach removes
the one form it finds on the machine, not both. It decides from the record
and the machine, not from the Talos ServiceAccounts of others. And a Talos
line it does not know no longer stops it. The agent's Role is now two: the
digest key Secret has a Role of its own, limited to `get` and `update` by
name.

Later (2026-11-22): the hub's side of detach is built. Deleting a cluster
through the hub's API makes the hub forget it, with what it observed, and
deletes its join tokens. Revoking the agent's certificate for the hub
comes with the agent's link. Reading the hub's CA from the API is still
not built.

Later (2026-11-22): the agent's Role no longer allows `create`. Attach
creates the agent's Secret for the hub and its Lease empty, as it does the
digest key Secret, and the Role `minosd-agent` allows `get` and `update` on
those two objects by name and nothing else. The consequence above about
creating Secrets and Leases no longer holds: an account that may create in
its namespace can leave objects the inventory does not list, and Kubernetes
cannot limit `create` to a name. A cluster attached before this keeps the
old Role until attach is run again.

- What this bounds is the agent's Kubernetes account. The agent's pod also
  holds a Talos certificate with `os:admin`, and what is done with that is
  held by the agent's code alone.
- An agent that finds its Secret or its Lease missing cannot make it, and
  applying the manifest again is the repair. No agent code handles that
  case yet. The leader election of client-go v0.37.2 takes a Lease that
  exists and has no holder with a get and an update. Where there is none
  it asks to create one, is refused, writes one log line for each try, and
  tries again for as long as the pod runs: the pod stays Running and never
  leads. The agent, when it is built, has to turn that into a condition it
  reports.
- `update` reaches the whole of an object: the account can put a
  finalizer, an owner reference or other labels on its two Secrets and its
  Lease, and a delete of an object with a finalizer does not end. So
  detach removes finalizers from the objects the inventory names, which
  attach owns outright, immediately before it deletes each, and says which
  it removed. It removes none from any other object.
- A delete that fails or does not end no longer stops detach before the
  Talos configuration: detach goes on, puts the configuration back as the
  record says, and ends with an error that lists what is still in the
  cluster. The agent's Deployment still goes first and its pods are waited
  for. If they do not go, detach says that the agent may still be running
  and takes the Talos feature away all the same, because leaving it would
  leave a running agent with `os:admin`.
- Attach applies what bounds the agent (its ServiceAccount, Roles,
  RoleBindings, NetworkPolicy, and the namespace) with forced conflicts,
  then asks the cluster whether the agent's account may create a Secret or
  a Lease and stops if it may. It does not force the objects that hold the
  agent's content or what the owner gave.
- Without a record of an earlier attach, attach refuses one of the agent's
  three objects that is already there with content, instead of taking it
  over.

Later (2026-11-22): detach no longer trusts what one object of a cluster
says about another, and attach reads back what it bounds the agent with.
Two faults led to it. Detach read its list of the namespace as text split
on tabs and newlines, and a name that the agent's account may write (the
name in an owner reference of its Secret) could be made of lines that named
other objects: detach deleted a ClusterRole and a Namespace of the owner
and reported success. And a pod of the agent whose ReplicaSet was gone was
listed as not created by attach: detach reported success while the agent's
container could still run. Five points above no longer hold as written.

- Everything is read from `kubectl` as JSON and decoded as JSON. A name is
  given to `kubectl`, or printed as it is, only when it is in the alphabet
  of a DNS subdomain; anything else is printed quoted and escaped. Of a
  Secret only the metadata is asked for, as before.
- Detach deletes objects of a fixed list of kinds, all of them kinds of a
  namespace, each by its kind, its name and the namespace `minosd-system`
  as arguments of `kubectl`. It gives `kubectl` no manifest made from what
  a cluster returned. An object that carries attach's label is deleted
  only when it is of one of those kinds, has such a name and names no
  owner.
- A ReplicaSet or a pod named `minosd-agent-*` is attach's whether or not
  its owner exists. Detach deletes it itself after the Deployment and
  waits. While one is in the cluster detach ends with an error and says
  that the agent may be running. A pod on a node that does not answer
  stays; detach says so and prints the forced delete with what it means,
  and does not run it.
- In a namespace `minosd-system` without attach's label detach changes
  nothing, also not the Talos configuration, and ends with an error that
  names the way out.
- The order for one object is now: ask for the delete without waiting,
  remove the finalizers of an object the inventory names, wait. The API
  server refuses a new finalizer on an object that is being deleted, so
  none can be put back in between.
- Attach applies what bounds the agent, reads the six objects back and
  fails when one holds a field the file does not have; the NetworkPolicy
  names `ingress: []`. Then it asks the cluster about `create`. All of this
  now comes before the first machine is changed. An answer that carries an
  evaluation error, or is otherwise not a clean yes or no, stops attach.
  Limiting the agent's connections out is left to a NetworkPolicy of the
  owner's own.
- Without a record, attach refuses one of the agent's three objects that
  carries anything: content of any kind, a finalizer, an owner reference,
  an annotation. It looks a second time after the Roles are forced. The
  Deployment is applied last, and only when everything before it applied.
- Commands printed for pasting carry the kubeconfig and the context of the
  run and are quoted for a shell; none is printed for an object detach
  would not name itself.
- Not done: the question about `create` is still asked for Secrets and
  Leases only. An object of a kind attach does not create that names an
  object of attach's as its owner is waited for and never deleted; on a
  cluster whose network plugin keeps such objects this was not tried.

Later (2026-11-22): detach deletes by name only, and a namespace that is
left is not a finished detach. The hub's chart puts the label
`app.kubernetes.io/part-of=minosd` on its objects, and a hub installed
into `minosd-system` of an attached cluster lost its Deployment, its
NetworkPolicy and its ServiceAccount to detach, which reported success.
Three points above no longer hold as written.

- A label makes no object attach's. Detach deletes the objects the
  inventory names and the ReplicaSets and pods named `minosd-agent-*`.
  Every object attach creates has a name in the inventory, so the label
  rule could only ever match what attach did not create. A second label
  that only attach writes was weighed and refused: it is one more thing
  that can be copied, and the names already say everything.
- While the namespace attach created is in the cluster, detach ends with
  an error and says what keeps it: objects that are not attach's, an object
  that named one of attach's as its owner and did not go, or the label
  taken off on the way. For the first it prints the command that takes
  attach's labels off the namespace, for an owner who keeps it.
- The label of the namespace is read again immediately before every
  delete, every finalizer taken off and every patch of a machine. Once it
  is gone, or cannot be read, detach changes nothing further.
- An object that names one of attach's as its owner is now really waited
  for, at most two minutes, before detach decides about the namespace.
- Not done: the moment between the read of the label and the change that
  follows it remains. The hub's chart keeps its label; `docs/install.md`
  says not to install the hub into `minosd-system`.

Later (2026-11-22): a name is necessary and not enough. Detach took a
ReplicaSet or a pod for the agent's by the beginning of its name,
`minosd-agent-`, and an object under a name of the inventory for attach's
whoever had made it. The hub's chart installed as the release
`minosd-agent-eu` into `minosd-system` had its ReplicaSet deleted and its
pods deleted on every look for the two minutes detach waits; an owner's pod
`minosd-agent-debug` was deleted for good; and after a detach that kept the
namespace, a release named `minosd-agent` lost its Deployment,
NetworkPolicy and ServiceAccount to the next one. Detach also said of such
a ReplicaSet that nothing owned it, reported the owner's objects as objects
of attach that were left, said that the agent might be running, and
printed commands that delete them. Two points above no longer hold as
written.

- A ReplicaSet or a pod is the agent's only when its name has the shape
  Kubernetes generates for attach's Deployment (`minosd-agent-<hash>`,
  `minosd-agent-<hash>-<5 characters>`, in the alphabet Kubernetes
  generates names in), it carries the labels attach's Deployment gives its
  pods, and its `pod-template-hash` is the hash in its name. A pod whose
  ReplicaSet is gone keeps all three, so it is still deleted and waited
  for.
- An object under a name of the inventory is attach's only with attach's
  mark, the label `app.kubernetes.io/managed-by=minosctl`. Two exceptions:
  the three objects the agent's own account may update (its two Secrets
  and its Lease) are attach's by kind and name alone, because that account
  writes their labels and could take the mark off; and the
  Secret Talos makes, on which Talos puts no label, is attach's while
  attach's own Talos ServiceAccount, with the mark, is there and the
  Secret names it as its owner.
- The label is asked for in addition to the name, never instead of it: an
  object that carries attach's labels under any other name is not attach's,
  as before. Nothing an object says of its owner makes detach delete it;
  for the Secret Talos makes, the owner it names is one more thing that
  has to be true.
- What is not attach's is listed with the reason, left, and keeps the
  namespace; detach then ends with the error of a kept namespace. It is
  never listed among the objects of attach that are left, the agent is
  said to be possibly running only while its Deployment or a ReplicaSet or
  pod of its own is there, and no command is printed that deletes or
  changes an object detach itself would not delete.
- Detach asks for the delete of at most 32 ReplicaSets and pods of the
  agent in one run, each once. At that number it says that something makes
  them again and goes on to take away what the agent works with.
- Weighed and refused: owner references that lead to attach's Deployment
  (a pod whose ReplicaSet is gone has none, and what an object says of its
  owner is the word of whoever wrote it); other names for the chart's
  objects (the owner chooses the name of a release).
- Not done, and a limit: an object that someone names and labels exactly
  like one of the agent's, or marks as attach's under a name of the
  inventory, is deleted. A pod of the agent from which a label was taken
  is no longer taken for the agent's: it is left, with the namespace, and
  detach tells the owner to look at it. The agent's account cannot change
  a pod, and can change the labels of its two Secrets and its Lease: with
  the mark taken off or replaced, detach leaves that object, names it and
  ends with an error. The record of attach is still known by its name
  alone.

Later (2026-11-25): with `--apply`, the join token may also be given by
value (standard input, `MINOSD_JOIN_TOKEN`, or the command line). minosctl
then holds it in memory and gives it to `kubectl apply -f -` on standard
input as the same Secret; it never reads a token file, never prints the
token and writes it to no file. See [ADR-0062](0062-attach-token-by-value-and-a-directory-per-run.md).

Later: attach also creates the Role and RoleBinding `minosd-agent-components`
in `kube-system`; it applies them with what bounds the agent and reads eight
objects back, not six. See [ADR-0063](0063-system-components.md).

Later: minosctl no longer runs `kubectl` or `talosctl`; it does the same
commands through the Kubernetes and Talos APIs itself, with both contexts
required, and asks before it changes anything. See
[ADR-0072](0072-minosctl-talks-to-the-apis-itself.md).
