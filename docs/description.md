# The cluster description

A cluster description is one YAML file that says what a cluster should
be: its versions, its machines and layers of Talos documents for them.
`minosctl describe` checks it and renders each machine's configuration
on your machine. `push` keeps it on the hub, as written.

A pushed description becomes the cluster's intent.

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
  base: generated          # Talos's defaults for the contract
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
```

- **Machines** are matched by exactly one key: `uuid`, `hostname`,
  `address`, `mac` or `serial`. Two machines cannot share a key. A
  placeholder (an all-zero UUID, a serial such as `Default string`) and
  a serial in a UUID's form are refused. `uuid` stays in the file: a hub refuses it, since Talos
  derives the key of a disk encrypted with `nodeID` from it.
- **Layers** are plain Talos YAML, one or more documents, saying only
  what differs from Talos's defaults. A layer goes to
  `all`, a `role`, a `group` or one `machine`.
- **Order.** Each machine gets its base, then the layers that reach it
  by rank: all, role, group, machine. Within a rank they go in the
  file's order. Narrower wins, wherever it is listed.
- **Tags**: `!replace`
  on a map replaces it whole, `!remove` removes the value, `!kept`
  leaves the machine's own (a registry password). A narrower layer's
  list replaces a broader one's. Tell your editor of the tags
  (`yaml.customTags` in VS Code).
- **`replace`** names paths the layer replaces whole, as `!replace` on
  the value does. Only `render` takes it: `push` refuses it.
- **`!var name`** on a value takes it, as a string, from `spec.values`,
  or from `--values FILE`, which wins. An unset variable fails.
- **The base.** `generated` is Talos's generator for the contract, the
  Kubernetes version and `spec.endpoint` (only `render` needs it; an
  export has none), with your secrets bundle.

A layer is refused where the hub refuses a secret (a field Talos
redacts, a private key), and must pass Talos's validation for the
contract's line.

## Commands

```sh
minosctl describe validate -f cluster.yaml
minosctl describe render -f cluster.yaml --out rendered/ --patches patches-out/
sops exec-file secrets.sops.yaml 'minosctl describe render -f cluster.yaml --out rendered/ --secrets {}'
minosctl describe render -f cluster.yaml --base current/ --out rendered/   # with !kept values
```

`render` writes `rendered/<machine>.yaml` and `rendered/sha256sums`.
The same inputs give the same bytes. The files hold the cluster's keys:
only you can read them. `--patches` writes each machine's in order: what
the merged layers remove, then what they set; an earlier
run's are removed. `!kept` values are read from `--base DIR`, the
machines' current configurations. `--out`, `--patches`, `--base` and
the description's directory must differ.
Applied with `talosctl` over the same base, the patches give the same
configuration: you can leave minosd with them.

```sh
minosctl describe plan -f cluster.yaml --cluster-id ID
```

`plan` changes nothing. It prints what a push would change against the
description the hub keeps: each field, by layer file, with its old and
new value and the machines. A value is printed when it is a number, a yes
or no, a node's label, or on the reviewed list of harmless fields; else
`(not shown)`, since a job's log has more readers than the files. An
error of the check is Talos's own sentence and may quote the value it
refuses.

Then the hub checks each machine's merged layers with Talos, against the
documents that machine holds. What a machine cannot take is an error with
its file and line, and `plan` exits 1, so CI fails before the merge.
`push` runs the same check and saves nothing on an error, unless given
`--allow-errors`. An older hub has no such check; `plan` says so.

For Talos and Kubernetes it says whether the file's
version is what the cluster runs, an upgrade, or older than the newest
reported or last upgraded to. Older exits 1 unless `versions.allowDowngrade` is true,
so a file nobody updated after an upgrade fails in CI.
With `--detailed-exitcode` it exits 2 when there is a change to make.

A push starts no upgrade. When the file's version is newer than a
machine runs, `plan` and `push` say a person starts it. The clusters
list, the alerts and the Upgrades page say "v1.37.2 requested", the
bell rings once, and "Review upgrade" opens the wizard.

```sh
minosctl describe push -f cluster.yaml --cluster-id ID
minosctl describe pull --cluster-id ID --out cluster/
```

`push` checks the files as the hub does, then sends the description
file and the layer files it names, byte for byte. Nothing is sent
when one holds key material or a secret field, when a machine is named by its UUID, when the secrets bundle's file is
among them, or when a path is hidden (a dot first); every variable is
set in the file. `pull` writes the files back as pushed.
Both keep the version and each file's SHA-256 in
`.minosd-description.json`: a push over a description changed since
then is refused (pull again, or `--force`). So is a pull that would
replace a file edited since, or write into a directory that holds files
and no such record (hidden entries aside); `pull --force`
replaces them. A layer file no longer named is removed when unedited,
else kept.
Keep that file out of git (`.gitignore`): committed, it makes a CI's
next push refuse. A CI pushes with `--force`.
Only the cluster's operators and admins read the files.

A cluster with an intent and no description starts from `pull`: it
writes the hub's export of the intent.
Each machine is matched
by host name, or by address where that is hidden or ambiguous;
the versions are the newest they run. It names
the machines the intent covers. What the format cannot say (labels
layers) is listed. Review it, then push
with `--replace-intent`: it replaces only the version pulled (in
`.minosd-description.json`; `--force`: any).

The console's Configuration page shows the machines and layers and
offers the files, or the export, as one archive.

An earlier release's `base: imported`, over each machine's own
configuration, is refused. `minosctl describe convert
--cluster-id ID --out new/` has the agent read the machines and writes
the description over `base: generated`: what differs from Talos's
defaults, as layers. It says what a push would change, and which
machines were not read or run something else than was asked. Groups,
variables and comments are not carried over. Review it, then push.

Each push makes the intent's next version: role layers for
`to: all` and `to: role`; a layer for each member of a
group and for each machine, matched in the cluster by its key; in the
order above. A machine's own or group layer reaches it only with the
`role` the file gives; else no apply is made, and `describe plan` says
so. The first push over an intent written
apart needs `--replace-intent`. While a description is kept, only a push
changes the intent; its other writes are refused until the description
is deleted (the card's "Delete the description…", or `minosctl describe
delete --version N`), which leaves the intent as last rendered. A push
rendering to more than 100
layers, or past the 256 KiB the agent reads at once (with 512 bytes a
layer), is refused.

The intent is Talos's generated configuration
plus the layers, for the described machines as matched now (last
matched, once it is deleted). `push` and `plan` refuse a layer that
sets an image upgrades own (`machine.install.image`) or the cluster's
name, id or endpoint; `render` keeps it. The first apply returns
what is left out to Talos's defaults (`returnsToDefault`). Where config
imports are forbidden the agent only counts such fields: describe or
remove them first.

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

The token lasts 30 days unless `--expires-in` says otherwise (at most
366). Then every push is refused until `lead external` names a new one,
or `lead hub`.

A token with the `description` limit can read the cluster, its intent
and its description, and check and push the description; nothing else. The lead
stays `pending` until that token pushes a description equal to the one
on the hub (or to the export, when there is none): the same versions,
machines and rendered layers, byte for byte;
names, files and comments do not count. A push that differs is refused
(409, `lead-not-equal`) with the differences, and nothing is saved. Then the lead is `active`,
and every other push or delete of the description is refused (409,
`led-elsewhere`, naming the source). `minosctl lead hub` takes the
lead back and deletes the writer's token. Put no
credential in `source`: viewers read it.

A pending lead keeps the writer's last refused version as an offer:
`lead show` says when, and how it differed (viewers see the count). If
the repository is right, take it:
`minosctl lead take --cluster-id ID --etag E`, with the etag `lead
show` printed.
Run the CI job again: the version that compares as the offer did is
saved and moves the lead; any other becomes the new offer. A change on
the hub's side since the offer voids it. A take binds what is compared;
the file's other fields are saved as sent. Nothing is applied until you
ask.

## Not yet

Rendering the Talos version, the rollout, image schematics, groups
chosen by node labels, and an upgrade started by the file alone.
