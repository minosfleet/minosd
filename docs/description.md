# The cluster description

A cluster description is one YAML file that says what a cluster should
be: its versions, its machines and layers of Talos documents for them.
`minosctl describe` checks it and renders each machine's configuration
on your machine. `push` keeps it on the hub, as written.

A pushed description becomes the cluster's intent, which the agent
compares and the manage mode applies.

## The file

```yaml
apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: prod-eu
spec:
  endpoint: https://10.9.0.10:6443
  versions:
    talos: v1.14.7
    kubernetes: v1.36.3
    contract: v1.14        # the Talos configuration contract layers are validated for
    # allowDowngrade: true # only if an older version is meant (see plan)
  secrets:
    bundle: secrets.yaml   # as talosctl gen secrets writes it; never sent anywhere
  base: generated          # or imported
  values:
    zone: eu-1
  machines:
    - name: cp-1
      match: {uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}
      role: controlplane
    - name: w-1
      match: {hostname: w-1}
      role: worker
      groups: [gpu]
  layers:
    - to: all
      file: patches/all.yaml
    - to: {role: worker}
      file: patches/workers.yaml
    - to: {group: gpu}
      file: patches/gpu.yaml
    - to: {machine: w-1}
      file: patches/w-1.yaml
      replace:
        - ResolverConfig:nameservers
```

- **Machines** are matched by exactly one key: `uuid`, `hostname`,
  `address`, `mac` or `serial`. Two machines cannot share a key. A
  placeholder (an all-zero UUID, a serial such as `Default string`) and
  a serial in a UUID's form are refused. `uuid` stays in the file: a hub refuses it, since Talos
  derives the key of a disk encrypted with `nodeID` from it.
- **Layers** are plain Talos YAML, one or more documents, in Talos's
  strategic-merge form, as `talosctl` takes patches. A layer goes to
  `all`, a `role`, a `group` or one `machine`.
- **Order.** Each machine gets its base, then the layers that reach it
  by rank: all, role, group, machine. Within a rank they go in the
  file's order. Narrower wins, wherever it is listed.
- **`replace`** names paths the layer replaces whole: what came before
  is deleted first. Talos appends most lists, so without it a machine
  layer's nameservers would be added to the shared ones. A path is
  `machine.network.nameservers` in the machine configuration, or
  `Kind:path` in another document. The path must exist before the
  layer, or the render fails. The hub does not apply `replace` yet:
  `push` refuses it, `render` keeps it.
- **`!var name`** on a value takes it, as a string, from `spec.values`,
  or from `--values FILE`, which wins. An unset variable fails.
- **The base.** `generated` is Talos's generator for the contract, the
  Kubernetes version and the endpoint, with your secrets bundle. The
  Talos version is checked and not rendered: the generated base names no
  installer image. `imported` is each machine's current
  configuration, for a cluster that ran before it was described. Its
  role and cluster name must be the description's, and its endpoint
  too when `spec.endpoint` is given.

A layer is refused where the hub refuses a secret (a field Talos
redacts, a private key), and must pass Talos's validation for the
contract's line.

## Commands

```sh
minosctl describe validate -f cluster.yaml
minosctl describe render -f cluster.yaml --out rendered/ --patches patches-out/
sops exec-file secrets.sops.yaml 'minosctl describe render -f cluster.yaml --out rendered/ --secrets {}'
minosctl describe render -f cluster.yaml --base current/ --out rendered/   # base: imported
```

`render` writes `rendered/<machine>.yaml` and `rendered/sha256sums`.
The same inputs give the same bytes with the same minosctl. The files
hold the cluster's keys: the directory and the files are made readable
by you alone. With `--patches`, each machine's patches are written in
order, a `replace` as a `$patch: delete` file before its layer; a
machine's patches of an earlier run are removed. `--out`, `--patches`,
`--base` and the description's directory are different directories,
and the first two are made readable by you alone. Applied with `talosctl` over the same base, they give the same
configuration. You can leave minosd at any time with them.

```sh
minosctl describe plan -f cluster.yaml --cluster-id ID
```

`plan` reads the cluster and its description from the hub, sends
nothing and changes nothing. It lists the files a push would add,
change or remove. For Talos and Kubernetes it says whether the file's
version is what the cluster runs, an upgrade, or older. It compares
with the newest version the machines report, or the hub's last
finished upgrade when that is newer. An older version exits 1 unless
`versions.allowDowngrade` is true, so a file nobody updated after an
upgrade fails in CI before it is applied. With `--detailed-exitcode`
it exits 2 when there is a change to make, as Terraform's plan.

A push starts no upgrade. When the file's version is newer than a
machine runs, `plan` and `push` say the upgrade waits for a person, the
bell rings once for that description version, and the description's
card offers "Upgrade to VERSION…" to operators: the usual wizard, at
that version, with its checks.

```sh
minosctl describe push -f cluster.yaml --cluster-id ID
minosctl describe pull --cluster-id ID --out cluster/
```

`push` checks the files as the hub does, then sends the description
file and the layer files it names, byte for byte. Nothing is sent, and
the hub keeps nothing, when one holds key material or a secret field,
when a machine is named by its UUID, when the secrets bundle's file is
among them, or when a path is hidden (a dot first); every variable is
set in the file. `pull` writes the files back as pushed.
Both keep the version and each file's SHA-256 in
`.minosd-description.json`: a push over a description changed since
then is refused (pull again, or `--force`). So is a pull that would
replace a file edited since, or write into a directory that holds files
and no such record (hidden entries, as `.git`, aside); `pull --force`
replaces them. A layer file the description no longer names is removed
when unedited; edited, it is named, and kept under `--force`.
Keep that file out of git (`.gitignore`): committed, it makes the next
CI checkout's push refuse.
Only operators and admins of the cluster read the files.

A cluster with an intent and no description starts from `pull`: with
no description on the hub it writes the hub's export of the intent.
The intent's own text becomes a layer `to: all`, its role layers `to:
role`, a layer for one machine `to: machine`. Each machine is matched
by host name, or by address where the name stayed in the cluster;
`base: imported`; the newest versions the machines run. What the format cannot say (the whole form,
labels layers, removals) is left out and listed. Review it, then push
with `--replace-intent`: it replaces only the version pulled (in
`.minosd-description.json`; `--force`: any).

In the console, the Configuration page of a described cluster shows its
machines and layers in the file's order and offers its files, or the
export, as one archive ("Download as files").

Each push makes the cluster's intent its next version: role layers for
`to: all` and `to: role`, which reach every machine of the cluster of
that role, listed in the file or not; a layer for each member of a
group and for each machine, matched in the cluster by its key; in the
order above. A machine's own or group layer reaches it only with the
`role` the file gives; else no apply is made, and `describe plan` says
so. A machine with neither layer is not compared with its role. The first push over an intent written
apart needs `--replace-intent`. While a description is kept, only a push
changes the intent; its other writes are refused until the description
is deleted (the card's "Delete the description…", or `minosctl describe
delete --version N`), which leaves the intent as last rendered. A push over an
intent imported whole is refused, as is one rendering to more than 100
layers, or past the 256 KiB the agent reads at once (with 512 bytes a
layer).

With `base: generated` the intent is the cluster as Talos's generator
gives it for the contract, plus the layers: it holds no text of its own,
and the machine's name, endpoint and keys stay the machine's. It reaches
only the described machines, each as matched now by its keys and role;
a machine added by hand and not described is left alone. The first
apply returns what the description does not state to Talos's defaults:
the apply names those paths (`returnsToDefault`) and waits for you to
acknowledge them. Describe a value to keep it. A push of `base:
generated` needs an agent that says it builds such an intent (409,
`settings-not-built`, until it does); `base: imported` keeps each
machine's configuration and changes only what the layers set.
Deleting the description keeps the intent over the machines matched
then.

## Who leads

By default the hub leads: a push by any operator of the cluster is
taken. To make a pipeline the only writer, create a token for it and
move the lead, signed in as yourself (`minosctl login`; no other token
may move it):

```sh
minosctl token create --description CI --role operator --cluster-id ID --limit description
minosctl lead external --cluster-id ID --source "git: org/fleet" --writer-id tk-...
minosctl lead show --cluster-id ID
```

A token with the `description` limit can read the cluster, its intent
and its description, and push the description; nothing else. The lead
stays `pending` until that token pushes a description equal to the one
on the hub (or to the export, when there is none): the same versions
and the same rendered layers, byte for byte; names, files and comments
do not count. A push that differs is refused (409, `lead-not-equal`)
with the differences, and nothing is saved. Then the lead is `active`,
and every other push or delete of the description is refused (409,
`led-elsewhere`, naming the source). `minosctl lead hub` takes the
lead back at any time and deletes the writer's token. Do not put a
credential in `source`: every viewer of the cluster reads it.

A pending lead keeps the writer's last refused version as an offer:
`lead show` says when, and how it differed (to operators; viewers see
the count). If the repository is right and the hub is not, take it:
`minosctl lead take --cluster-id ID --etag E`, with the etag `lead
show` printed.
Run the CI job again: the version that compares as the offer did is
saved and moves the lead; any other becomes the new offer. A change on
the hub's side since the offer voids it. A take binds the versions and
the rendered layers; the file's other fields are saved as sent. Nothing is
applied until you ask, as with any version.

## Not yet

Rendering the Talos version, the rollout, image schematics, groups
chosen by node labels, an upgrade started by the file alone, and the hub
applying `replace`. These come with
the parts of minosd that act on them.
