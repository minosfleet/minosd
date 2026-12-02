# 0037. The hub creates its link CA at its first start; the chart keeps it on the data volume

Date: 2026-11-23

Status: accepted. Refines [ADR-0035](0035-link-ca.md).

## Context

[ADR-0035](0035-link-ca.md) put the key of the link CA into one file that
the hub refuses unless it is a regular file of the hub's own user with no
mode bit for the group or for others. It left open where that file comes
from, on a machine and in Kubernetes, and noted that a Secret volume does
not pass the check.

Facts that bear on it (November 2026):

- **A Secret volume fails the check three times.** Each file of it is a
  symbolic link into a directory the kubelet swaps on every update. With a
  pod `fsGroup`, the files belong to root and to that group, with the
  group's read bit set so that a process that is not root can read them.
  The hub does not run as root.
- **What `fsGroup` does to a persistent volume.** When the kubelet changes
  the ownership of a volume, it gives every file the group and adds the
  group's read and write bits to its mode (`rwMask = 0660`, added with
  `os.Chmod(filename, info.Mode()|mask)` in `pkg/volume/volume_linux.go`
  of Kubernetes 1.34). With `fsGroupChangePolicy: OnRootMismatch` it does
  that only when the group or the mode of the volume's root directory is
  not what it expects, which on a new volume is once, before the first
  container starts; with `Always` it does it at every mount. Some CSI
  drivers take the group as a mount option instead, and what modes the
  files then show is the driver's.
- **A new CA is a new pin.** Every agent trusts the CA of its attach and
  nothing else. A hub that started with another CA would be refused by
  every agent, and would refuse each of them, until every cluster was
  attached again.
- **How comparable projects keep such a key in Kubernetes** (from their
  documentation; not re-read for this record). k3s and kubeadm create
  their authorities on the node's disk at the first start and use the
  files that are there afterwards; kubeadm takes a certificate without its
  key to mean an external CA and goes on. cert-manager and Rancher keep CA
  keys in Secrets and read them through the Kubernetes API, with a service
  account that may. Vault's chart keeps its data on a claim.

Weighed for the chart:

- **A Secret, mounted.** Refused by the hub's own check, and rightly: a
  key that every member of the pod's group can read, behind a link, is not
  what ADR-0035 asks for.
- **A Secret, copied by an init container** to a memory volume with the
  right owner and mode. The image has no shell, so the copy would be new
  code in the hub's binary. The fleet's key would be in the cluster's API,
  readable by whoever may read Secrets in the namespace and present in
  every backup of that cluster's etcd. Somebody would still have to make
  the Secret: the operator by hand, or a job of the chart with a service
  account that may write Secrets, while today the chart renders no Secret
  and the hub's pod has no token for the API.
- **A Secret, read through the Kubernetes API.** The same custody, plus a
  client, a token and a role for a hub that needs none of them and also
  runs outside Kubernetes.
- **Relaxing the check for a mounted Secret.** It would make the check
  mean nothing where most hubs run.
- **The hub creates the CA on its own data volume.** No new code path
  besides the one a hub on a plain machine needs anyway. The key is made
  by the process that uses it, as its own user, and never crosses an API.
  The price: the CA shares the volume, and so the fate, of the store; and
  the kubelet's change of modes must not reach the key file.

Weighed for "when is a CA created":

- **Whenever it cannot be loaded.** A wrong mode after a restore, a
  truncated file or a missing mount would silently replace the fleet's
  trust root, and every cluster would have to be attached again.
- **Only on an explicit command** (`minosd init`). The safest against
  surprise, and a step a first install fails without. The state it guards
  against can be told apart without it.
- **Only when neither file exists.** That state is the first start, or an
  operator's decision to start over. One other thing looks like it: a
  store that was restored, or kept, without its CA files. The files alone
  cannot tell that apart; the store can.
- **A record of the CA in the store.** The fingerprint of the CA's
  certificate is public and small. With it in the store, "neither file
  exists" on a store that has seen a CA is a loss and not a first start.

## Decision

- **The hub creates its link CA in one state only: neither the
  certificate file nor the key file exists, and the store records no CA.**
  It then loads the CA back
  from the files before using it, so that a place that does not keep a
  file's owner and mode is found at the first start, not at the second.
- **The store records the CA.** When the hub creates the CA, or first
  loads one on a store without a record, it writes the SHA-256 fingerprint
  of the CA's certificate into the store before it uses the CA. On every
  later start both files must exist and be that CA. Otherwise the hub
  does not start and creates nothing; the refusal names the fingerprint,
  says to restore the two files, and says how to start over on purpose:
  remove both files and the record, and attach every cluster again. The
  store's interface has no method that changes or removes the record, and
  the database refuses an UPDATE of it and a second row. It does not stop
  raw SQL that deletes the row or replaces it (INSERT OR REPLACE):
  whoever can run SQL on the store can start over, which is the documented
  way to do so on purpose.
- **In every other state the hub loads what is there or does not start**:
  one file without the other (a link that leads nowhere counts as a
  file), a path it cannot look at, a key file that is a link or has a
  wrong mode or owner, a certificate that is not a CA, a key that is not
  the certificate's. It
  never creates a CA because one failed to load, and it changes no file it
  refuses. The refusal names the files and what was wrong, never their
  content.
- **Settings**: `link-ca-cert-file` and `link-ca-key-file` (paths),
  `link-listen`, and `link-public-address`, the host and port agents
  reach the link at. The hub's link certificate is issued for that host.
  A hub that runs the gateway role does not start without it.
- **The chart puts both files on the hub's data volume**, beside the
  store (`/var/lib/minosd/link-ca.crt` and `link-ca.key`), and has no
  value for them. The pod's `fsGroupChangePolicy` is `OnRootMismatch`.
  `make chart-check` holds every values file to that: the two paths, no
  other mount at or below the data directory, the data volume a claim or
  an `emptyDir`, the policy.
- **The link has a Service of its own** (`<release>-link`, port 8443) and
  a rule in the NetworkPolicy. The hub ends the TLS of agents itself.

## Consequences

- **The link CA and the store share a volume in Kubernetes.** A snapshot
  of the volume holds the fleet's key; it is kept as carefully as the key
  is. A backup of the database file alone still holds nothing of the CA
  ([ADR-0035](0035-link-ca.md)).
- **A hub that finds its store and no CA does not start.** The two files
  are restored from their backup, or the operator starts over on purpose
  and attaches every cluster again; the clusters lose nothing. A store
  that has no record yet takes the CA it finds, or makes one: the record
  protects from its first complete start on.
- **A first start killed between the key and the certificate** leaves a
  key file alone, which the hub refuses. No certificate of that key was
  ever handed out, so the file is removed by hand; the installation guide
  says how.
- **Not run on a stand.** That the kubelet leaves a 0600 key alone when a
  pod restarts on a real PersistentVolumeClaim under `OnRootMismatch` is
  read from the kubelet's source, not seen: the project's stand has no
  storage class. What ran there is the first start on an `emptyDir`,
  under the chart's security context. If a volume behaves otherwise, the
  hub refuses the key; it does not make another.
- **After a restore the key file may have the group's bits.** A volume
  whose root directory does not have the group and mode the kubelet
  expects gets every file changed once, the key among them, and the hub
  then refuses the key until its mode is 0600 again. The same holds for a
  volume whose driver shows every file with one fixed mode: the hub does
  not start there, from the first start on. Both are written in the
  installation guide.
- **With `persistence.enabled: false` every pod has a new CA.** That
  setting was for tests only before, and is more so now.
- **A CA from somewhere else** (made by `pki`'s rules: ECDSA P-256,
  self-signed, PKCS #8) can be put in place as the two files before the
  first start. The chart gives no help with it.
- **Running the gateway as a separate Deployment** needs the CA where
  that pod can read it, and a decision on which process may sign. The
  chart refuses separate roles today for the store's sake; that decision
  comes with the store that allows them.
- **No hardware module or key service** is ruled out by this: the two
  settings name files, and a signer of another kind gets settings of its
  own ([ADR-0035](0035-link-ca.md)).

Later: the certificate (never the key) is also recorded in the store, for
processes that do not serve the link
([ADR-0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md)).
