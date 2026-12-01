# The hub's store lost, on a real stand

`make stand-wipe` is the end-to-end stand test (`make stand-e2e`,
`internal/attach/stande2e_test.go`) with the hub's store lost twice
between the first view of the cluster and the detach. It checks what the
operator's documentation promises ([the hub lost its
state](../faq.md#the-hub-lost-its-state-what-now)): the clusters lose
nothing, and once a cluster is attached to the new hub, the hub shows the
same view of it as before, read from the cluster. The code is
`internal/attach/stande2e_wipe_test.go`.

## The two losses

| Loss | What is deleted | What the new hub has |
|---|---|---|
| 1 | the store's files (`minosd.db`, its `-wal` and `-shm`) | the same link CA, loaded from its two files |
| 2 | the store's files and the link CA's two files | a new link CA |

The first is the realistic case: a database volume lost, the CA's two
files restored from their backup. The second is everything lost. In both,
the agent that runs in the cluster still holds a certificate of a binding
the new hub has no record of, and the recovery is the same.

Each loss, in order:

1. The API's view of the cluster is read from the old hub (below).
2. The hub is stopped. Its store files and its log are scanned for the
   run's tokens and the cluster's key material (below), since they are
   deleted next. The files to delete are refused unless each is in the
   test's own directory.
3. The hub starts again on the same addresses with an empty store. The
   test checks that the CA is the old one after loss 1 and a new one after
   loss 2.
4. As after an install: the person signs in, makes a token, and finds no
   cluster; the API creates the cluster under the same name and a join
   token.
5. The owner runs `minosctl detach` with the record file of the earlier
   attach; it needs no hub. The cluster is then compared with the snapshot
   taken before the first attach: the difference must be what Talos itself
   leaves.
6. The owner runs `minosctl attach --apply` with the new cluster's id and
   join token and the hub's CA certificate file.
7. Once the API shows a view, it is held against what `talosctl` and
   `kubectl` read from the cluster, as in `make stand-e2e`, and against
   the view read in step 1.

`STAND_PLANT=wipe` adds a Talos version no machine runs to the view read
before the first loss; the run must fail with `PLANT wipe CAUGHT by the
comparison of the views before and after a loss`.

After the second loss the run goes on to the detach and the comparison
with the snapshot taken before the first attach, exactly as
`make stand-e2e`.

## What is compared

The view is what the API answers for the cluster, its machines and its
health, as JSON, flattened to one line per field. Left out,
because they are the hub's own and not read from the cluster:

- the cluster's `id`, `createdAt`, `etag`, `attachment.attachedAt`,
  `attachment.lastSeenAt` and `observed.observedAt`;
- each machine's `id`, `clusterId` and `lastSeenAt`;
- the health's `clusterId` and `observedAt`;
- the cursors of the pages.

A machine's id is derived from the cluster's id, so it differs between the
two hubs: wherever a machine id appears (health conditions, etcd members),
it is replaced by the machine's hostname before the
comparison. Lists are compared sorted, since the hub lists machines by
their ids.

Everything else must be equal: the cluster's name, the attachment's state
and mode (and the agent's version, when the API shows one; on the stand it
did not), the observed health, Kubernetes and Talos versions, the machine
counts; each machine's hostname, addresses, role, stage, readiness and
versions; the health's status, conditions and etcd members. On the first
stand run that passed (Talos 1.14.5, two machines) that was 43 fields,
and the view was back 4 seconds after `minosctl attach` began, 20 seconds
after the hub was stopped. After a clean stop the store was one file:
SQLite had folded its write-ahead log back in.

A difference is read again after the agent's next report, up to three
times, since a live cluster may change between two reads; one that stays
fails the run.

## The scan for the cluster's key material

Every stand end-to-end run (`stand-e2e`, `stand-faults`, `stand-wipe`)
reads the cluster's keys at its start, from the owner's side: the machine
configuration of the first control plane machine, read with the stand's
own talosconfig. They are held in memory, never written or printed. The
kinds, with the ones the run refuses to go without marked:

- the Talos API CA key (required), the Kubernetes CA key (required), the
  aggregator CA key, the service account key (required), the etcd CA key
  (required);
- the cluster secret (required), the bootstrap token (required), the
  machine token, the etcd encryption secrets.

Talos 1.13 keeps them all in the `v1alpha1` document. Talos 1.14 moved
most of them to documents of their own (`KubeAPIServerCAConfig`,
`KubeAggregatorCAConfig`, `KubeServiceAccountConfig`,
`DiscoveryIdentityConfig`, `KubeEtcdEncryptionConfig`), where a key is
PEM text rather than base64 of it; the scan reads both places and both
forms. A required kind found in neither stops the run before it
changes anything, and so does a key in neither form: the first two runs
on Talos 1.14 stopped there, when only the places and the form of 1.13
were known.

Each is looked for in several forms. A run of bytes is looked for as
bytes, in hex (lower and upper case), in base64 and base64url, and as the
decimal list a Go program prints for a byte slice. For a key:

- the whole key: as the configuration holds it (base64 of the PEM text, or
  PEM text in the documents of Talos 1.14), the PEM text, the PEM body on
  one line, and the DER in every encoding above;
- its private values, found by parsing the key: the seed of an Ed25519
  key, the scalar of an ECDSA key, the private exponent and the primes of
  an RSA key. Each value in every encoding above, its first and last 16
  bytes in every encoding above, and every run of 16 characters of the PEM
  body that encodes private bytes only. No part is taken from the public
  point or the modulus, which the key's certificate also holds: a
  certificate or a public key is never a hit. A key that does not parse
  stops the run.

A token or a secret: the value in every encoding above, its last 16
characters, and, when it is base64, the bytes it decodes to in every
encoding above. The whole machine configuration is looked for as talosctl
gives it and in base64 and base64url.

What is scanned: the hub's store files and its log (before each loss and
at the end), the whole log of the agent's pods (before each detach), what
`minosctl attach` and `minosctl detach` printed, and what the API
answered. A hit fails the run and names the file or the text, the kind of
key and the form, never the value; a text with a hit is not printed.
`STAND_PLANT=keys` puts 16 characters of the PEM body of the Kubernetes CA
key, over its private scalar, into what the test read of the agent's log,
and the run must fail with
`PLANT keys CAUGHT by the key scan of the agent's log`.

The scan proves what it looks for and nothing more: a key encrypted, or
split across lines in a form not listed here, is not found. The agent
sends no value off its allow-list in clear, and the store holds hashes of
the tokens it issues, so a hit means a value left the cluster or the run
in a form it should not have.

## What it does not cover

- The agent is not left running across the loss without a detach: the
  documented recovery detaches and attaches again, and that is what is
  tested. An agent that meets a hub with no record of its binding stops
  and waits for a new join token in its Secret ([the
  agent](../agent.md)); that path is not part of this test.
- A database restored from an old backup is not tried.
- The history of changes and the audit log are the hub's own and are lost
  with the store; they are not compared.
