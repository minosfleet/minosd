# Changelog

Each release upgrades in place from the previous one. Every version has
**Upgrade notes**, even if they say "None".

## Unreleased

### Changes

- minosd never takes a cluster whose agent runs in a Kubernetes Deployment
  to Talos 1.15 or later, nor one whose agent's form the hub cannot tell:
  a request or a check of such a target is refused (`agentFormMove`, 422),
  the target's path check fails with the same reason, a request already
  waiting ends at once as `pathRefused` with `refusedBecause:
  agentFormMove` and is never handed to the agent, and the agent refuses
  such an upgrade by itself. The way is to detach, upgrade with `talosctl` and attach again.
  A cluster of that form whose machines already run 1.15 is shown with
  `observed.agentFormMove`.
- A document whose name starts with `minosd-agent`, of any kind and case,
  is left out of every read of a machine's configuration: the comparison,
  the report and a config import show the rest, and the import gives that
  machine no settings and says `agentDocument`. An apply or a Kubernetes
  upgrade refuses such a machine when it would write to it
  (`documentNotShown`, `imageNotBuilt`): the document is never removed or
  changed. Where such a machine is only read (a control plane for the
  settling time or the cluster's secrets bundle, one left out of a
  Kubernetes upgrade, and every machine of a Talos upgrade, whose
  installer's check sees the rest only), the rest is read and the work goes
  on.
- minosd is built with the Talos 1.15.0 library and still supports Talos 1.13
  and 1.14 only: a 1.15 target is listed and cannot be asked for, a
  configuration document or field only 1.15 knows is refused, and a 1.15
  machine's configuration is left out of the report; the rest of its
  cluster is reported.
- A machine of Talos 1.15 is shown with the kubelet it runs, read from the
  running kubelet, where it showed none. A Kubernetes upgrade of its cluster
  is no longer refused as if the versions were unknown; it is judged by the
  same rules as any other, Talos support among them.
- A text for Talos 1.13 or 1.14 is still checked by the rules of those
  lines: what only Talos 1.15 refuses or warns of is not said of it. One
  1.15 rule stays: an external volume named as a user or existing volume is
  refused. A 1.13 or 1.14 machine that has such a pair is reported but gets
  no apply or upgrade through minosd: delete one of the two with `talosctl
  patch` and add it again under another name.
- Before a 1.13 or 1.14 upgrade only the kernel arguments are checked: a
  1.14.7 target no longer gets the installer's full check of the
  configuration, which runs only for the library's own release.
- An apply is refused while any control plane runs a Talos older than the
  configuration's contract, chosen or not: a machine built for a contract
  trusts only a control plane of its line or later.
- An upgrade to Talos 1.15 will be refused for a machine with an extension
  configuration file at a mount path 1.15 does not take, or with a volume
  encrypted with a TPM key that is not ready: on 1.15 its kubelet would not
  start.
- A YAML date written without quotes in a field Talos keeps untyped is said
  to be an error of the Talos library, not a failure of the hub. A machine
  whose configuration holds one, on every line, is reported with its
  configuration not understood and gets nothing applied: quote the date
  with `talosctl patch`.
- The trace exporter (off unless an endpoint is set) is OpenTelemetry 1.48.0,
  which fixes three moderate advisories. The nearest to a hub: a malformed
  `OTEL_EXPORTER_OTLP_HEADERS` had a piece of the value printed.
- What the API answers when it refuses something is said in the console's words:
  what is wrong, then what to do. `minosctl` shows the same texts.
- A Kubernetes upgrade of a single control plane on Talos 1.13 no longer changes
  hands when the scheduler's change takes the API server away: while it works on a
  request the agent does without the API for almost four minutes, not 75 seconds. Such
  an upgrade took some 13 minutes longer when the agent's other pod took it over. The
  price: when a machine dies with the agent at work on a request, the other pod goes
  on after four minutes, not 100 seconds.
- The upgrade wizard no longer passes a version the agent then refuses: on a
  machine of Talos before 1.13, and where an API server, controller manager or
  scheduler runs a Kubernetes the Talos version does not support while every
  kubelet runs one it does. While those versions are not known, as when one of
  them is not ready or no control plane is listed yet, the wizard says so
  instead of passing the version. A pre-release of the target version no longer
  hides a Talos too old to upgrade.
- In a Kubernetes upgrade the agent no longer takes a healthy controller manager
  or scheduler for a broken one when it stopped only because the Kubernetes API
  was away. On Talos 1.13 the change of the scheduler restarts the API server
  too: on a single control plane the API is away for a minute or two, and Talos
  may take the scheduler's change back after ten minutes, not early.
- A Kubernetes upgrade keeps a new API server, controller manager or scheduler
  only once its pod's status can no longer be one from before. Talos may say an
  older one for some 15 s, or for as long as the Kubernetes API is away: a change
  made again after Talos took it back could be kept before its pod had started.
  After an outage of the API a change is kept up to a minute later.
- The upgrade wizard says when machines run a Talos older than 1.13 and that
  `talosctl` upgrades them first. Before, it said that the step was too long, or,
  for Kubernetes, to upgrade Talos, which minosd does not do there.
- The state of an apply or an upgrade is read whole in the history's table, also
  where the system's font is wide.
- A Kubernetes upgrade of some machines is refused at once when the Talos of any
  machine does not support the version or is not known. Before, minosd took it
  and the agent refused it.
- The check of a configuration no longer shows an error Talos finds on every
  machine as a warning about some machines, where Talos finds several errors in
  one document.
- An edit in Settings goes to the part of the configuration that gives the value,
  where one part does. Before, an edit made while an apply had reached only some
  machines was offered a new patch for just those that had the value shown.
- `minosctl detach` and `minosctl attach` write nothing to a machine that runs a
  change it has not kept, as during an apply or an upgrade. Before, they kept that
  change for good, whether it was healthy or not, and Talos no longer took it
  back. After a boot Talos does not say whether a change is kept: a machine that
  anything was applied to since, and nothing kept, is refused too, and the
  command says what to do.
- A setting can move from the machine configuration to its own document in one
  change, as node labels from `machine.nodeLabels` to a `KubeNodeConfig`, on a
  cluster first configured on Talos 1.13. The agent refused it on every machine
  with "Talos keeps this field".
- The check of a configuration, `minosctl config plan` included, says before
  the save that removing a field does nothing where the setting is in another
  document. Before, only the comparison said so, after the save.
- `minosctl config plan` and `config push` judge a configuration over the
  defaults of its contract, as the agent builds the machines, and not by the
  documents they hold now. They no longer warn about conflicts the machines
  cannot have. With `--values` `minosctl` reads each file alone, and still does.
- The check of a configuration says every error first when there are more
  problems than it lists.
- Configuration files of a cluster first configured on Talos 1.13 may hold a document
  of 1.14, such as `KubeNodeConfig`, once `versions.talos` is 1.14: they are checked
  for that version, not for the contract's. So is a change of the contract in the API.
- The check of a patch before its save judges the whole configuration with the
  patch in its place, as the agent builds the machines. It no longer warns of
  conflicts the cluster cannot have, and says a removal that another patch makes
  useless before the save. In the API, `layerId` names the patch a text replaces.

### Upgrade notes

- Moving a setting to its own document needs the agent of this version.
- A client that sends a Talos upgrade of 1.15 or later for a cluster whose agent
  runs in a Deployment gets 422 with the rule `agentFormMove`.
- A configuration or a description saved with a document whose name starts
  with `minosd-agent` is refused after the upgrade and given to no agent. Such a
  description is read without the text of any of its files: take them from your
  own copy, use another name for the document, and save them again.

## 0.2.0-alpha.23

A pre-release for testing. An upgrade is checked before it is asked for, and
clusters whose CNI is an inline manifest can be upgraded. A configuration has one
form, settings. A pipeline learns before the merge whether a cluster would take
its files. The console speaks in short, usual words.

### Changes

- A Kubernetes upgrade takes a cluster whose Talos configuration carries
  manifests of any kind, as Talos's own guide installs Cilium. Before, the sync
  of the bootstrap manifests knew nine kinds, of `kube-system` or of no
  namespace, and the upgrade was refused. It deletes no Namespace and no
  CustomResourceDefinition.
- The upgrade's Checks step runs the start of the upgrade up to its plan and
  changes nothing: it names the flags, feature gates, admission plugins and APIs
  the version removes and the cluster uses, the machine a refusal is about, and
  the bootstrap manifests the sync would write. Each finding is accepted by a tick
  beside it, and the agent looks again at the start. The manifests may be left as
  they are. In the API: `upgrade-checks`, `acceptedFindings`,
  `bootstrapManifests`.
- The upgrade's page says why a machine goes last: the agent runs on it, and no
  other pod of the agent is ready to take over. A machine that waits is Pending
  and says what comes next.
- Settings are the only form of a configuration. Patches over a machine's own
  configuration and the whole configuration, the two older forms, are read and
  no longer written or applied; see the upgrade notes.
- The Talos version whose defaults a configuration is laid over can be changed
  when the configuration is saved (`contract`, in the API). No machine changes
  before an apply, and the comparison names what would go back to a default.
  Between 1.13 and 1.14 the apply is refused: 1.14 keeps the cluster's keys in
  documents of their own.
- Format keeps `!remove`, `!replace` and `!kept`. Before, a text with one of them
  was refused, or its comment was moved to another field.
- `minosctl config` holds every command for a cluster's configuration:
  `validate`, `render`, `plan`, `push`, `pull`, `convert`, `delete`, `source`,
  `format`, `migrate`. `describe`, `lead` and `intent` stay as names of the same
  commands, with the same exit codes.
- `minosctl config plan` names each field that changes, its old and new value and
  the machines, and asks the hub whether every machine would take the result. An
  error names the file, the line and the machines, and the plan exits 1; `push`
  saves nothing then, unless `--allow-errors` is given. Before, a pipeline was
  green for files no machine could be given.
- A machine changed outside minosd is said in the list of clusters, the alerts and
  the bell ("out of sync"), apart from a version nobody applied yet. The bell also
  names the upgrade a description asks for, once for each version. In the API:
  `leadBy`, `requestedUpgrades`, `changedOnMachine`.
- The console's words are shorter and are those of Kubernetes and Talos:
  configuration, patches, in sync and out of sync, applied, rolled back. Every
  choice of the console is one menu, with a search in a long list.
- "Update" of an agent is off while applying is paused, and says so with the way to
  the switch. Before, it was offered and the hub refused it.
- A configuration that covers its machines by name alone is given to the agent.
  Before, the machines were not compared.
- An import written in YAML's flow style is read; a page with a wide field stays
  inside a phone's screen; a cluster whose configuration is managed in files
  offers no Edit on its patches.

### Upgrade notes

- Upgrade the hub first, then the agents. An agent of alpha.22 answers no check of
  an upgrade: the console then says what it looks at when the upgrade starts.
- **A configuration saved in one of the two older forms becomes read-only.** It is
  shown as such, and nothing is compared with it or applied from it; the cluster
  itself is not touched. An import on its Configuration page replaces it, or delete
  it. A description with `base: imported` is refused: `minosctl config convert`
  writes it anew.
- The manage mode grants more: get, list, create, patch and delete of every object,
  which its rights over roles let it take before. An agent updated in place keeps
  the rights it has. Run `minosctl manage on` again before a Kubernetes upgrade of
  a cluster with manifests of its own; without it the upgrade ends
  `rightsMissing` before any machine.
- The API's break is that of the older forms: the `form` of an intent, the
  proposal, the preview, the differences of a read and taking one value of it are
  gone.
- Known: settings typed by hand into an empty configuration go to no machine
  after "Read machines", and no page says so: start with the import, or edit a
  value on the Settings page.
- Known: an edit on the Settings page while an apply runs may offer the role that
  still holds the old value. Look at the place it names, or wait for the apply.

## 0.2.0-alpha.22

A pre-release for testing. A new configuration is in the settings form, a
detached cluster can be attached to its record again, and a record stays with
its Kubernetes cluster. Refusals and reasons are said in words, by the line and
the field. The console shows whose agent can be updated.

### Changes

- A new configuration is of the settings form, except one a description with
  `base: imported` makes. An import saves settings where every machine's can be
  read, else the whole configuration, and says why. In the
  console a cluster without a configuration offers the import first, then a
  text by hand with its Talos version; a configuration that covers no machine
  says so and leads to the read. Configurations of the older forms stay as
  they are.
- In the console: an edit on the Settings page goes to the machines that have
  the value now: every machine, one role (its layer is made when there is none)
  or one machine. Before, it went to every machine unless a layer was picked.
  The review names the machines that would get the value for the first time. In
  the API a setting's value names its machines, the most common one too, and
  `role` when they are all the machines of one role.
- In the console: a change seen around an apply of the same machine is called
  that ("by the apply or by hand"), no longer "Changed through minosd": the hub
  knows its time alone. The table of an apply's machines shows its last columns
  on a screen 1280 wide: the role, which the groups' titles say, gives its room.
- A request to the API with a field missing gets the field's name, and a body
  that is not JSON is told so. `minosctl token revoke ID` takes its flags after
  the id too.
- A detached cluster can be attached to its own record again, with the
  configuration, the history and the access it holds ("Attach again" on its
  Attachment tab), when the hub heard its agent's goodbye. Before, the hub
  refused a link for it until the record was deleted. The tab no longer speaks
  of a detached cluster's agent as there.
- A record stays with its Kubernetes cluster: an agent that enrols from another
  one is refused (`otherCluster`), its join token is not spent, and the attach
  wizard stops before it changes anything. Before, a wrong context gave a
  record's settings and history to another cluster.
- A settings text with a field Talos does not know, or with a value of the
  wrong type, is refused by the line and the path of that field (`unknownField`,
  `invalidValue`). Before, the hub said `notYaml` at line 1, and the console
  spoke of an anchor or a repeated key. A secret, or a field of the cluster's
  identity, in a settings text is refused by its line and path too; before, the
  first line was named and nothing else.
- In the console: a step of an apply shows its own length, not the next one's; a
  part whose every value matches says so (settings form); the editor of settings
  no longer calls them patches, nor says that a deleted line changes nothing;
  Apply waits for the comparison the hub would refuse it for; "Download as files"
  saves no file that holds no setting; hints of a check no longer cover the page;
  a running apply no longer squeezes the search box; a revert refused for want of
  an earlier apply says what to do instead; right after a Talos upgrade the
  checks of a Kubernetes one say that the hub waits for the agent's next read.
- On a cluster with one control plane, an apply or a Kubernetes upgrade goes on
  while the API server restarts, up to about a minute. Before, the agent gave
  its Lease up after 20 s; when its other pod took the run over, the upgrade
  could wait ten minutes and restart the API server again. The price: when the
  machine of the working agent pod dies, the other pod follows in about 100
  seconds, up to a minute later than before.
- A Talos upgrade stopped by a person right before a machine's install or right
  after it ends `canceled`. It ended `failed`, with a read that did not answer
  (`unreachable`, `bootIDUnread`) as the reason.
- An apply that moves to another pod of the agent says what was done: a
  change that cost the only API server is not tried a second time, a machine
  that was tried is not said to be refused, and a run the new pod cannot
  read the cluster for ends at once, not after ten minutes as `agentLost`.
- A settings text nested past the bound of 100 levels is refused at once, as
  `limit` with its line. Before, a few kilobytes of it held a processor of the
  hub for up to minutes while it looked for the field to name.
- In the console: every refusal of a text is in words (the cluster's identity, an
  image the upgrades set, a misplaced `!kept`), no longer its code; Apply counts
  the machines the configuration covers, and is not offered when it covers none;
  the plan of an apply names a change by hand at the machine that has it alone;
  a first save after a deleted configuration no longer promises "version 1"; an
  apply stopped by a new version is called stopped, not failed on a machine.
- In the console, a running Kubernetes upgrade no longer lights the apiserver
  step of a control plane again between two others' steps, as if it were
  upgraded a second time. Nothing was: only the mark was wrong. The heading
  over the control planes says which of the three rounds goes on: API servers;
  controller manager, scheduler and kube-proxy; kubelets.
- Where kube-proxy is off, a Kubernetes upgrade no longer shows a step it does
  not have: it is "kube-proxy version" when the configuration names an image
  (only that version moves, nothing starts), and gone when it names none
  (`kubeProxyOff`). An agent of an earlier release does not say it.
- An apply stopped because the configuration was saved again or deleted while
  it ran ends with `intentChanged`, not `machineNotConfirmed`. The console says
  before the save that it stops the apply, and afterwards that it did.
- With several replicas of the hub, a person who signed in again through another
  replica is no longer signed out when the provider refuses the refresh token of
  their earlier sign-in.
- A try taken back after a reboot (a cancel, a failed gate) no longer shuts
  the machine for every later apply and Kubernetes upgrade (`tryPending`):
  before its first try after a boot the machine keeps what it runs.
- A settings text with a document kind Talos does not know is refused also when
  the document holds its header alone or only removes. Before, it was saved, and
  no machine it reached was compared again.
- A zero or an empty list in the settings (`mtu: 0`) over a value the machine
  holds no longer stops the comparison of that machine: it goes back to Talos's
  default, and the apply says so. An agent of an earlier release needs no
  update for it.
- A machine the agent could not compare with the configuration says why and
  since when (`notCompared` in its report), and an apply refused for it names
  the machine and the reason. A cluster counts the machines where waiting does
  not help (`intent.cannotCompare`). Before, all of it read as "not compared
  yet".
  The console names those machines on the configuration's page, once for each
  reason with what to do, raises them on the overview, and does not let one be
  chosen for an apply that needs its comparison.
- In an intent of patches, another value of some fields a machine holds was
  said to match and was never applied: `machine.nodeAnnotations`,
  `install.grubUseUKICmdline`, `features.imageCache`, `baseRuntimeSpecOverrides`,
  a mirror's `skipFallback`, flannel's `kubeNetworkPoliciesEnabled`, the TPM key's
  `checkSecurebootStatusOnEnroll`. It differs, and an apply writes it.
- A private registry's CA and `insecureSkipVerify` (`RegistryTLSConfig`) can be
  set in an intent of patches. Only a value of `clientIdentity.key` is refused
  as a secret; before, the whole document was. Talos takes a client certificate
  only with its key, so in an intent of patches it stays with `talosctl`.
- The first apply after an import can be reverted: the imported version is what
  the machines held, and a revert goes back to it. Before, it was refused
  (`noEarlierVersion`), and after a second import a revert went past it, to the
  version applied before. It holds for imports saved from this release on.
- One missed read of a machine, or of the image factory, no longer refuses a
  Talos upgrade: the plan makes such a read again for up to a minute, as a
  Kubernetes upgrade's does. A request canceled meanwhile ends as canceled.
- The console's screen stays in sight behind a side panel taller than the
  window: the wheel moves the panel, not the page under it.
- In settings, one key of `machine.nodeAnnotations`, `features.imageCache` or
  `baseRuntimeSpecOverrides` can be removed (`!remove`) while a machine keeps
  others. Before, the removal read `invalid`, as of a field Talos keeps, and
  the machine took no apply of that configuration.
- `minosctl describe`: a layer over `base: generated` takes the settings' tags
  (`!replace`, `!remove`, `!kept`), and `render` gives what the hub applies: a
  narrower layer's list replaces a broader one's. Before, `render` appended it.
  A mistake in such a layer is named by its line and field.
- The export of a cluster whose configuration is settings (`minosctl describe
  pull`, the console's download) is a description over `base: generated` with
  the machines they cover. Before, it left them out. `spec.endpoint` is needed
  by `render` alone.
- `minosctl describe convert` writes a cluster's description over `base:
  generated` from a read of its machines, to a new directory: review it, then
  push. `base: imported` ends in the next release; `plan` and `push` say so.
- The API lists the upgrade requests of every cluster its caller may read
  (`GET /upgrade-requests`), as it does the apply requests.
- In the console: the top bar shows upgrades too, not applies alone: what runs,
  and an upgrade that is paused and waits for a person.
- In the console, a connected cluster whose agent is of an older release than the
  hub says "update agent" beneath its mode, on the overview and in the clusters
  list; it opens the attachment's page, where the update is made. The overview's
  Versions card counts them.

### Dependencies

- Talos machinery v1.14.7 (the client library; `minosctl version` shows it),
  the Kubernetes client v0.37.3, go-oidc v3.22.0, SQLite driver v1.64.0,
  oapi-codegen runtime v1.10.0, `golang.org/x/mod` and `sys`.

### Upgrade notes

- A description over `base: imported` still works in this release. Convert it
  before the next one (`minosctl describe convert`).
- API clients: creating a cluster's intent needs `contract`, the Talos version
  its text differs from (422 without it), and adding a layer needs an intent
  (409). An import with no `form` gives settings where it gave the whole form.
  `GET .../intent/import-proposal` always answers 409: use a config import.
- A machine an earlier agent left at `tryPending` stays so until it is
  rebooted or its own configuration is applied with `--mode no-reboot`.
- The reason a machine was not compared needs the agent of this release; an
  earlier one gives `notSaid`.
- After the agent's update a cluster with an intent of patches may differ where
  it matched (the fields above): look before the next apply.
- `RegistryTLSConfig` in an intent of patches needs the agent of this release:
  an earlier one refuses that version and compares no machine with it.
- A Talos version newer than this minosd knows can no longer be picked in the
  upgrade wizard: it says that a newer minosd is needed. Before, it was offered
  with "2 unknown", and the agent refused the request. In the API its `path`
  check is `fail` (`targetUnknown`), no longer `unknown`.
- `describe render --patches` over a generated base writes the merged layers
  (what is removed, then what is set, as `001-settings.yaml`), not one file per
  layer.
- Known: settings typed by hand into an empty configuration go to no machine
  after "Read machines", and no page says so: start with the import, or edit
  a value on the Settings page.
- Known: an edit on the Settings page while an apply runs may offer the role that
  still holds the old value. Look at the place it names, or wait for the apply.

## 0.2.0-alpha.21

A pre-release for testing. A value changed by hand is no longer overwritten
unasked, an apply in the settings form can be reverted, machines can be added
to it, and a settings text can be written without an import. Clusters whose
machines were made before Talos 1.8 can use the settings form.

### Changes

**A change made by hand**

- An apply asks before it overwrites a value changed on a machine, whichever
  way the layer finds the machine (role, labels, machine, host name, address)
  and in every form. Before, a layer by machine, address or host name, and
  every patches intent, overwrote it unasked.
- A value changed on a machine after the comparison, also while the machine
  waits for its turn in a running apply, is not overwritten: the machine is
  refused `changedSinceCompared`. A value changed by hand a second time is
  asked about like the first.
- A value changed by hand in the minute before a new version is saved is told
  from the save's difference and asked about. Not covered: the same minute
  with a new agent session, an apply of that machine, or a save that changes
  the intent's form in it.
- A comparison that failed no longer forgets which values were changed by hand.

**The settings form**

- An apply can be reverted: the earlier version's text and layers become a new
  version. A revert says why it cannot be made: `otherForm`, `otherContract`,
  `otherMachines`.
- `addMachines` adds machines that joined later, from an import's read, when
  they differ in at most 2000 places.
- An intent of the settings form can be started from a text alone, with its
  `contract`. An apply is held (`machineNotImported`) until an import has read
  the machines.
- Clusters made before Talos 1.8, control-plane settings left on workers, and
  a cluster's accepted certificate authorities no longer keep a cluster from
  the settings form.

**Upgrades**

- Before the first machine changes, the new Talos's own validation reads the
  configuration of every machine; one it refuses stops the request. Before, a
  configuration only the installer refuses could stop an upgrade half-way.
- One missed health check no longer ends an upgrade or an apply: a gate has 80
  seconds to settle, and an upgrade names the gate that stopped it.
- A pod a disruption budget holds can be picked and deleted while the drain
  still waits, not only at the pause. The page names who picked it.
- A cluster with two control planes is refused at the request
  (`twoControlPlanes`) when the hub's view of it is current; before, only the
  agent said so, after the request had started.
- An upgrade asked right after `manage on` waits, before a step on the agent's
  own machine, until the agent's pods are replaced, for at most three minutes.
  Before, it could end there with no machine changed.
- The agent writes to a machine only after it said that it is the one named: one
  that took another's address is neither changed nor upgraded.

**Imports, attach, the hub**

- An import whose read the hub or the agent refused twice fails at once with
  `readRefused`, not after its time is over.
- `attach` and `detach` read again for two minutes before they give up; detach
  also reaches a recorded machine whose label is gone.
- The description's card says what it is built on and which machines each part
  reaches; a file that matches no machine is named.
- A renewed TLS certificate is served without a restart. A path, a query or an
  `Idempotency-Key` that is not UTF-8 gets 400, before 500 on PostgreSQL.
- The Overview no longer goes blank, and asks the hub no more than it should,
  when its health read is refused.
- A text sent to the hub can no longer be used to guess a value a machine keeps,
  and a SideroLink address that holds a token stays on the machine.
- The console offers a viewer no change of settings, says why a save was
  refused, and asks before it drops what was typed.
- No table is cut at its card's edge any more: a wide one scrolls, also on a
  phone, and long paths wrap.
- The network warning says that one link or DHCP document stops Talos's
  default DHCP on every interface, and what to add.

### Upgrade notes

- **Hub first, then the agents.** Clusters with settings made before Talos
  1.8, or with accepted certificate authorities, need the new agent before
  their next apply. Held pods are deleted during the wait only by an agent of
  this release.
- **A hub does not start on the database of a newer version**, so going back
  to alpha.20 needs the database saved before the upgrade. On PostgreSQL an
  old replica that restarts during a rolling upgrade waits for its replacement.
- A value changed by hand before the upgrade, which alpha.20 did not mark,
  stays unmarked until it changes again: look at the differences before the
  first apply.
- Activity says "Changed through minosd" of any change on a machine up to five
  minutes after an apply of it, one made by hand too. The Configuration page
  tells the two apart.
- An apply of a patches intent over a hand change gets 409 where it got 201:
  acknowledge `overwritesChange`.
- A text with a map of more than 2000 keys or nested deeper than 100 levels is
  refused. A settings file with a name given twice, text after the object, or
  only `null` stops the hub at start.
- A cursor of a list kept over the upgrade gets one 400: start the list again.
- `1.10` in a field of text is applied as written: a machine that got `1.1`
  from an earlier release shows a difference.
- An operation that ended is kept for 30 days. Of an intent's versions the
  newest 100 and the last two applied are kept.
- Offers of the Git lead pending at the upgrade are sent and taken again. The
  chart refuses values the hub refuses.

## 0.2.0-alpha.20

A pre-release of the one configuration model, for testing: a cluster's
settings are layers on Talos's generated base, a description of `base:
generated` is saved in that form and reaches only its described
machines, an apply that returns a value to Talos's default warns before
and names the path after. The contract gains `talosDefault` on a step's
path, `returnsToDefault`, `headerOnly` and the problem
`settings-not-built`; its breaking-change check against 0.2.0-alpha.19
finds no breaking change. This release was cut before its stand
scenarios ran; the next one carries them.

### Changes

- The log of an apply of the settings form names the paths only the
  machine held that the change takes back to Talos's default, each
  marked `talosDefault` and shown as "back to Talos's default"; before, a
  deleted setting left no name in the log. The agent names them only
  where config imports are allowed, as its comparison does, and the hub
  keeps one only when the machine's comparison of the same version named
  it so; once kept, it stays in that request's log. The contract gains
  the optional field `talosDefault` on a step's path.
- An intent of the patches form refuses a document of its header alone
  with the reason `headerOnly`, at the document's first line. Before, it
  was passed over, and Talos could add the document to a machine (a
  kernel module loaded by its name) while the apply said nothing was
  applied. The contract gains the value `headerOnly`.
- A request of the whole or settings form that acknowledged
  `overwritesChange` (an apply over a value changed on the machine) was
  refused with 500 and not made: the hub did not read back a warning of
  its own. It is now made and offered to the agent.
- An apply request of an intent with a layer that names its machine by
  host name, MAC or serial, or says a role, ended `membersUnknown` on
  every machine, also when the keys gave the machine: the agent's
  rollout did not read the machines' keys. It now reads them as its
  comparison does. A layer by address alone was not affected.
- A cluster description of `base: generated` now means what it says:
  the cluster is Talos's generated configuration for the contract plus
  the layers. Its intent is saved in the settings form and reaches only
  the described machines, as the agent matches their keys and role now;
  a machine added by hand is left alone. The first apply returns what
  the description does not state to Talos's defaults: those paths carry
  the new warning `returnsToDefault`, which a person acknowledges. An
  imported settings intent gives the same warning for a path to which
  neither its text nor a layer gives a value. An empty map, a null or an
  empty string counts as no value: a path at or under one is now marked
  `talosDefault` and warned, also where the empty map itself stays. The
  contract gains `returnsToDefault` and the problem
  `settings-not-built`.

### Upgrade notes

- A patches intent saved before this release that holds a document of
  its header alone is refused after the upgrade: the hub sends it to no
  agent, and that cluster is not compared until it is fixed. Give the document a field (for a
  kernel module, `parameters: []`) or remove it, and save the intent
  again.
- Clients of the API must accept refusal reasons they do not know.
- A push of a `base: generated` description is refused (409,
  `settings-not-built`) until the cluster's agent runs this release and
  has started a session since the hub's upgrade: a Git pipeline that
  pushes the same files goes red until then. Update the agent (or
  restart its pod). Read the first apply's `returnsToDefault` paths
  before acknowledging them: describe a value to keep it.

## 0.2.0-alpha.19

A pre-release: the first attach where the cluster's network reaches only
the agents' address, a description that asks for an upgrade waits for a
person, and fixes from running the description with Git. The contract
gains `viaAgents` in a new attach link and the notification kind
`upgradeWaits`; its breaking-change check against 0.2.0-alpha.18 finds
no breaking change. One migration widens the notification kinds.

### Changes

- Where the API and the agent link run in one process and the hub
  carries minosctl, the agents' address serves the whole attach to a
  connection without a client certificate: the link, `attach.sh`,
  minosctl and the link CA, with the public address's limits per
  source. A new link also returns `viaAgents`: the link on that
  address and the SHA-256 of the link CA and of `attach.sh` served
  there.
- `attach.sh --ca-sha256 SUM` stops unless the link CA it reads has that
  sum; minosctl then trusts that CA alone. What curl fetches is held by
  sums.
- The console's attach panel asks which address the machine reaches and
  gives one line for it.
- A description that declares a newer Talos or Kubernetes version than
  the cluster runs starts nothing: the bell rings once per description
  version ("Description asks for an upgrade; it waits for you"), the
  description's card says it waits and links operators to the upgrade
  wizard with that version chosen, and `describe plan` and `push` say
  so.
- A description can be deleted from the console and with `minosctl
  describe delete`, which gives the intent back to the console.
- The export names its role layers `patches/role-controlplane.yaml` and
  `patches/role-worker.yaml`, which a repository that ignores talosctl's
  outputs keeps.
- The Talos 1.13 note on `machine.nodeLabels` no longer says it of every
  cluster: `describe validate` and `render` say that the hub judges it
  on the machines' own configurations.
- A push with a revoked `--token-file` says that the lead of its cluster
  may have moved back to the hub.
- `minosctl detach --cluster-id X --record-file F` takes the record
  files given when the cluster cannot be checked.
- The docs say to keep `.minosd-description.json` out of git.

### Upgrade notes

- The notification kinds widen to `upgradeWaits`; the hub migrates its
  store at start.
- Clients of the API must accept notification kinds they do not know.
- Exports made before this release name their role layers
  `patches/controlplane.yaml` and `patches/worker.yaml`; they keep
  working, and a new export uses the new names.

## 0.2.0-alpha.18

A pre-release with two parts: an agent that keeps seeing its cluster
without Talos discovery, and the cluster description, a file of the
owner's that the hub renders into the cluster's configuration and that
Git can lead. The contract gains a layer target by machine keys, which
its breaking-change check rates as an added `oneOf` member; clients must
accept target kinds they do not know. Agents of this release add a
read-only right (`list` of Nodes).

### Changes

- The agent lists machines without Talos discovery: control planes from
  the API servers' endpoints and etcd, workers from the Nodes, each
  confirmed by asking the machine. Apply and upgrade refuse a list that
  is partial or unconfirmed.
- An apply keeps a change on a machine only if the agent still lists
  every machine it listed when the request began; otherwise Talos takes
  the change back (gate `machinesNotListed`).
- An agent that cannot read its cluster says why, and the hub shows the
  cluster connected with `attachment.readFailure`; the console shows
  "Cannot read" with the reason and the next step. No apply is offered
  meanwhile (409 `agentCannotRead`).
- Revert counts an apply whose machines already met its version as
  held.
- A cluster that runs an older version than the hub's last finished
  upgrade says so (`observed.behind`, "went back" in the console), and
  the bell rings.
- An intent layer may name its machine by keys (`hostname`, `address`,
  `mac`, `serial`), matched by the agent in the cluster; the keys the
  agent reads never leave it, and a UUID is refused.
- `minosctl describe validate`, `render` and `plan`: the description
  checked and rendered on the owner's machine, and compared with the
  cluster's versions; an older version is refused unless
  `allowDowngrade` says it is meant.
- A cluster description is kept on the hub as written: `minosctl
  describe push`, `pull` and `plan`.
- A pushed description becomes the cluster's intent; while it is kept,
  the intent's other writes are refused (409, problem type
  `described-cluster`). The first push over an intent written apart
  needs `--replace-intent`.
- The hub exports a cluster's intent as description files
  (`GET /clusters/{id}/description/export`); `minosctl describe pull`
  writes the export when the cluster has no description.
- The console shows a described cluster's description on its
  Configuration page, closes the page's own edits, and gives the
  description's files, or the export, as one archive. The Apply
  confirmation of the patches form groups the machines by what the
  apply does: restarts a service, acts later, changes in place, passed
  over.
- Each cluster has a lead (`/clusters/{id}/lead`): the hub, or an
  external writer whose token alone pushes the description. The lead
  moves on the writer's first push equal to what the hub holds; other
  writes are then refused (409, `led-elsewhere`). Taking it back to the
  hub deletes the writer's token.
- A pending lead keeps the writer's last version that differed as an
  offer (when, and how it differed); a person takes it with
  `takeOffer`, and the writer's next version that compares as it did
  moves the lead. A new label for the same writer keeps the lead active.
- `minosctl lead show|external|take|hub` reads and changes the lead; a
  change of the lead is an event of the live stream (`clusterLead`).
- The console shows who changes a cluster's configuration on its
  Settings tab, moves the lead to Git in four steps (files, a CI token,
  the CI's steps, the first version), takes a version Git sent that
  differs, and takes the lead back. While Git leads, the description
  card names the writer, and the console does not edit it.
- Tokens may be limited to a cluster's description (`minosctl token
  create --limit description`).
- A description read gives its machines and its layers in the file's
  order (`machines`, `layers`).

### Upgrade notes

- New tables for descriptions and leads; the hub creates them at start.
- An agent attached before this release lacks the new right to list
  Nodes until the cluster is attached again: on a cluster without Talos
  discovery it shows a partial list, and apply and upgrade refuse it.
- Clients of the API must accept layer target kinds they do not know
  (`match` is new).

## 0.2.0-alpha.17

A pre-release of fixes: what an outside review of 0.2.0-alpha.16 found,
checked in the code and fixed. The contract gains an optional `If-Match`
on two deletes; its breaking-change check against 0.2.0-alpha.16 finds
no breaking change. The database is unchanged.

### Changes

- Deleting a configuration or one of its parts may name the version
  the caller read (`If-Match`); a stale one is refused with 412. The
  console sends it, so a delete no longer removes what someone else
  just saved.
- A whole-form version lists its paths in the history. A part that
  resolving the import's differences leaves empty is deleted, not kept
  empty. A difference of a part that only just began to reach a machine
  is not shown as changed on the machine. `GET /me` gives one grant per
  role for a person bound twice.
- The console notices an ended session or a changed role without a
  reload: the open screen stays, with what was typed on it, under a
  band that offers the sign-in. A draft is not left by accident. When
  another person signs in in the same browser, the file paths the last
  one typed for the commands are forgotten; Settings says what the
  browser keeps and forgets it on request.
- A first configuration is "New configuration" with "Save", not
  "version 1" of something that is not there; saving over a
  configuration deleted meanwhile says so. The import waits only for a
  connected agent, can be stopped, and does not show "matches" for
  machines not compared yet.
- Access: a typed name chooses a person only when it names exactly
  one; an access that exists already is not added twice; a repeated
  label key is refused. The audit finds a cluster by name and opens an
  entry by its link.
- The attach panel refuses an empty or too long name before asking the
  hub and says when its link has expired. The remove panel says the
  order it works in and is offered only to those who may remove.
- Fleet counts a machine with an absent path as differing. Tables keep
  a least width; headings, alerts and the top bar hold on narrow
  screens.
- The quickstart installs the `minosctl` archives the hub serves, which
  the one-line attach needs on one machine.

### Upgrade notes

- None for the hub: the database is unchanged.
- The agent is unchanged: an attached cluster needs no agent update.

## 0.2.0-alpha.16

A pre-release that attaches a cluster with one line in a terminal and
makes a configuration's path in the console shorter: the Configuration
page says what to do next, the import checks itself before it is saved,
and a change is edited, reviewed and applied from one page. The
contract gains fields only; its breaking-change check against
0.2.0-alpha.15 finds no breaking change. The hub's database gains one
migration (00047, the claim of an attach link).

### Changes

- The hub serves the `minosctl` of its own release at `/clients/`, from
  archives in its image checked against their sums
  (`MINOSD_CLIENTS_DIR`).
- `attach.sh` is a release file. It carries the release's sums of
  `minosctl`, takes it from the hub, compares it with those sums, and
  runs `minosctl attach` with the link.
- An attach link is claimed by the run that fetches it: the run holds a
  key of its own, every later request is signed by it, and the run
  reports its progress on the link (`claimedAt`, `claimedBy`,
  `progress`).
- `minosctl attach` with only a link asks what it needs in the
  terminal: the kubeconfig and its context, the talosconfig, a yes to
  the cluster it found, and the mode, observe by default. The flags
  stay for scripts.
- The console's Attach panel gives the one line with the link inside,
  and ticks the run's six steps as it reports them.
- Configuration says in its first line whether the cluster runs what
  is written, and the next step: in step, machines that differ, saved
  and not applied, applying, failed, not compared, invalid. Parts are
  named by whom they are for: Common, Control planes, Workers, a
  machine.
- The import of the whole configuration is three steps: read, review,
  save. Before the save, the hub says what applying the proposal would
  change on each machine (`check` in the proposal): nothing on N of N
  machines, or which would change.
- A change of the configuration is edited, then reviewed on the same
  page: what the draft changes against the saved version, in a sentence
  and its lines. "Save and apply…" saves the version and opens the
  apply's confirmation, which shows each machine's change before
  anything is sent; "Save as version N, apply later" only saves.

### Upgrade notes

- The hub's database is migrated at start (00047).
- The agent is unchanged: an attached cluster needs no agent update.

## 0.2.0-alpha.15

A pre-release that makes the configuration's text easier to write and
to read. The two screens that edit a text use a YAML editor that
completes Talos fields; the read views colour YAML; the Configuration
page puts differences first. The contract gains one operation and one
field; its breaking-change check against 0.2.0-alpha.14 finds no
breaking change. The database is unchanged.

### Changes

- The intent's editor and a layer's panel use CodeMirror 6: line
  numbers, search, undo, the hub's marks by line, and `!kept` values
  shown as a badge that typing cannot change. Talos fields complete as
  you type, with their documentation and allowed values, read from the
  schema of the cluster's newest Talos line (`getTalosLineFields`).
- The page carries a style nonce of its own on each response: the
  editor's styles apply under the hub's policy, which allows no other
  inline style.
- YAML in the read views is coloured. The result on a machine is shown
  as its YAML, each field's line naming the part that set it (`line` in
  a rendered field).
- The Configuration page shows differences first, grouped by document,
  with matching paths and the text folded. A cluster's tree counts the
  machines that differ. The import shows its layers beside the text.
- A whole-form result keeps the machine's document order: a machine
  that matches previews no diff, and the agent writes in the machine's
  order.
- A config import's read is judged before the hub's write transaction,
  not inside it.
- The Apply dialog lists each machine's own warnings by its diff, and
  offers "Import it instead" where an apply would overwrite a change
  made past the hub. Rows of actions no longer touch.

### Upgrade notes

- Update the agent (from the console in the manage mode, or `minosctl
  attach` again) so that whole-form applies keep each machine's
  document order; an older agent may reorder documents it writes.
- A proxy that rewrites `Content-Security-Policy` must pass the
  `'nonce-…'` that `index.html` adds to `style-src`, or the editor
  shows unstyled.

## 0.2.0-alpha.14

A pre-release that puts a cluster's whole machine configuration under
minosd, as an option beside the patches form. An operator imports the
configuration the machines run, after Talos's own redaction; the hub
proposes it as the cluster's intent in the whole form; the agent
compares each machine with it and, in the manage mode, applies it, bound
to what the owner was shown. The contract gains operations, fields and
enum values; its breaking-change check against 0.2.0-alpha.13 finds no
breaking change. The hub's database gains tables for config imports and
the intent's form, migrated at start.

### Changes

- Config imports (`createConfigImport` and the operations beside it):
  the agent reads the machines an operator asks for and sends their
  configuration after Talos's redaction; values Talos redacts stay on the
  machines, written `!kept`, and image fields upgrades own are left out.
  A machine whose configuration holds a private key, or a value Talos
  redacts copied elsewhere, is refused. The hub keeps a read for an hour.
- An import is saved as the cluster's intent in the whole form: a text
  for every machine, with role, label and machine layers that may also
  remove what a broader part sets. A version covers the machines it was
  imported from; an apply reaches no other, and a machine not covered is
  said in the machine list and in Needs attention, with "Import".
- The agent compares each machine with the whole form and sends
  differences only; the hub renders the rest.
- In the manage mode the whole form is applied machine by machine, with
  values kept on the machine and upgrade-owned images taken from it. The
  Apply dialog shows each machine's change as a diff from an import; the
  request is bound to that read and to the previews shown, and a machine
  that changed since is refused, not changed.
- A removed document carries its own warning, `removesDocument`.
- An import can be compared with the intent: the differences, with both
  values and since when, and a resolution that takes the cluster's
  values into the part that set them, or adds a machine.
- The patches form stays and is unchanged.

### Upgrade notes

- Config imports need this release's agent: update the agent from the
  console (manage mode), or run `minosctl attach` again (observe mode).
- **Imports are allowed by default** once the agent runs this release:
  an operator of the cluster can then read the machines' configuration,
  without Talos's secrets, through the hub. Free text in it (kernel
  arguments, environment, files, manifests) leaves as written. To forbid
  it, run `minosctl attach --config-import=forbidden`, or write
  `--config-import=forbidden` into the agent's Deployment.
- Nothing changes for an intent of the patches form.

## 0.2.0-alpha.13

A pre-release that fixes what a user review of alpha.12 found: times in
UTC everywhere, a fleet that says when a cluster's configuration needs
attention, a console that says when it lost the hub or the agent, and
screens that hold on a laptop and on a phone. The contract gains one
optional field; its breaking-change check against 0.2.0-alpha.12 finds
no breaking change. The hub's database is unchanged.

### Changes

- Every time the console shows and the API returns is in UTC; a change
  the agent observed in another zone was shown with a wrong hour.
- A cluster read (`getCluster`, `listClusters`) carries
  `observed.intent`: how many machines match the cluster's intent,
  differ, lack a declared path, are invalid or are not compared yet,
  each machine counted by its worst path. Overview and the cluster's
  summary show "Configuration invalid" or "Differs from the intent" in
  Needs attention, linked to the configuration. A cluster whose intent
  cannot be read is logged and left without counts.
- A cluster whose agent is away says so on every tab; the Configuration
  page says "at the last comparison" and when that was, not "matches".
- A tab that lost the network stops saying live.
- A filter that is not valid shows no rows and no count, instead of the
  last list.
- One Enter right after typing in the command palette opens the first
  result.
- The remove wizard says the agent's goodbye apart from the clean-up,
  and that the namespace goes last.
- A viewer who opens the configuration's edit page is told the role that
  edits it; no empty editor, no Delete.
- A long cluster name gives way at its start and keeps its end in sight.
- Changes keep their path readable on a laptop: Path at least 220 px, a
  short date, old and new values in one cell, a copy button for the path.
- On a phone a cluster's Remove is in its actions menu, away from the
  management switch, and Details is one column.
- A revert's panel opens with what the machines end with, the layers
  joined: a key only a layer set stays on that layer's machines.
- Give access says "Found: name · address" when the typed text names
  exactly one person.
- The search button keeps its accessible name on a narrow window.

### Upgrade notes

None.

## 0.2.0-alpha.12

A pre-release that fixes what a hand test of alpha.11 found and makes
long requests easier to follow: a drain names the pods it cannot move and
what holds them, a Kubernetes request that left the control plane mixed
says so, the next agent session takes over an apply request, machines
joining and leaving a cluster are kept in Activity, and the hub names the
client behind a listed proxy. The contract's breaking-change check against
0.2.0-alpha.11 finds no breaking change. The hub's database gains one
migration, run at start.

### Changes

- The Apply dialog gives the try window as 2.5 min, the agent's 150 s,
  or 5 min when a control-plane pod restarts; it said 2 min.
- The console names the hub's version under the API's, at the foot of
  the sidebar. It reads it from a new operation, `getHub`
  (`GET /api/v1alpha1/hub`), open to any viewer; `minosd --version`
  prints the same.

- Add a patch starts on a role that has no layer yet (workers, then
  control planes; one machine, to be chosen, when both have one), and its
  Cancel asks once before it drops typed text. The editor says an
  apply's warnings hold where the text changes a machine; the Talos 1.14
  rewrite's note is three short sentences.
- A role layer counts as not compared only the machines of its role, a
  machine layer only its machine (`listIntentPaths`); before, every
  machine of the cluster until each was compared. On the Configuration
  page, What reaches each machine counts a machine's paths from the
  intent, not from its last comparison; a machine no part reaches says
  "nothing declared for it" and is counted apart in the band, not as not
  compared; a layer's target is no longer cut.
- The import proposal names the kinds of documents the machines hold that
  it does not read (a `RegistryMirrorConfig`, for one), with how many
  machines hold each, under "Set on the cluster, not imported". The
  proposal gains `unreadDocuments` and `documentsRead`; kinds only, never
  a name or a value.
- The API refuses a query parameter an operation does not declare with
  400, naming the parameters it takes; before, `limit=2` or a misspelt
  filter was ignored and the whole list came back.
- A new setting `trusted-proxies` (chart: `hub.trustedProxies`) lists the
  proxies whose `X-Forwarded-For` names the client in the audit log, in
  sign-in entries and in the limit on attach link fetches. Empty, the
  default, believes no header. The one-machine configuration lists the
  local proxy.
- The audit entry of a pod picked to be deleted past its budget names the pod and
  machine in its reason and has the client's address; the audit log shows
  an entry's reason in its row and says it keeps refused changes, not
  refused reads.
- Access: a card of clusters by labels names its labels in its heading;
  counts of one read "1 admin", "1 group", "1 person"; the Give access
  summary keeps the panel's padding and names a person with their e-mail
  address.
- Changes and Recent changes name a kernel parameter and a registry: the
  keys of `machine.sysctls`, `machine.sysfs`, `SysctlConfig` and
  `SysfsConfig`, a `RegistryMirrorConfig`'s name and the keys of
  `machine.registries.mirrors` leave the cluster in clear, each in a strict
  form, to a hub that takes them. Their values stay digests; so do every
  other map key and the names of registry credentials and TLS documents.

- The agent logs every try while the hub cannot be reached, with since
  when it fails, how many tries and when the next comes, and one line
  when the hub takes a snapshot again; before, a failure that lasted was
  said once in ten minutes.
- A cancel under a try is told as it happens: the apply page gives the
  time Talos takes the change back, and the agent logs that it waits for
  that window. A run called off without a cancel (the agent lost the hub
  or its Lease, or the hub stopped following it) no longer reads
  "Canceled"; the agent's log says why.
- The Management switch in a cluster's header says only what the cluster
  says: opening its panel no longer shows "switching" before anything
  ran. A paused cluster's switch moves towards on: it is the one way to
  resume, and every "Applying is paused" or "Requests are paused" reason
  links an operator to the Attachment tab, where it is.
- The attach wizard: the Talos version is chosen before the cluster is
  added and then shown in the step's summary; the panels are as tall as
  what they hold, with no empty block above their buttons; "Without
  minosctl" names its two places in the documentation one per line. The
  Attachment tab of a cluster no agent has joined lists what attach
  creates, not what it created.
- The upgrade wizard's Version step says the picked version's warnings
  under its row; before, "1 warn" opened nothing until the Checks step.
- The upgrade wizard's Review says before its table that the machine the
  agent runs on goes after every other without a ready standby pod: the
  hub does not know which machine that is, so the table cannot place it.
- A held drain's hint, where the held pod was made by an operator (a
  kind other than Kubernetes's own controllers, such as a database
  operator's Cluster), says to move the pod the operator's way, as a
  switchover, instead of changing a budget the operator keeps.

- A saved intent whose CRI fragment (`CRICustomizationConfig`) names a
  registry credential is refused as a secret field: a key `auth`,
  `password`, `identitytoken`, `identity_token`, `token`, `registrytoken`
  or `Authorization` at any depth, in any case, or a `headers` table under
  a registry; where the fragment is not TOML, such a word written as a
  key. The refusal names the path, never the value.

- The etcd members are listed by name, and their "Peer address" column,
  which was always empty, is gone.
- An upgrade's page names the cluster's talosconfig and kubeconfig, with
  their contexts, in every command it gives to finish (`talosctl
  upgrade-k8s`, reboot, rollback, uncordon), as the console's other
  commands do: none falls back to the current context.

- The add wizard's and the join token dialog's commands carry no link
  and no token: `minosctl attach --link -` and `--join-token -` ask for
  them on the terminal and do not show them; lines pasted after the
  value are dropped and answer no question. The join token dialog asks
  for the cluster's files as the add wizard does, and gives a command
  that writes `hub-ca.pem` where you run it. Contexts are placeholders
  until you type them, and the checks "from a terminal" name the
  cluster's files and contexts.
- `minosctl` no longer takes `/dev/null` for a terminal: a command that
  would ask is refused and says to pass `--yes`. `minosctl detach
  --help` names `--talos-context` and that `--cluster-id` is optional.
- The console's icons are the project's own Minos set, under Apache-2.0,
  in place of Lucide's; names, sizes and colours are as before.
- A cluster whose control planes all have Talos API access from
  Kubernetes switched off is shown in Needs attention: the agent's Talos
  credential is no longer renewed and stops within hours. The cluster's
  observed view gains `talosAPIAccessOff`.
- The console greys what a role cannot do, with the reason beside it:
  Attach cluster (an operator of the whole fleet attaches), Remove (an
  operator of the cluster), Declare and Edit patches and Add a patch. A
  cluster without access says "You have no access to this cluster". The
  grant dialog says what an operator gets, and About no longer says the
  hub only observes.
- The Tokens form asks where a token holds: all clusters, or chosen
  clusters. A person whose roles hold on chosen clusters starts there;
  before, every token was asked for the whole fleet and refused. A refused
  token says that a token gets no more than its creator holds, and the
  message goes when the role or the clusters change.
- When the console's live stream is lost, a connected cluster's state
  goes grey as last known, as for a silent agent, until the stream is
  open again. A screen whose code cannot be loaded (the hub stopped
  answering, or was updated) says so with Load it again, instead of a
  blank page, and the shell stays while a screen loads.
- A path the manage mode does not apply is named with its own reason, in
  the editor and in the Apply dialog: the cluster's keys and identity,
  an argument Talos itself does not apply, a field Talos 1.13 takes only
  with a reboot (`machine.files`, `machine.env`), or an argument name
  Talos does not use. Before, every such path was given the first reason.
- A path the manage mode does not apply is named with the rule that keeps
  it out, in the editor and in the Apply dialog: the cluster's keys,
  identity, access and network; an argument Talos sets itself; a field
  Talos 1.13 takes only with a reboot (`machine.files`, `machine.env` and
  the others it cannot change live); or an argument name Talos does not
  use. Before, every such path was given the keys reason.
  The API adds `notAppliedFor` to each path of the apply warnings.
- A conflict Talos raises beside a document the cluster's machines hold,
  such as `cluster.apiServer` beside their KubeAPIServerConfig or
  `machine.nodeLabels` beside a worker's KubeNodeConfig, is an error of
  the validation that says how many machines hold it, and keeps Apply
  closed. Before, it was a warning and the apply failed on the first
  machine. The hub knows a machine's documents from the agent's next
  report. The hint names the document to write instead
  (KubeAPIServerConfig, KubeControllerManagerConfig, KubeSchedulerConfig).
- The Apply dialog of a version not compared yet asks no warning for a
  document an earlier version set alike in every part, path and value,
  where every machine held its paths as the agent reported in the last
  ten minutes.
  Before, every path counted until the new version was compared.
- The Apply dialog shows what the hub's validation finds in each part of
  the version, and an error keeps Apply closed, as in the editor. A save
  pressed before the hub's answer was on the screen stops once to show
  it. When Talos 1.14 refuses the API server's, controller manager's or
  scheduler's section of the machine configuration, the run page names
  the document to write instead.
- `minosctl manage on --agent-image IMAGE` also writes `manage-off.yaml`,
  the way back with one kubectl apply, and prints the command; the
  console's command names both images. Owners who attached from the
  console now have the file too.
- A machine that joins or leaves a cluster is kept in Activity and
  Changes with its host name, role and Talos version then. The bell rings
  for a control plane that joins or leaves, and for a machine that joins
  on a Talos older than every other. A cluster's first report records
  none.
- An apply request asks to acknowledge only the warnings of paths that
  change: a path every machine already holds, by the agent's current
  reports, carries none (an imported text no longer warns that the
  kubelet restarts).
- The cluster list, header and summary show every Kubernetes version a
  cluster runs (API servers and kubelets), and the state line says
  "mixed Kubernetes versions"; the API adds `observed.kubernetesVersions`.
- `minosctl attach --agent-manage-image` also writes `manage-off.yaml`:
  one `kubectl apply --server-side --field-manager=minosctl
  --force-conflicts -f manage-off.yaml` takes the manage mode back without
  minosctl. It empties the mode's six RBAC objects, so they grant
  nothing, and runs the observe image. Attach again goes on over the
  emptied objects.
- An intent may remove a node label or taint with Talos's own
  `$patch: delete` as the value of its key, in KubeNodeConfig `labels` and
  `taints` or in `machine.nodeLabels` and `machine.nodeTaints`. On Talos
  1.14 a single control plane whose KubeNodeConfig holds the
  `node-role.kubernetes.io/control-plane` taint takes workloads once it is
  removed this way. The control plane's role label is never removed. Every
  other directive is still refused.
- The upgrade wizard's Checks step names the pods a drain cannot move:
  pods whose volume only their node can mount (local-path, `local`
  volumes, CSI local drivers). Drained, they wait Pending until the node
  is back and a disruption budget may then hold the drain; a request
  without a drain leaves them in place. The upgrade targets gain the
  `volumes` check and `pinnedPods`.
- A pause on a held drain also names the pods that drain evicted whose
  volume only the node can mount (a machine step's `waiting`), and says
  that Continue cordons the node and evicts them again: stop, then
  upgrade the machine without a drain.
- A cluster's health conditions say since when: the time the hub first
  saw each in its state (`since`), kept while the state holds.
- Talos's `services` condition names the services that are not running
  and healthy, from the services the agent reports.
- A silent agent (stale) is in Needs attention, and a cluster's header
  says the agent's state (Agent silent, Agent offline, Detached) beside
  the last known health, as the clusters list does.
- The browser tab names a cluster's page and the cluster.
- Ctrl+K finds a machine by a part of its host name, such as the name
  without its prefix, as well as by its whole host name.

### Fixes

- An apply or upgrade request's page lists its machines in the order
  they ran, also after the run ends (a control plane that went last stays
  under "Last"). An apply to chosen machines counts only those ("Failed
  on machine 1 of 1"), puts the first chosen worker alone and lists the
  rest under "Not chosen". The Apply dialog says where the last apply
  stopped only when that machine is among the chosen. A Kubernetes
  upgrade of several control planes heads the time column "Span": each
  control plane's time spans the others' turns.
- A component whose image tag carries a build after its version, such as
  cilium-envoy's, shows that version instead of "—".
- The overview of a detached cluster, or of one the console no longer
  hears live, no longer says in green that nothing needs attention.
- The fleet overview with no cluster counts 0 machines and 0 Talos lines,
  as it counts 0 clusters, instead of "—".
- The quickstart installs the newest release.
- The Changes card of Overview counts the clusters the changes were seen
  in; it showed how many clusters were in each mode, which read as counts
  of changes.

- A sign-out after a restart of the hub, or served by another replica,
  no longer ends on Dex's error page: without the ID token the hub sends
  no return address, which Dex refuses without it when it holds no
  session. The provider ends on its own page; Keycloak no longer comes
  back to the hub in that case.
- `minosctl attach`, `manage on` and `manage off` no longer wait for an
  agent pod of an older template that has ended: after a reboot or an
  upgrade such pods stay Completed, and the switch waited its whole bound
  and then said it had failed. A pod still being deleted is waited for.
- The comparison with the intent no longer shows "matches" for a change
  Talos took back: the agent does not compare a machine while the apply
  request it runs has that machine under its try, and compares again as
  soon as the hub has the machine's end, kept or taken back, instead of
  at the next period.
- `minosctl manage on` takes `--trust-agent-image` twice, so an owner of
  their own builds vouches for the manage image and the observe image and
  still gets `manage-off.yaml`; an image vouched for must be one given.
  Elsewhere the flag given twice is refused (the last one used to win).
  The way back it prints is a command on a line of its own, with the
  observe image.
- Revert makes the new version from the version the machines held, the
  one the latest earlier apply applied, not the version saved before,
  which may never have reached them. With no earlier apply it is refused
  (`noEarlierVersion`): it would change no machine back.
- An apply that sets or changes a taint of a worker is refused before
  any machine changes (`taintOnWorker`): Talos writes a worker's Node
  with the kubelet's credentials, which may not change taints, so the
  taint and the labels beside it never reached the Node while the apply
  said "confirmed". A change of node labels, annotations and taints
  alone is now confirmed only when the Node shows it, taints read from
  Kubernetes. Taint workers with kubectl.
- An apply that restarts the only API server is taken over by the
  agent's next session, which judges the pending try and keeps it when
  the machine is healthy, instead of leaving Talos to take it back.
- An agent pod that finds no identity for the hub for 90 seconds gives
  the Lease up to the other pod: during a rollout that repairs the
  agent's values, the old pod no longer holds the Lease while it reports
  nothing.
- After an agent update failed because no agent of the new image came
  back, the console gives `kubectl rollout undo` of the agent's
  Deployment as the way back, and says that updates from the hub are then
  refused until `minosctl manage on`. It gave `minosctl manage on` of the
  previous image, which minosctl of the hub's release refuses.
- A manage agent whose mode was switched off and back on before its
  rollout ended no longer stops reporting: its pods, which had given the
  agent's Lease up, serve again once their Deployment runs the manage mode
  again. Before, `kubectl -n minosd-system rollout restart deployment
  minosd-agent` was needed.
- Built with Go 1.27.5 and golang.org/x/net v0.64.0 (x/crypto v0.60.0 with
  it), which fix vulnerabilities in net/http, its HTTP/2 server and client,
  encoding/json and mime/multipart that the hub and the agent reach
  (GO-2026-7037, GO-2026-7038, GO-2026-7039 and the toolchain's own).
- `minosctl attach --link` no longer takes the hub's word for the agent's
  image: it reads the image's signature from its registry and applies it
  only as minosd's release of minosctl's own version (any release for a
  development build), or as the image the owner names with the new
  `--trust-agent-image`. A hub that serves
  another image stops attach before anything in the cluster changes.
- `minosctl attach --apply` without a link checks `--agent-image` the
  same way, before the cluster is read: the console's join token dialog
  now gives that command with the hub's image in it. A dry run does not
  check it.
- The join token dialog gives the commands that use the token, each with
  its own Copy: read the token without echo, attach, unset it; and saves
  the hub's link CA certificate with its whole fingerprint. The link CA
  read also gives the address agents dial.
- `minosctl manage on` and `off` check the image they apply the same way,
  as the manage or the observe agent, before they read the cluster; an
  own build or a mirror goes in with `--trust-agent-image`.
- `minosctl attach --apply` and `--dry-run` refuse a join token file that
  does not hold a join token before the cluster is read; the value
  `--apply` puts in the Secret is read and checked in one open. The agent
  refuses such a Secret (empty, too long, another credential) before it
  calls the hub and stops, as for a refused token. A file chosen by
  mistake no longer reaches the cluster or the hub.
- A Kubernetes upgrade on several control planes moves every control
  plane's API server before any controller manager or scheduler, as
  `talosctl upgrade-k8s` does. It took each control plane whole, so on a
  minor step a new scheduler could talk to an older API server, never get
  Ready, and the request failed with the cluster mixed. In step mode a
  control plane's images are now two steps.
- `minosctl attach` refuses a cluster whose agent runs for another record
  (of this hub or another), before the link is fetched and before any
  change. It rolled that agent to the new record, which then enrolled with
  neither, and said "Attached". Attaching the same record again still
  works. It also refuses a cluster whose agent is gone while its kept
  identity stays (a detach that did not finish), and says how to go on.

### Upgrade notes

- After the hub and its agents are upgraded, each sysctl, sysfs and
  registry mirror shows once in Changes as removed and added: its path is
  now written with its name instead of a digest, and the digests of its
  values now take in that name (the key of `machine.sysctls`,
  `machine.sysfs` or `machine.registries.mirrors`, or the name of a
  `RegistryMirrorConfig`), so that two settings or two mirrors with one
  value no longer show one digest.

- An intent saved earlier with registry credentials in a CRI fragment, or
  with any `headers` table under a registry (credential or not), is
  refused now: it goes to no agent and stands behind no report until it
  is saved again without them. Its earlier versions (the hub keeps 100)
  still hold the text in the hub's database and its backups: change
  those credentials at the registry. Put the new ones in a
  `RegistryAuthConfig` with `talosctl`.

Update the agent before a Kubernetes minor upgrade on several control
planes: an older agent keeps the old order.
Run `minosctl manage on` again with this release so that the agent may
list volumes and claims; until then the Checks step says the volumes
were not read. A hub before this one is sent no pinned pods.
An older agent refuses an intent that removes a label or taint, and
changes nothing: update the agent before applying one.
A stored intent that taints every machine, workers included, is now
refused whole: move the taint to a control-plane layer. A worker an
earlier agent gave a taint takes no label update until the taint is
removed with `$patch: delete` (first `kubectl taint` it off the Node if
you set the same taint there by hand).
`minosctl attach --link`, and `attach --apply` without a link, read the
agent image's signature from its registry: the owner's machine needs HTTPS to that registry, or, for an
own build or a mirror without the signatures, `--trust-agent-image`.

## 0.2.0-alpha.11

A pre-release in which the manage mode applies every patch Talos accepts,
with warnings an apply request acknowledges, and an upgrade's drain that a
disruption budget holds pauses on that machine instead of failing it. The
contract's breaking-change check against 0.2.0-alpha.10 finds no breaking
change. The hub's database gains three migrations, run at start.

### Changes

- An upgrade whose drain a disruption budget holds no longer fails the
  machine. The agent checks the budgets before it cordons a machine and
  waits up to the drain timeout with the node untouched; a hold found
  then, or met during the drain, pauses the request on that machine with
  its node uncordoned and the held pods named (`pausedFor: drainHeld`,
  the machine's `holds`). Continue tries the machine again; a person may
  instead pick held pods, which the agent deletes (with their own grace
  period) when it tries the machine again. Each pick is kept on the
  request with who made it and recorded in the audit log.
- The manage agent reports which pods disruption budgets hold, with each
  observation; the upgrade wizard's Checks step shows them by machine
  before a request is made (`budgets` and `budgetHolds` in the upgrade
  targets). Pod, budget and controller names leave the cluster in clear.
- When several machines of a batch are held, one Continue may pick pods
  on each of them. A request paused on a held drain says since when
  (`pausedAt`) and rings the bell once (`upgradeHeld`).
- An apply now changes every patch Talos accepts, not only a short list
  of fields, the code machines run included (images, static pods,
  manifests, files, extension services, the installer). Secrets, the
  cluster's identity and arguments that would lock you or the agent out
  stay refused, and a control plane is never renamed. Each changed path carries warnings
  of a closed list (`mayCutNetwork`, `restartsKubelet`, `notUndone`, ...),
  shown by the intent's read and its validation; an apply request must
  acknowledge them in `acknowledgedWarnings`, or the hub answers 409
  `warningsNotAcknowledged`. The agent checks again and refuses a machine
  `warningNotAcknowledged`.
- After each try the agent opens new connections to the machine's Talos
  API and kubelet; one that stops answering fails the gate
  `newConnectionRefused` and the try rolls back.
- The manage mode's ClusterRole grants `list` of PodDisruptionBudgets and
  `delete` of pods. The agent deletes only a pod a person picked, by its
  UID, on the machine being drained.

### Upgrade notes

- Run `minosctl manage on` again on clusters in the manage mode so that
  the agent gets the two new rights. Until then an agent drains as
  before and a held drain fails the machine `drainBlocked`.
- Until the agent is updated, it refuses the newly allowed paths as
  before (`fieldNotLive`). Scripts that create apply requests must send
  `acknowledgedWarnings` when the version carries warnings.
- Upgrade the hub in place; its store migrates at start. Then update the
  agent of each cluster in the manage mode from the console or with
  `minosctl manage on`.

## 0.2.0-alpha.10

A pre-release that shows upgrades in a cluster's history as requests of
their own, and leads the documentation with a quickstart on one machine.
The contract's breaking-change check against 0.2.0-alpha.9 finds one
accepted change: a new kind of history entry.

### Changes

- History lists upgrade requests. The image changes an upgrade made (its
  machines, in their steps, the fields it moves, to its version) are
  listed inside its entry instead of as "Changed by hand, not through
  minosd"; anything else in that time stays marked. The Applies filter is
  now Requests (applies and upgrades). An API client that refuses entry
  kinds it does not know must take `upgrade`.
- A quickstart (`docs/quickstart.md`): one clean Linux machine to a hub
  with a cluster attached, with Dex, Caddy and an optional test Talos
  cluster. The install guide now starts with one machine.
- The install guide lists the ports the hub listens on and connects to,
  and which must be open; the quickstart says which hosts entry a
  computer needs when the hub's name is in no DNS.

### Fixes

- The pages of an upgrade and of an apply request say how long a machine
  has taken in one form ("9 min 11 s") whether it is at work or done; a
  machine at work was shown as a clock ("9:11").
- "Run checks again" in the upgrade wizards shows that it runs: the rows
  say CHECKING, then a line says when the hub was read and what changed,
  and a changed row is marked with what it was. The step says how old the
  agent's report is; the checks still come from that report.

### Upgrade notes

- No change to the hub's database. Upgrade the hub in place. The agent's
  code is the same as in 0.2.0-alpha.9: updating it is optional.
- `GET /clusters/{clusterId}/history` may answer an entry of kind
  `upgrade`. An API client that refuses entry kinds it does not know must
  be updated before the hub.

## 0.2.0-alpha.9

A pre-release that keeps upgrades in the natural order: at its own
machine the agent hands the request to its standby pod instead of putting
that machine last. The wizards list every version, the ones not reachable
now greyed with the reason, and the cordon is made only once the hub holds
the report that says so. The contract's breaking-change check against
0.2.0-alpha.8 finds no break.

### Upgrades

- Machines are upgraded in the natural order again. Before a step on the
  machine the agent runs on, the agent hands the request to its standby pod
  on another node, which takes it over at once and goes on; that machine
  goes last only when no standby is ready.
- An upgrade's page lists the machines in the order the agent runs them: a
  control plane put off to the end is shown last, as the machine the agent
  runs on.
- The upgrade wizards list every version, grouped by minor. A version a
  request may not name now is grey with its reason; a minor none of whose
  versions can be picked is one line, naming the version to go through
  first. The Kubernetes read gives every patch of the running minor and
  the five after it (from the release markers), not only two versions;
  each version whose path fails on the way carries `via`.

### Fixes

- The agent cordons a machine's node only once the hub has taken the
  report that says so, so a session that ends in between leaves no
  cordon the next one cannot name. A machine asked to reboot in a Talos
  upgrade that does not end done keeps its node cordoned and says so in
  the agent's log with the command; the console says the node may still
  be cordoned.
- The agent's log no longer says an upgrade request ended (canceled)
  when its session stopped the run at a fence; it says so, and the next
  session takes the request over.
- In a Kubernetes upgrade, a control plane in its kubelet's turn no longer
  reports its static pods' steps again ("scheduler tried"): the page
  showed the steps going back after every control plane had moved its
  static pods. Its kubelet's turn has a state of its own,
  `preparingKubelet`, so the page marks the control plane the agent is at
  work on and shows the others waiting for their kubelet. A field found
  changed back in that turn and tried again is said again.
  Between one control plane's kubelet and the next one's turn, no control
  plane is shown at work on its kube-proxy field any more.
- An upgrade request called off while Talos pulls the installer, or while
  a machine's node is cordoned, now ends `canceled`, not `failed` with
  `pullFailed` or `cordonFailed`. A cordon whose answer the call-off cut
  may stay on the node; the agent's log says so, with the command.

### Documentation

- The decision records are shortened to about 300 words each; their
  titles, dates and later notes are kept, the long texts stay in the
  history.
- A TLA+ model of the agent's request run (`docs/design/request_run.tla`)
  is checked with TLC, one configuration per kind of fault; its README
  says what it covers and what it found.

### Upgrade notes

- The hub's database gains one column (schema 36). The hub before this
  one ignores the agent's hand-over of a request and gives it to the
  standby after two quiet minutes, as before.
- A machine's upgrade state gains the value `preparingKubelet`. Upgrade
  the hub before its agents: a hub before this one refuses a report that
  carries it (the agent takes the hub's image, so this is the usual order).
  With an older hub a Kubernetes request stops after the control planes'
  static pods, before any kubelet: cancel it and upgrade the hub.

## 0.2.0-alpha.8

A pre-release that upgrades Kubernetes from the hub: the manage agent
moves each machine's Kubernetes images in Talos's try mode, checks the
images' signatures first, and ends with the manifests sync of `talosctl
upgrade-k8s`. Upgrades can pause after every step, the agent runs as two
pods that hand over, and the user documentation is rewritten short. The
contract's breaking-change check against 0.2.0-alpha.7 finds no break.

### Upgrades

- Kubernetes upgrades from the hub: an upgrade request of kind
  `kubernetes` moves each machine's API server, controller manager,
  scheduler, kube-proxy field and kubelet to a newer patch or the next
  minor, control planes first, each change in Talos's try mode and kept
  only after its health gates pass. Nothing is installed or rebooted.
- In the manage mode, whoever controls the hub can now also move a
  cluster's Kubernetes components to a newer version, restarting them and
  draining nodes.
- A Kubernetes request ends as `talosctl upgrade-k8s` does: the agent
  syncs the bootstrap manifests (kube-proxy, CoreDNS, flannel, their
  RBAC), and a later `talosctl upgrade-k8s --to <version>` finds nothing
  to apply. If the sync fails, the machines stay upgraded and that command
  finishes it.
- The sync brings Talos's changes since the last sync (a newer flannel
  restarts its pods), takes back hand edits to fields Talos sets (CoreDNS
  replicas), and deletes only objects that carry Talos's inventory
  annotation, never a CustomResourceDefinition. What it leaves stays after
  detach, as after `talosctl upgrade-k8s`.
- A control plane with no kube-proxy image set gets
  `registry.k8s.io/kube-proxy` at the target, as `talosctl upgrade-k8s`
  sets it.
- A Kubernetes request is refused before any machine changes when a
  member runs Talos older than 1.13, when the manifests hold objects the
  sync does not apply (an inline CNI manifest, for one: use `talosctl
  upgrade-k8s`), when control planes render different objects, or when the
  target removes flags, admission plugins or APIs the cluster uses. The
  step from 1.37 to 1.38 is refused for now.
- Before any machine changes, the agent checks the signature of every
  Kubernetes image: `registry.k8s.io` images signed by the Kubernetes
  release, the kubelet from `ghcr.io/siderolabs/kubelet` signed by Sidero
  Labs. Images from another repository (a mirror path, a private registry)
  are refused, with no override; upgrade such clusters with `talosctl
  upgrade-k8s`.
- Limit: the check proves each tag resolves upstream to a signed digest.
  It does not bind what a machine pulls (through its registry mirrors,
  which an apply request can change), and an older signed image served
  under the new tag would pass.
- A Kubernetes try that clearly cannot run (a crash-looping component, a
  bad image name, a failed kubelet) is taken back before Talos's window
  ends. The API server of a single control plane still waits for the
  window.
- Step mode: a request made with `pauseAfterEachStep` pauses after every
  step and names the next; Continue runs one step. A running request can
  be paused, or told to run the rest without pauses. While paused nothing
  is cordoned or under way, and a pause never times out.
- Changed: a request that pauses after its first worker now ends there
  when a node keeps a cordon the agent could not give back. Uncordon it by
  hand once checked, and make the request again.
- Changed: an agent that takes a request over finishes the machines left
  mid-step first. Its own machine still goes last.
- The agent uncordons only the Node it cordoned, by its UID. A Node made
  again at the same address, or one an earlier agent cordoned, stays
  cordoned, and the console names the `kubectl uncordon` to run.
- A request refused before any machine changed now says why, in the API
  (`refusedBecause`) and the console.
- The upgrade and apply gates ask each control plane's API server
  (`/readyz`) instead of trusting Talos's pod status, which goes stale
  while the API server is down. The agent's token goes only to a
  control-plane Node presenting the API server's certificate.
- A control plane's etcd is read again right before its reboot; a reboot
  whose answer was lost is never asked again.

### The agent

- The agent runs as two pods on one Lease: one reports, the other stands
  by and takes over through a reboot or drain of one machine. They prefer
  different machines and control planes and tolerate the control-plane
  taint; there is no PodDisruptionBudget, so the agent never blocks a
  drain. An apply request whose pod ends fails; ask again.
- A restart, rollout or drain of the agent's pod no longer leaves the
  cluster without reports for about 90 seconds.
- The agent reaches Talos while the cluster's DNS is down, at the API
  servers' addresses on port 50000 beside `talos.default`. A pod that
  starts while DNS is already down still waits for it.
- The manage mode now holds rights close to cluster-admin, for the
  manifests sync: ClusterRoles and bindings (with escalate and bind),
  CRDs (never deleted), and a Role in `kube-system`. `minosctl manage on`
  and the console say so first; `manage off` and detach remove all of it.
- A manage agent whose Deployment no longer runs the manage mode stops
  acting in it within about 30 seconds.
- An agent update ends done only when a pod of the new image reports; a
  new pod counts as available after 30 seconds; an update is refused when
  the Deployment names another image than the agent's pod runs.

### The hub

- The hub hands out the agent images of its own release, by digest, after
  checking their signatures. Until then it makes no attach link and offers
  no agent update, and says why. The image settings are now overrides; an
  override older than the hub is warned about in the log and the console.
- New setting `agent-registry` (chart: `hub.agentRegistry`) names a mirror
  for the agent images. The chart no longer names the images.
- `GET .../upgrade-targets?kind=kubernetes` lists at most two Kubernetes
  versions, from the Kubernetes release markers or the versions file.

### The console

- An upgrade request's page shows every machine's steps from the start
  (done, now, failed, to come), its role, and says "waits for kubelet" for a
  control plane whose images are done; before, such a control plane was
  shown at work beside the one the agent was on.
- The upgrade wizard upgrades Kubernetes as well as Talos, says which
  checks the agent runs, and chooses the pauses: none, after the first
  worker, or after every step.
- An upgrade's page has Pause after this machine, Continue and Run the
  rest without pauses. A node that may be left cordoned is shown with the
  `kubectl get node` and `kubectl uncordon` commands.
- A Kubernetes request done by an earlier agent, without the manifests
  sync, shows the `talosctl upgrade-k8s --to` command that finishes it.
- After a failed agent update, the command that puts the previous image
  back is shown also when the cluster is connected.

### minosctl

- `minosctl manage on` and `manage off` wait up to five minutes until every
  agent pod runs the new template; otherwise they fail and name what is
  left and the `kubectl` commands to look.
- `minosctl detach` says that a copied agent certificate can mint
  credentials that last much longer than six hours: treat the cluster as
  compromised.

### API

- New: upgrade request kind `kubernetes`, `pauseAfterEachStep`, `nextStep`,
  the `pause` and `run-without-pauses` actions, `manifests`,
  `refusedBecause`, and `olderSettings` on `GET /agent-images`. All new
  words are additions to open enums.

### Fixes

- A late copy of an older upgrade report no longer moves a machine back,
  and a late fence timer no longer cuts a run that was just renewed.
- After a Busy answer the agent says Hello again within 10 seconds, not
  30.
- Code scanning findings fixed in `minosctl attach`, intent refusals and
  the console.

### Documentation

- The README, the FAQ, SECURITY.md and the API description no longer say
  that minosd runs no upgrades: in the manage mode the agent upgrades
  Talos and Kubernetes, drains and reboots machines, and updates itself.
- The user documentation is rewritten short: README and six pages
  (install, attach, manage, hub, limits, faq); docs/agent.md moved to
  docs/manage.md.

### Upgrade notes

- Update every hub process before the agents. An earlier hub refuses this
  agent's new reports, does not know the hand-over between pods, and on
  schema 33 fails every apply poll while a Kubernetes request is pending.
  Run every hub of one store on this release before you use step mode.
- The store's schema moves to version 35 at the hub's start.
- Run `minosctl manage on` with this release's `minosctl` on every cluster
  in the manage mode before you update its agent from the console.
  Without it, Kubernetes requests are refused `rightsMissing`, an agent
  update ends `imageUnknown` or `notBack`, and on a cluster switched to
  the manage mode before its ClusterRole existed every apply request
  stops with `notControlPlaneNode`.
- An attached cluster keeps one agent pod until its Deployment is applied
  again: `minosctl attach` again in the observe mode, `minosctl manage on`
  in the manage mode, or this release's `agent.yaml` or `manage.yaml` with
  `kubectl apply --server-side --field-manager=minosctl`. Never put an
  earlier agent image into the new manifest.
- A detach by an earlier `minosctl` leaves the manage Role and RoleBinding
  in `kube-system`. Remove them with `kubectl --context KUBE_CONTEXT -n
  kube-system delete rolebinding,role -l
  app.kubernetes.io/managed-by=minosctl --field-selector
  metadata.name=minosd-agent-manage`.
- Egress of the agent's pods: the API servers' addresses on port 50000.
  The manage agent also needs every control plane on the API server's port
  (6443 unless configured otherwise), and `registry.k8s.io` and `ghcr.io`
  over HTTPS for Kubernetes upgrades. Each control plane's Node must carry
  `node-role.kubernetes.io/control-plane`, or every upgrade and apply
  request stops before any machine changes.
- Egress of the hub: `ghcr.io` at start (or name a mirror with
  `hub.agentRegistry`, or set both images), and
  `https://dl.k8s.io/release/stable-1.N.txt` for Kubernetes targets (or
  set `--kubernetes-release-url`, or give `--talos-versions-file` an
  object with a `kubernetes` list; a plain array still works and gives no
  Kubernetes targets).
- Leave `hub.agentImage` and `hub.agentManageImage` (or `agent-image` and
  `agent-manage-image`) empty to hand out the hub's own images.
  `--reuse-values` keeps an earlier chart's images: upgrade with
  `--reset-then-reuse-values`, and clear the two values if you set them.

## 0.2.0-alpha.7

A pre-release that lets the manage agent upgrade machines installed
without the image factory: a stock amd64 machine with no extension takes
the factory's installer of the empty schematic, signature-checked. An
upgrade request may also name a schematic of official extensions, which
the agent checks against the factory's text, with an acknowledgement.
The contract's breaking-change check against 0.2.0-alpha.6 finds no
break.

### API

- An upgrade request may name the image factory schematic of every chosen
  machine's installer (`schematic`) and acknowledge that machines whose own
  schematic differs change their extensions (`schematicOverride`). The
  agent reads the schematic from the factory, checks its content against
  the id and takes only official system extensions
  (`schematicNotExtensionsOnly` otherwise: no kernel arguments, META,
  embedded configuration or overlay). The installer still comes from the
  factory, its signature checked for that schematic. Without the
  acknowledgement the agent refuses such a machine before any machine
  changes (`schematicNotAcknowledged`). A machine's own schematic that
  holds more than official extensions is never replaced
  (`ownSchematicNotExtensionsOnly`). Machines already at the target keep
  theirs. New words: the
  rules `notASchematic` and `overrideWithoutSchematic`, the conflict
  `agentCannotNameSchematic` (an agent of an earlier release, which the hub
  never gives a named schematic).

### Console

- The upgrade wizard's Options choose the installer's schematic:
  Automatic, or one named and confirmed. Review and the request's page say
  it.

### Fixed

- An upgrade request is no longer refused with `schematicUnknown` on
  machines installed without the image factory and without extensions
  (Talos's own installer or image): the agent upgrades them with the
  factory's installer of the empty schematic, as `talosctl upgrade` does
  by default on metal, its signature checked as any other, on amd64 only
  (another architecture is refused, `stockOtherArch`: an image with an
  overlay looks the same). A machine with extensions and no schematic is
  refused with its own reason, `extensionsNoSchematic`, which the console
  says in words.
- The upgrade wizard told the owner of an agent that does not run upgrades
  to update it; it now says to run `minosctl manage on` with this release,
  which is what gives the agent its own pod's name and the drain's rights.

### Upgrade notes

- The store's schema moves to version 31 at the hub's start (two columns of
  upgrade requests, one of clusters).
- A request that names a schematic needs an agent of this release: an
  earlier agent is refused with `agentCannotNameSchematic` until it is
  updated. Requests without a schematic work with either.
- Update the agent from the console (the hub offers its own manage image).
  A hub whose settings name the agent's images (`--agent-image`,
  `--agent-manage-image`, or the chart's `hub.agentImage` and
  `hub.agentManageImage`) keeps handing out those: set them to this
  release's digests, or leave them unset with the chart, before you update
  the agents.

## 0.2.0-alpha.6

A pre-release in which a cluster in the manage mode can be upgraded to a
newer Talos from the hub: an upgrade request, run by the cluster's own
agent machine by machine, with the installer's signature checked in the
agent, the etcd gate read right before each control plane's reboot, and a
drain by eviction. The console gains a wizard and an upgrade's page. The
manage mode gains a ClusterRole for the drain and a toleration of a
cordoned node: run `minosctl manage on` again (see the upgrade notes).
The API gains the resources `upgrade-requests` and `upgrade-targets`; the
contract's breaking-change check against 0.2.0-alpha.5 finds no break,
and what a viewer may read changes (see the upgrade notes).

### API

- The intent refuses only the cluster's own secrets: fields Talos redacts,
  the `RegistryAuthConfig` and `RegistryTLSConfig` documents, and a private
  key anywhere in the text (a PEM block that is not a certificate, a
  request, a revocation list, a public key or a signature, its base64, a
  binary scalar). Free-form fields (files, environments, manifests,
  untyped configuration, any CRI fragment), secret-named keys, URLs with
  credentials and certificates are stored as written. The refusal reasons
  keep their names; `keyMaterial` now means a private key and
  `secretField` a secret document.
- A viewer of a cluster reads its intent, layers and kept versions without
  their text and digest, and its history without values; operators and
  admins read them.
- The manage mode does not apply the owner's free-form fields: files,
  environments, pods, a registry's configuration, log destinations, the
  kubelet's credential provider and extra configuration, manifests and the
  1.14 documents that hold them are stored and compared, and an apply that
  changes one is refused (`fieldNotLive`). A registry's configuration and
  log destinations are no longer settings.
- A revert never removes a CA certificate, an accepted authority, the
  service-account issuer, the cluster's id, name or endpoint, or a
  machine's type.
- Upgrade requests, the hub's side: `POST/GET
  /clusters/{clusterId}/upgrade-requests`, with cancel and resume, for an
  upgrade of Talos on a cluster's machines; one of an upgrade request, an
  apply request and an agent update is open on a cluster at a time (the
  new conflict `upgradeOpen` of the other two). The hub refuses them with
  the conflict `agentCannotUpgrade` until the cluster's agent says that it
  runs them.
- Upgrade targets: `GET /clusters/{clusterId}/upgrade-targets` lists the
  stable Talos versions newer than the oldest one a machine runs, newest
  first, each with its relation and checks (the step from each machine's
  version and the running Kubernetes by Talos's own tables, etcd, the
  agent, what is open) and what only the agent checks. The hub reads the
  list from the image factory (`--talos-factory-url`, at the first read,
  kept an hour) or from a file (`--talos-versions-file`), and answers 502
  with `versionList` when it has none. A target older than a machine's
  version fails its path (`wouldDowngrade`); while the agent does not
  report, the checks of the view are `unknown` (`viewNotCurrent`).
- Import from the cluster: `GET /clusters/{clusterId}/intent/import-proposal`
  proposes the intent's first version from the agent's last report of the
  settings, the fields the manage mode may change (values equal on every
  machine as the text, on a role as a role layer, the rest as one
  machine's layer, at most 100 layers; settings held only as digests and
  the kubelet's image left out and listed), for operators; it stores
  nothing, and a 409 says why in `conflict`. The console's page of that
  name saves the ticked parts with the existing create operations.
- Upgrade requests over the agent link, the hub's side: the agent says in
  its Hello whether it runs them (recorded at every Hello), the hub gives
  one in the reply of the agent's poll, and the agent reports each machine
  (state, reason word, the version it ran, times, the installer's digest),
  its pause and its end. A machine of a request shows `installedDigest`,
  and the machine state `alreadyAt` (it ran the version already) joins the
  list; `skipped` now means only that the run stopped before the machine.
  The reason `notTaken` joins the closed list: a request still pending
  after thirty minutes, or whose agent says in a new session, before it was
  given the request, that it no longer runs them, ends with it. A request
  the agent was given ends `agentLost` when the agent says nothing of it
  for ten minutes, says in a new session that it no longer runs them, is
  asked for it from another session before it said it runs it (at once),
  or does not report the end of a canceled one within its drain timeout and
  ten minutes. While an upgrade request is open the hub gives no apply
  request and no agent update, also ones a hub of an earlier version made.
  The manage agent of this release runs them (Manage mode, below).
- Upgrade requests are taken over by the agent's next session: a request
  that runs or is paused when its agent's session ends (its pod restarted,
  or the machine it ran on rebooted) and was not heard of for two minutes
  is given to the cluster's next session that runs upgrade requests, with
  the last step of each machine and whether its pause was resumed, before
  its ten minutes run out; reports of the earlier session are refused from
  then on. A paused request nobody resumed stays paused across a takeover,
  and a report that moves any machine before the resume is refused; the
  agent's engine pauses before it changes any machine on such a takeover.
  A request of every machine is given for the machines of the cluster's
  view at that moment: a machine that joins later is `notChosen`, and the
  request is `done` when every machine of that list is; a view of more
  than 256 machines, or with a machine named by no address, ends it
  `refused` at once. A request the hub ended (`agentLost`) after the agent
  began it holds the cluster, until the agent reports its end or for its
  drain timeout and ten minutes: no apply request, agent update or other
  upgrade request is given meanwhile. A machine's reason must be a word of
  the agent's list; a report that names no machine, an end included, keeps
  the machines.

### Manage mode

- The manage agent runs Talos upgrade requests. It checks the path, the
  Kubernetes version and the image factory's signature of each machine's
  installer before it changes any machine, then takes the control planes
  one at a time, a first worker alone, the workers in batches and the
  machine it runs on last: install, cordon and drain when asked, reboot,
  the version read in full, the gates, uncordon. It says in its Hello that
  it runs upgrade requests only when its own pod is named to it (the
  Downward API of this release's manage Deployment) and its account has
  every right of the manage mode's ClusterRole, asked of the cluster by a
  SelfSubjectAccessReview at every Hello; otherwise it says why once in
  its log and the hub refuses requests with `agentCannotUpgrade`. A
  machine is rebooted only after the hub took the report that says it
  reboots. A run whose reports the hub has not taken for 90 seconds, or
  whose session or Lease is lost, changes no machine from then on and
  reports no end; after 90 seconds of silence the agent also starts a new
  session, and the hub's takeover gives it the request, as when the
  agent's own machine reboots under it. The only node of a cluster that
  takes pods is neither cordoned nor drained (`notDrainedOnlyNode`); a
  run whose rights are gone when it begins is refused (the agent's log says
  `rightsMissing`). A review of the rights the cluster does not answer is
  asked again three times before the Hello goes out without
  `upgrade_requests`. A fresh request fenced before the hub took any of its
  reports keeps the session and is run again when the hub gives it again. The manage mode's Deployment
  tolerates a cordoned node (`node.kubernetes.io/unschedulable`,
  `NoSchedule`), so that the agent's pod comes back to its own machine
  after that machine's upgrade; `manage off` removes the toleration. The
  observe image holds none of this code.
- `minosctl manage on` also applies the ClusterRole and
  ClusterRoleBinding `minosd-agent-manage` (of no namespace): list and
  patch of Nodes, list of Pods, create of `pods/eviction`, for upgrades
  (the node's Ready, and the drain: cordon by `spec.unschedulable`,
  eviction through the Eviction API, uncordon; DaemonSet pods, mirror pods
  and the agent's own pod, named by the Downward API, are left). The
  roles are applied and checked before their bindings, and a switch that
  fails asks to delete what it created. `manage off` and detach delete
  them, also when the hub is gone; attach asks the cluster that the
  agent's account may neither patch Nodes nor evict Pods and refuses when
  it may; `manage off` asks the same after the observe agent runs and ends
  with an error when it may; attach refuses to go on over them. They are in the attach inventory. The code
  that uses them is in the manage build only.

- On Talos 1.14 the manage mode applies a CRI fragment
  (`CRICustomizationConfig`) of reviewed keys (today Spegel's
  `discard_unpacked_layers`), and adds the document where a machine has
  none; containerd restarts, the machine does not reboot (seen with
  talosctl on a 1.14 stand; the engine's own try was not run there). A
  fragment replaces a machine's fragment of the same name whole. minosd
  never removes a fragment: use `talosctl`.

### Console

- Talos upgrades from the console, on a cluster in the manage mode that
  takes requests: **Upgrades** in the cluster's tree lists its upgrade
  requests, and **Upgrade Talos…** opens a wizard at its own address
  (`/clusters/<id>/upgrades/new`), one step per screen: what (Talos;
  Kubernetes is not offered yet), the version (from the upgrade targets,
  a version whose checks fail cannot be picked), the checks (the hub's
  five, and the installer's signature and disruption budgets said as the
  agent's), the options (machines, drain and its timeout, workers at
  once, a pause after the first worker, two control planes only when
  allowed) and the review (every machine in the order the agent takes
  it), then Start. An upgrade's page (`/clusters/<id>/upgrades/<id>`)
  follows it live: each machine's step, version and time, Stop after
  this machine and Resume, and what a stopped upgrade left (a version
  installed and not rebooted, one Talos rolled back, a cordon) with the
  `talosctl` or `kubectl` command that finishes it. Stop is not a
  rollback.
- On a cluster that manages, the cluster's tree has ten pages: the digits
  open the first nine, and Attachment is reached by `]` or the tree.

### Install

- The chart takes the Talos versions the upgrade wizard offers:
  `hub.talos.factoryURL` (the hub's default, `https://factory.talos.dev`;
  empty for none) and `hub.talos.versionsConfigMap` (a list in a
  ConfigMap, for a hub with no way to the factory).
- A hub on one machine with systemd: `docs/install.md` gains "One
  machine" (download and verify a release, a system user, the settings,
  the unit, TLS at a proxy in front, the agent link's port beside it, the
  first admin, backup and upgrade), and `deploy/systemd` holds the unit,
  sandboxed to its state directory with no capabilities, and the example
  settings. `make vm-test` runs that installation under systemd in a
  container.
- Correction: the notes of 0.2.0-alpha.4 listed this
  installation, but it was not in that release nor in 0.2.0-alpha.5; it
  is in this one.

### Fixed

- `minosctl intent format` and `minosctl intent rewrite` say the hub's
  own reason for a 503: a validation that took longer than the hub allows
  was reported as a token the hub could not check.

### Upgrade notes

- A cluster switched to the manage mode by an earlier minosctl lacks the
  manage mode's ClusterRole, and its agent's Deployment does not name the
  agent's own pod: run `minosctl manage on` again with this release before
  asking it for any upgrade (every upgrade reads the nodes' Ready, not
  only one with a drain). Until then the agent does not say that it runs
  upgrade requests, and its log says why. Detach and `manage off` of
  this release's minosctl remove the ClusterRole; an earlier minosctl
  does not know it: its `manage off` leaves the agent's account able to
  patch Nodes and evict Pods, and its detach leaves the two objects.
  Delete them by hand (`kubectl delete clusterrolebinding,clusterrole
  -l app.kubernetes.io/managed-by=minosctl
  --field-selector metadata.name=minosd-agent-manage`); this
  release's attach refuses while the account holds those rights, and its
  `manage off` switches the agent to the observe image and then ends with
  an error that names the grant.
- An agent of an earlier release reads the intent with the earlier rules:
  it compares nothing against a text that holds a field they refused until
  it is updated.
- Viewers no longer read the text of an intent: grant operator to whoever
  needs it.
- These are no longer settings, and the manage mode no longer changes
  them: a registry's configuration (`machine.registries.config`, its auth
  and TLS), `machine.pods`, `machine.logging` (its destinations),
  `machine.kubelet.extraConfig` and `machine.kubelet.credentialProviderConfig`.
  An updated agent leaves them out of the Settings tab; the hub still takes
  them from an agent of an earlier release.

## 0.2.0-alpha.5

A pre-release in which the agent of a cluster in the manage mode can be
updated from the hub, and checks the update's signature itself: only a
release of this project's manage agent, newer than the one that runs, is
taken. The API gains the resource
`agent-updates`, the field `agentImage` of a cluster's attachment, the
event kind `agentUpdate` and the conflict `agentUpdateOpen` of an apply
request; no existing operation changes.

### Upgrade notes

- An agent of 0.2.0-alpha.4 or earlier in the manage mode takes no update
  from the hub: it holds no signature check, says no image, and its Role
  lacks the rule. Run `minosctl manage on` once with this release's manage
  image; it writes the Role with the new rule and the agent that checks
  signatures. Agents in the observe mode are updated by `minosctl attach`
  as before.
- The store gains two tables, `agent_images` (a cache, said again at every
  agent's session) and `agent_updates`.
- The hub reads the signature of its `agent-manage-image` from the image's
  registry at its start and, when that failed, when an update is asked
  for: an anonymous pull of the image's
  OCI referrers, or of the tag `sha256-<hex>` where the registry has no
  referrers API. A hub that cannot reach the registry, or a registry that
  serves no referrers or needs credentials, takes the signature as a file:
  `agent-manage-image-bundle-file`. Without either, agent updates are
  refused and everything else works as before.
- While an agent update of a cluster is open, an apply request of it is
  refused (409, `agentUpdateOpen`) and none is offered to the agent.

### Management

- `POST /clusters/{id}/agent-updates` asks the agent of a cluster in the
  manage mode to change the image of its own container to the hub's
  `agent-manage-image`; `GET` lists and reads them. States `requested`,
  `sent`, `done`, `refused` and `failed`, each with a reason from a closed
  list. The console's Attachment tab offers "Update agent" when the agent
  runs another image of the same repository, and shows the owner's command
  that puts the previous image back when an update failed because the
  agent did not come back and the cluster is disconnected
  ([ADR-0096](docs/adr/0096-agent-update.md)).
- The agent takes the update only when the image's signature, relayed by
  the hub and checked by the agent offline against a Sigstore trusted root
  built into it, shows a release of the manage agent made by this
  project's release workflow at a release tag, for exactly that digest, of
  a version higher than the agent's own. It changes only the image, by a
  server-side apply under the field manager `minosctl` at the version of
  the Deployment it read, after a dry run that must change nothing else
  and an Event naming both images; the ways back (`minosctl manage on`,
  `kubectl apply --server-side --field-manager=minosctl`) meet no conflict.
- The manage mode's Role `minosd-agent-manage` gains `get` and `patch` of
  the agent's own Deployment `minosd-agent`, by its name. The attach
  inventory says so.
- New dependencies: `github.com/sigstore/sigstore-go` v1.4.0 in the manage
  agent only, and `github.com/google/go-containerregistry` raised to
  v0.22.1 in the hub ([dependencies](docs/dependencies.md)).

## 0.2.0-alpha.4

A pre-release that names machines by their host names, says which etcd
members are healthy, and adds a bell and the running applies to the
console's top bar. It also documents installing the hub on one machine
under systemd. The API is still `v1alpha1`; it gains operations and no
existing one changes.

### Upgrade notes

- `helm upgrade` from 0.2.0-alpha.3 keeps the store and the link CA. The
  store gains two tables, `notifications` and `notification_read_marks`;
  the bell starts empty.
- A cluster whose agent is of an earlier release keeps showing its machines
  by address and its etcd members as "unknown" until its agent is updated
  (`minosctl attach` again, or `minosctl manage on` in the manage mode).
- An agent of this release sends host names in clear and etcd's member
  status only to a hub that says it takes them, decided when its session
  begins. After rolling the hub back to an earlier release, restart the
  agents' pods (`kubectl rollout restart deployment/minosd-agent -n
  minosd-system`) so that they report to it again.

### Observation

- Machines are named by their host names. The agent sends the host name of
  a member and of an etcd member in clear when it has the strict form of a
  DNS name (lower-case labels of letters, digits and inner `-`, at most 253
  characters, a last label that is not all digits) and as a digest
  otherwise; the hub refuses any other text there. `Machine.hostname` holds
  that name, or the machine's address when the agent sent a digest; the
  address stays first in `addresses`. The console shows the name with the
  addresses beside it
  ([ADR-0094](docs/adr/0094-member-host-names-in-clear.md)).
- The etcd members table says whether each member is healthy and which
  machine runs it. Each control plane's etcd reports its own member id, the
  number of its errors (never their text) and whether it knows a leader; a
  member whose etcd reports no error, knows a leader, and whose Talos
  service is running and healthy is shown healthy; otherwise not healthy,
  or unknown when it could not be told.

### API

- `GET /apply-requests` lists the apply requests of every cluster the
  caller may read, by the rule of the list of clusters, filtered by state
  ([ADR-0093](docs/adr/0093-fleet-apply-requests.md)).
- `GET /notifications` lists the newest notifications of the clusters the
  caller may read: an apply request ended (with its outcome), a cluster went
  disconnected or came back, an agent said goodbye. Each holds ids, a kind
  and an outcome, nothing from the cluster; the hub keeps the newest 100 of
  each cluster and 1,000 in all. `GET` and `PUT /notifications/read-mark`
  read and move the caller's read mark, which only moves forward and is
  held at the newest notification, with the count of what is newer. The
  event stream gains the kind `notification`
  ([ADR-0095](docs/adr/0095-notifications.md)).

### Console

- The top bar shows the applies that run in the fleet ("1 running · v8 on
  prod-us-gw"; several open as a list) and a bell with the count of unread
  notifications, their list, and Mark all read.
- Each row of a machine list has a menu (the ⋮ button, or Shift F10 and the
  context-menu key on the chosen row): open the machine, patch it, the
  cluster's Activity, copy its address, and copy a `talosctl -n <address>
  version` command that uses your own talosconfig.

### Install

- `docs/install.md` gains "One machine": download and verify a release, a
  system user, the settings file, a sandboxed systemd unit
  (`deploy/systemd/minosd.service`), TLS in front with the agent link passed
  through untouched, the first admin, backup and upgrade. `make vm-test`
  runs the documented install under systemd in a container.

### Fixed

- A cluster's overview said "0 of N members healthy" for etcd, in red, on
  every cluster. The row now counts the control planes whose etcd service
  Talos reports running and healthy, and says "unknown" when Talos did not
  answer.

## 0.2.0-alpha.3

A pre-release that makes the Helm chart the main way to install the hub:
the chart now takes your own PostgreSQL, and with it runs the hub's roles
as separate Deployments. The API is still `v1alpha1` and unchanged.

### Upgrade notes

None. `helm upgrade` from 0.2.0-alpha.2 keeps the SQLite store and the link
CA on the volume; the store gains the link CA certificate beside its
fingerprint, recorded at the first start of this version that serves the
agent link. A SQLite release stays on SQLite: moving its data into
PostgreSQL is not offered.

### Install

- The chart takes your own PostgreSQL: `store.type: postgres` with
  `store.postgres` (host, port, database, user, an existing Secret with the
  password and, by `userKey`, the user, `sslMode` with `verify-full` by
  default, the server's CA from a Secret or a ConfigMap key, other libpq
  parameters). No password is a value: the chart mounts only the chosen
  keys of the Secret as files and writes a connection string without a
  password into a ConfigMap. With it, the roles run as separate
  Deployments with more replicas of `api` and `worker`; `all` and `gateway`
  stay at one, and only a pod that serves the agent link gets the data
  volume. A changed password takes a `kubectl rollout restart`. Moving a
  SQLite store into PostgreSQL is not offered. `store.postgres.host` is
  one host name or address, and `params` refuses what the chart sets
  itself, `dbname`'s alias `database` included.
- The hub takes `--store-password-file` and `--store-user-file`
  (`MINOSD_STORE_PASSWORD_FILE`, `MINOSD_STORE_USER_FILE`) beside
  `--store-dsn-file`: the password and the user from files of their own,
  never through the text of the connection string. A password file next to
  a string that gives a password is refused.
- A process without the agent link (`--role=api`) takes the link CA
  certificate for attach links and `GET /link-ca` from the store at each
  use, checked against the recorded fingerprint, and needs no file of the
  gateway's volume; after the link CA is started over it serves the new
  one, and a file of the old one given to it is refused, not served. The
  chart gives such a pod `hub.link.publicAddress`, which every attach link
  names. A certificate file given to it must be the recorded CA's and one
  plain certificate, or it does not start: a bundle or text in that file
  used to pass the start and fail every read of the link CA with a 500.

## 0.2.0-alpha.2

A pre-release that fixes what installing alpha.1 from its chart showed, a
layout shift of the console, and updates the Talos client library. The API
is still `v1alpha1`; this release only adds to it.

### Upgrade notes

None. `helm upgrade` from 0.2.0-alpha.1 keeps the store and the link CA on
the volume; attached clusters reconnect on their own. Agents already in
clusters keep running the alpha.1 agent image, and the hub accepts them.
To move a cluster to the alpha.2 agent, detach it, remove it from the hub
and attach it again: a cluster whose agent was bound gets no new attach
link, so its record and the history the hub kept for it go
([limits](docs/limits.md)). (Corrected after the release: the notes at
the tag said "until they are attached again".)

### Attach

- `GET /link-ca` reads the hub's link CA certificate and its SHA-256
  fingerprint (never the key), for any person who can view something.
  `minosctl link-ca --out FILE` saves it and prints the fingerprint to
  compare with the hub's log: the file for `attach --apply --hub-ca-file`
  on a chart install, where the certificate was only on the hub's volume.
- `minosctl attach --link-file FILE` (mode 0600 or stricter) and
  `--link -` (standard input) take the one-time attach link without putting
  it in shell history or the process list; `--link URL` still works and
  says so.
- The chart's notes say that `minosctl attach --link` fetches from the
  hub's public address (and honours `HTTPS_PROXY`), and hint at the scope
  `groups` when the configured scopes lack it.

### Console

- A cluster's overview is drawn once all of its reads have answered, so
  nothing moves when the machines answer last.

### Dependencies

- Talos machinery v1.14.6 (the client library; `minosctl version` shows
  it), pgx v5.13.0, golang.org/x/crypto v0.59.0, oapi-codegen runtime
  v1.9.0. goose and gRPC stay where they were: see docs/dependencies.md.
  The release build and CI use actions/setup-go v7.1.0; the API's lint uses
  @redocly/cli 2.79.0.

## 0.2.0-alpha.1 (first public release)

The first public release of minosd, an alpha. It observes clusters by
default, and manages them where their owner switches the manage mode on in
the cluster. The manage mode is experimental: do not switch it on in
production yet ([limits](docs/limits.md#the-manage-mode-experimental)).
The API is `v1alpha1` and may change between pre-releases.

### Attach and detach

- `minosctl attach` adds the agent to a Talos cluster (Talos 1.13 from
  1.13.10, and 1.14) and `minosctl detach` removes it, also when the hub
  is gone. Both talk to the Kubernetes and Talos APIs themselves, print
  their plan and ask before they change anything; `--dry-run` only prints
  it.
- Attach records in which form each control plane held the Talos feature
  it switches on, in the cluster and in a file on the owner's machine;
  detach puts every machine back to exactly that.
- Everything attach adds is listed in one inventory, generated from the
  code ([attach](docs/attach.md)). Detach removes it, apart from the
  objects Talos itself creates for its feature, which the inventory names.
- The console attaches a cluster with a one-time link the hub serves once.

### Observation

- The agent dials out to the hub and sends whole snapshots: machines,
  Talos and Kubernetes versions, health, etcd, the kubelet, the control
  plane's static pods, and the Deployments and DaemonSets of
  `kube-system`.
- Secrets are removed in the cluster with Talos's own redaction; other
  values leave in clear only on a reviewed allow-list generated from the
  Talos machinery's types, and otherwise as keyed digests whose key stays
  in the cluster ([how minosd works](README.md#how-it-works)).
- The hub checks every report and refuses one that holds key material. It
  keeps the history of changes of each cluster, and shows a silent agent as
  stale after two minutes and disconnected after three.
- The agent reports the fields of the configuration that the manage mode
  may change, with a value only where it is safe by type
  ([ADR-0084](docs/adr/0084-cluster-settings.md)).

### The owner's intent

- A cluster can have an intent: Talos patches that say what its machines
  should hold, with targeted layers for a role, for node labels or for one
  machine ([ADR-0057](docs/adr/0057-cluster-intent.md),
  [ADR-0076](docs/adr/0076-targeted-intent-layers.md)).
- The hub refuses key material and the places where secrets usually live,
  validates the text against each supported Talos line, keeps the newest
  100 versions, and lays a text out or rewrites it for Talos 1.14 on
  request (`minosctl intent format`, `minosctl intent rewrite`).
- The agent compares every machine with the intent and reports per path
  `matches`, `differs`, `absent` or `invalid`, never a value.

### The manage mode (experimental)

- The owner switches it on and off in the cluster, with `minosctl manage
  on` and `off` or with `manage.yaml`; the hub cannot. It runs a separate
  agent image; the observe image holds no code that applies a
  configuration ([the manage mode](docs/manage.md)).
- An apply request applies the current intent to every machine or to
  chosen ones, when the cluster's setting `apply` is `onRequest`. The agent
  builds each configuration from the one the machine holds, applies it in
  Talos's try mode behind health gates on every control plane, and keeps
  it only when they pass. Control planes go one at a time, workers in
  batches after the first.
- Each machine reports its steps as they happen; an apply can be called
  off. The revert of an apply makes a new version of the intent that takes
  it back ([ADR-0082](docs/adr/0082-revert-of-an-apply.md)).
- Nothing of a configuration, of the intent or of Talos's answers leaves
  the agent: reports, Events and logs carry addresses, paths, states and
  reasons from closed lists.

### Access

- Sign-in with OpenID Connect at your own identity provider; tested with
  Dex and Keycloak.
- Three roles, viewer, operator and admin, bound to people or groups for
  the whole fleet, for chosen clusters or for clusters by label. Who
  reaches a cluster, and through which grant, is an API read.
- Tokens issued by the hub, which never grant more than their creator
  holds; `minosctl login`, `whoami` and `token`. An append-only audit log.

### The hub and the console

- One static binary with the API, the console and the background jobs,
  and its own store: SQLite, or PostgreSQL with several API replicas. A
  Helm chart.
- The console is built into the binary and calls only the public API.
  Lists are searched, sorted and paged by the hub.
- Structured logs, Prometheus metrics, health endpoints and optional
  trace export over OTLP.

### Releases

- What a release holds and how to verify it is in
  [docs/release.md](docs/release.md).

### Upgrade notes

None: the first public release.
