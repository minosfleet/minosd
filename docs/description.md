# Configuration files

A cluster's configuration can live in files, in Git or anywhere else:
`cluster.yaml` says its versions, its machines and which patches of Talos
documents they get. `minosctl config` checks the files and renders each
machine's configuration on your machine. `push` saves them in minosd, as
written, and they become the cluster's configuration.

Until 0.2.0-alpha.23 these commands were `minosctl describe`, `lead` and
`intent`; the old names still work.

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
    contract: v1.14        # the Talos configuration contract patches are validated for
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
- **Patches** (`layers`) are plain Talos YAML, one or more documents, saying only
  what differs from Talos's defaults. A patch goes to
  `all`, a `role`, a `group` or one `machine`.
- **Order.** Each machine gets its base, then the patches that reach it
  by rank: all, role, group, machine. Within a rank they go in the
  file's order. Narrower wins, wherever it is listed.
- **Tags**: `!replace`
  on a map replaces it whole, `!remove` removes the value, `!kept`
  leaves the machine's own (a registry password). A narrower patch's
  list replaces a broader one's. Tell your editor of the tags
  (`yaml.customTags` in VS Code).
- **`replace`** names paths the patch replaces whole, as `!replace` on
  the value does. Only `render` takes it: `push` refuses it.
- **`!var name`** on a value takes it, as a string, from `spec.values`,
  or from `--values FILE`, which wins. An unset variable fails.
- **The base.** `generated` is Talos's generator for the contract, the
  Kubernetes version and `spec.endpoint` (only `render` needs it; an
  export has none), with your secrets bundle.

A patch is refused where the hub refuses a secret (a field Talos
redacts, a private key), and must pass Talos's validation for the
contract's line.

## Commands

```sh
minosctl config validate -f cluster.yaml
minosctl config render -f cluster.yaml --out rendered/ --patches patches-out/
sops exec-file secrets.sops.yaml 'minosctl config render -f cluster.yaml --out rendered/ --secrets {}'
minosctl config render -f cluster.yaml --base current/ --out rendered/   # with !kept values
```

`render` writes `rendered/<machine>.yaml` and `rendered/sha256sums`.
The same inputs give the same bytes. The files hold the cluster's keys:
only you can read them. `--patches` writes each machine's in order: what
the merged patches remove, then what they set; an earlier
run's are removed. `!kept` values are read from `--base DIR`, the
machines' current configurations. `--out`, `--patches`, `--base` and
the directory of `cluster.yaml` must differ.
Applied with `talosctl` over the same base, the patches give the same
configuration: you can leave minosd with them.

```sh
minosctl config plan -f cluster.yaml --cluster-id ID
```

`plan` changes nothing. It prints what a push would change against the
files saved in minosd: each field, by file, with its old and
new value and the machines. A value is printed when it is a number, a yes
or no, a node's label, or on the reviewed list of harmless fields; else
`(not shown)`, since a job's log has more readers than the files. An
error of the check is Talos's own sentence and may quote the value it
refuses.

Then the hub checks each machine's patches with Talos, over the defaults
of the file's contract, as the agent does. What a machine cannot take is
an error with its file and line; `plan` exits 1, so CI fails before the
merge. `push` runs the same check and saves nothing on an error, unless given
`--allow-errors`. An older hub has no such check; `plan` says so.

For Talos and Kubernetes it says whether the file's
version is what the cluster runs, an upgrade, or older than the newest
reported or last upgraded to. Older exits 1 unless `versions.allowDowngrade` is true,
so a file nobody updated after an upgrade fails in CI.
With `--detailed-exitcode` it exits 2 when there is a change to make.

A push starts no upgrade. When the file's version is newer than a
machine runs, `plan` and `push` say so. The clusters
list, the alerts and the Upgrades page say "v1.37.2 requested", the
bell rings once, and "Review upgrade" opens the wizard, where you start
it.

```sh
minosctl config push -f cluster.yaml --cluster-id ID
minosctl config pull --cluster-id ID --out cluster/
```

`push` checks the files as the hub does, then sends `cluster.yaml`
and the files it names, byte for byte. Nothing is sent
when one holds key material or a secret field, when a machine is named by its UUID, when the secrets bundle's file is
among them, or when a path is hidden (a dot first); every variable is
set in the file. `pull` writes the files back as pushed.
Both keep the version and each file's SHA-256 in
`.minosd-description.json`: a push over files changed since
then is refused (pull again, or `--force`). So is a pull that would
replace a file edited since, or write into a directory that holds files
and no such record (hidden entries aside); `pull --force`
replaces them. A file of patches no longer named is removed when unedited,
else kept.
Keep that file out of git (`.gitignore`): committed, it makes a CI's
next push refuse. A CI pushes with `--force`.
Only the cluster's operators and admins read the files.

A cluster with a configuration and no files starts from `pull`: it
writes an export of the configuration.
Each machine is matched
by host name, or by address where that is hidden or ambiguous;
the versions are the newest they run. It names
the machines the configuration covers. What the format cannot say (patches
by node labels) is listed. Review it, then push
with `--replace-config`: it replaces only the version pulled (in
`.minosd-description.json`; `--force`: any).

The console's Configuration page shows the machines and patches and
offers the files, or the export, as one archive.

An earlier release's `base: imported`, over each machine's own
configuration, is refused. `minosctl config convert
--cluster-id ID --out new/` has the agent read the machines and writes
new files with `base: generated`: what differs from Talos's
defaults, as patches. It says what a push would change, and which
machines were not read or run something else than they should. Groups,
variables and comments are not carried over. Review it, then push.

Each push makes the configuration's next version: role patches for
`to: all` and `to: role`; a patch for each member of a
group and for each machine, matched in the cluster by its key; in the
order above. A machine's own or group patch reaches it only with the
`role` the file gives; else no apply is made, and `config plan` says
so. The first push over a configuration not
made from files needs `--replace-config`. While files are saved, only a push
changes the configuration; other writes are refused until the files
are deleted ("Stop managing from files…" on the Configuration page, or `minosctl config
delete --version N`), which leaves the configuration as it was. A push
rendering to more than 100
patches, or past the 256 KiB the agent reads at once (with 512 bytes a
patch), is refused.

The configuration is Talos's generated one
plus the patches, for the machines of the file as matched now (last
matched, once it is deleted). `push` and `plan` refuse a patch that
sets an image upgrades own (`machine.install.image`) or the cluster's
name, id or endpoint; `render` keeps it. The first apply returns
what is left out to Talos's defaults (`returnsToDefault`). Where config
imports are forbidden the agent only counts such fields: add them to the files or
remove them first.

## Managing from Git

By default the configuration is managed in minosd: any operator of the
cluster may push. To let only a pipeline push, create a CI token and make
Git the source, signed in as yourself (`minosctl login`; no other token
may do it):

```sh
minosctl token create --description CI --role operator --cluster-id ID --limit description
minosctl config source external --cluster-id ID --source "git: org/fleet" --writer-id tk-...
minosctl config source show --cluster-id ID
```

The token lasts 30 days unless `--expires-in` says otherwise (at most
366). Then every push is refused until `config source external` names a new
one, or `config source hub`.

A token with the `description` limit can read the cluster and
its configuration, and check and push the files; nothing else. The source
stays `pending` until that token pushes files equal to those
in minosd (or to the export, when there is none): the same versions,
machines and rendered patches, byte for byte;
names, files and comments do not count. A push that differs is refused
(409, `lead-not-equal`) with the differences, and nothing is saved. Then the source is `active`,
and every other push or delete of the files is refused (409,
`led-elsewhere`, naming the source). `minosctl config source hub` stops
managing from Git and deletes the CI token. Put no
credential in `source`: viewers read it.

A pending source keeps the last refused version from Git:
`config source show` says when, and how it differed (viewers see the count). If
the repository is right, accept it:
`minosctl config source take --cluster-id ID --etag E`, with the etag
`config source show` printed.
Run the CI job again: the version that compares as the accepted one did is
saved and makes the source active; any other is kept in its place. A change
in minosd since then voids it. Accepting binds what is compared;
the file's other fields are saved as sent. Nothing is applied until you
ask.

## Not yet

Rendering the Talos version, the rollout, image schematics, groups
chosen by node labels, and an upgrade started by the file alone.
