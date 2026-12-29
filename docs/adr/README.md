# Architecture decision records

Short records of the decisions that shape minosd: context, decision,
consequences, dated when decided. A record not built yet says so. A
later record that amends one is named in its "Later" paragraph.

| ADR | Decision | Date | Status |
|---|---|---|---|
| [0001](0001-clean-room.md) | A clean room towards Sidero Omni | 2026-11-20 | accepted |
| [0002](0002-agent-in-the-cluster.md) | Attach and detach freely; authority comes from an agent inside the cluster | 2026-11-20 | accepted, amended by 0012 and 0013, refined by 0015 and 0017 |
| [0003](0003-a-layer-over-the-clusters.md) | A layer over the clusters, not the store of their configuration | 2026-11-20 | accepted, refined by 0020 |
| [0004](0004-secrets-of-created-clusters.md) | Secrets of clusters created through minosd are not stored | 2026-11-20 | accepted |
| [0005](0005-api-first.md) | API first: TypeSpec, a committed OpenAPI 3.1 contract, generated Go | 2026-11-20 | accepted, refined by 0014 |
| [0006](0006-one-binary-hub.md) | A hub: one static binary with its own HTTP API and a small store | 2026-11-20 | accepted, refined by 0016 and 0020 |
| [0007](0007-license.md) | Apache License 2.0, open for good | 2026-11-20 | accepted |
| [0008](0008-web-interface.md) | The web interface: a client-only React single-page application with a measured budget | 2026-11-20 | accepted, refined by 0031 and 0034 |
| [0009](0009-first-release-observes.md) | The first release only observes | 2026-11-20 | accepted, refined by 0012 and 0017 |
| [0010](0010-talos-versions-and-names.md) | Supported Talos versions, and names | 2026-11-20 | accepted, refined by 0013, 0016 and 0018 |
| [0011](0011-sidero-link.md) | SideroLink for fresh machines and created clusters | 2026-11-20 | accepted |
| [0012](0012-agent-holds-os-admin.md) | The agent holds os:admin inside the cluster; its certificate never leaves the pod | 2026-11-21 | accepted, amended by 0015, amended for Talos 1.15 by 0254 |
| [0013](0013-what-detach-leaves.md) | Detach leaves what Talos itself creates for its feature, and says so | 2026-11-21 | accepted, amended for Talos 1.15 by 0262 |
| [0014](0014-contract-chain.md) | The contract chain: tools and gates | 2026-11-21 | accepted |
| [0015](0015-allow-list-and-digests.md) | What the agent sends is an allow-list; every other value leaves as a keyed digest | 2026-11-21 | accepted, refined by 0018, 0057 and 0150 |
| [0016](0016-roles-and-scaling-seams.md) | One binary with roles and scaling seams; Kubernetes practice in the chart | 2026-11-21 | accepted |
| [0017](0017-agent-link.md) | The agent link: typed calls out to the hub, a join token and a CSR | 2026-11-21 | accepted, refined by 0033 and 0035, amended by 0119, amended for Talos 1.15 by 0258 |
| [0018](0018-allow-list-from-machinery-types.md) | The allow-list is generated from the Talos machinery's Go types | 2026-11-21 | accepted |
| [0019](0019-sign-in-and-permissions.md) | Sign-in and permissions: OIDC in the hub, a cookie session, roles, hub-issued tokens, audit | 2026-11-21 | accepted, refined by 0053, 0054 and 0055 |
| [0020](0020-storage.md) | Storage: SQLite without cgo, goose, sqlc, PostgreSQL later, marked tables | 2026-11-21 | accepted |
| [0021](0021-releases.md) | Releases: goreleaser, cosign, SBOM, attestations once public | 2026-11-21 | accepted, refined by 0028 |
| [0022](0022-permissions.md) | Permissions: one table, no access by default, tokens bound to their creator | 2026-11-22 | accepted, refined by 0052, 0053, 0054 and 0055 |
| [0023](0023-hub-process.md) | The hub process: configuration, listeners, sign-in paths, sessions | 2026-11-22 | accepted |
| [0024](0024-agent-reports-are-checked.md) | The hub checks a report of an agent before it stores any of it | 2026-11-22 | accepted |
| [0025](0025-agent-observation.md) | The agent's observation: three forms of a value, forms for clear values, one Secret the agent writes | 2026-11-22 | accepted, refines 0012, 0015 and 0018, refined by 0150 |
| [0026](0026-attach-with-the-owners-tools.md) | Attach and detach run with the owner's own tools and files, and never read the join token | 2026-11-22 | accepted, refined by 0062 |
| [0028](0028-release-build.md) | The release build: from the commit only, a draft on a tag | 2026-11-22 | accepted |
| [0029](0029-image-and-chart.md) | The image is built with ko; the chart runs one restricted pod | 2026-11-22 | accepted |
| [0030](0030-attach-records-what-the-feature-was.md) | Attach records what the Talos feature was, and detach puts back exactly that | 2026-11-22 | accepted, amended for Talos 1.15 by 0262 |
| [0031](0031-interface-look-and-structure.md) | The interface's look and structure: a dense console in the "slate" style | 2026-11-22 | accepted; its look and frame superseded by 0088 |
| [0032](0032-dependency-updates.md) | Dependency updates: version updates follow rules, security updates are never held back | 2026-11-22 | accepted |
| [0033](0033-agent-link-protocol.md) | The agent link protocol: sessions fenced by epochs, streams with sequence numbers, snapshots that cannot go back | 2026-11-22 | accepted |
| [0034](0034-interface-in-the-binary.md) | The web interface is embedded in the hub binary and served from the API's origin | 2026-11-22 | accepted |
| [0036](0036-detach-needs-the-owners-record.md) | Detach acts on the record in the cluster only where the owner's own copy agrees | 2026-11-22 | accepted, refined by 0062, amended for Talos 1.15 by 0262 |
| [0035](0035-link-ca.md) | The hub's link CA: what it signs, for how long, and where its key lives | 2026-11-22 | accepted |
| [0037](0037-link-ca-on-the-data-volume.md) | The hub creates its link CA at its first start; the chart keeps it on the data volume | 2026-11-23 | accepted |
| [0038](0038-enrolment-and-sessions.md) | Enrolment on the link's own port; sessions as an epoch in the store and a timer in memory | 2026-11-23 | accepted, amended for Talos 1.15 by 0258 |
| [0039](0039-snapshot-commits.md) | A snapshot is assembled in memory and published in one commit; what a chunk may carry is checked by the hub | 2026-11-23 | accepted |
| [0040](0040-agent-process.md) | The agent as a process: identity in its Secret, one pod by its Lease, full snapshots every period | 2026-11-23 | accepted, refined by 0057 and 0059, amended by 0119 and 0120, amended for Talos 1.15 by 0259 |
| [0041](0041-disconnected-from-the-last-report.md) | A cluster is disconnected when its agent has not reported for five minutes | 2026-11-23 | accepted, refined by 0060 |
| [0042](0042-link-connection-health-check.md) | The agent checks its connection to the hub with HTTP/2 PINGs | 2026-11-23 | accepted |
| [0043](0043-unchecked-credential-is-503.md) | A credential the store could not check is answered 503, not 401 | 2026-11-24 | accepted |
| [0044](0044-sign-out-and-cross-site-bodies.md) | Sign-out ends the session in the store first and then at the provider; bodies are JSON only | 2026-11-24 | accepted |
| [0045](0045-who-am-i.md) | Who am I: one read of the caller's identity, grants and end | 2026-11-24 | accepted, refined by 0052 |
| [0046](0046-console-sign-in.md) | The console signs in through one card and shows who is signed in in its status line | 2026-11-24 | accepted, refined by 0053 |
| [0047](0047-agent-goodbye.md) | The agent says goodbye only when its own Deployment is going | 2026-11-24 | accepted |
| [0048](0048-open-response-enums.md) | Enum values in responses are open | 2026-11-24 | accepted |
| [0049](0049-postgresql-store.md) | The PostgreSQL store: pgx under database/sql, one write lock, a connection string from a file | 2026-11-22 | accepted |
| [0050](0050-why-no-groups.md) | Why a person has no groups | 2026-11-24 | accepted, refined by 0052 |
| [0051](0051-no-comparison-of-machines-of-a-role.md) | The comparison of machines of a role is removed | 2026-11-24 | accepted |
| [0052](0052-groups-the-hub-has-seen.md) | The groups the hub has seen, and a user's groups in the user read | 2026-11-24 | accepted |
| [0053](0053-minosctl-login.md) | minosctl login: a browser sign-in through the hub that ends in a hub token | 2026-11-24 | accepted |
| [0054](0054-no-self-lockout.md) | Nobody disables or deletes themselves; the bootstrap admin is the way back | 2026-11-25 | accepted |
| [0055](0055-groups-read-again.md) | A person's groups are read again through the provider's refresh token, held in memory | 2026-11-25 | accepted |
| [0056](0056-numbered-snapshots.md) | The agent numbers its snapshots for a hub that takes them; a snapshot read before a session is not sent in it | 2026-11-25 | accepted |
| [0057](0057-cluster-intent.md) | The owner's intent for a cluster, compared in the agent on a redacted copy | 2026-11-25 | accepted, refined by 0059 and 0075 |
| [0058](0058-intent-in-the-console.md) | The console shows a cluster's intent as a fifth tab of the cluster | 2026-11-25 | accepted |
| [0059](0059-intent-over-the-link.md) | The intent reaches the agent over its link, and the comparison comes back the same way | 2026-11-25 | accepted |
| [0060](0060-stale-and-last-known.md) | A quiet agent's cluster is stale after two minutes and disconnected after three; what it reported is shown as last known | 2026-11-25 | accepted |
| [0061](0061-one-time-attach-link.md) | Attach from the console: a one-time link the hub serves once | 2026-11-25 | accepted |
| [0062](0062-attach-token-by-value-and-a-directory-per-run.md) | Attach takes the join token by value, writes into a directory of its own per run, and reports in one line | 2026-11-25 | accepted |
| [0063](0063-system-components.md) | A cluster's system components: the control plane, etcd and the kubelet from Talos, kube-system's workloads as Tables without objects | 2026-11-26 | accepted |
| [0064](0064-agent-version-in-hello.md) | The agent says its version in its Hello; the cluster shows it with every snapshot of the session | 2026-11-26 | accepted |
| [0065](0065-ready-when-serving.md) | The hub is ready only once it serves, and its start cannot wait unseen | 2026-11-26 | accepted |
| [0066](0066-agent-apply-engine.md) | The agent's manage mode: an apply engine the owner switches on, built from the real configuration, one machine at a time in Talos's try mode | 2026-11-26 | accepted, refined by 0074 and 0079, amended by 0118 and 0125 |
| [0067](0067-apply-requests.md) | Apply requests: the owner asks through the API, the agent in the manage mode takes them over its link | 2026-11-26 | accepted, refined by 0074 and 0079 |
| [0068](0068-machine-named-by-node-ip.md) | A machine is named by its node IP; host names stay digests | 2026-11-26 | accepted, refined by 0074 |
| [0069](0069-panels-grow-and-close-outside.md) | Panels grow with the page and close on a click outside | 2026-11-27 | accepted |
| [0070](0070-management-slider.md) | The console shows a cluster's management as one slider that opens the owner's command | 2026-11-27 | accepted, amended by 0151, amended for Talos 1.15 by 0255 |
| [0071](0071-actor-names.md) | Who saved an intent or asked for an apply is named by the user's e-mail or display name | 2026-11-27 | accepted |
| [0072](0072-minosctl-talks-to-the-apis-itself.md) | minosctl talks to the Kubernetes and Talos APIs itself, and asks before it changes a cluster | 2026-11-27 | accepted |
| [0073](0073-a-users-access-and-where-it-comes-from.md) | A user's access and where it comes from; admin only on the fleet | 2026-11-27 | accepted |
| [0074](0074-apply-to-chosen-machines.md) | An apply request may be limited to chosen machines; the engine names machines by their node IP | 2026-11-27 | accepted |
| [0075](0075-intent-versions.md) | Every saved version of a cluster's intent is kept, the newest 100, read-only through the API | 2026-11-27 | accepted |
| [0076](0076-targeted-intent-layers.md) | The intent is a text for every machine and targeted layers for a role, node labels or one machine | 2026-11-27 | accepted, refined by 0078 |
| [0077](0077-intent-validation.md) | A text is validated per Talos line on request: Talos's own checks on generated configurations, the line's schema for what it no longer describes | 2026-11-27 | accepted |
| [0078](0078-agent-takes-layers.md) | The agent compares and applies each machine on the text and the layers that reach it | 2026-11-27 | accepted |
| [0079](0079-search-in-lists.md) | A list's search: words found as parts of the row, ignoring case, matched in the hub | 2026-11-29 | accepted |
| [0080](0080-apply-log-per-machine.md) | The apply log per machine: the agent's own steps, never Talos's text | 2026-11-29 | accepted |
| [0081](0081-cluster-history.md) | A cluster's history: versions, applies and observed changes in one read-only feed, in words, without old values | 2026-11-29 | accepted, amended by 0122 |
| [0082](0082-revert-of-an-apply.md) | The revert of an apply: the earlier version again, with field removals only the hub writes | 2026-11-29 | accepted |
| [0083](0083-bindings-by-labels.md) | Role bindings by labels; a cluster's labels change only by a fleet admin | 2026-11-29 | accepted |
| [0084](0084-cluster-settings.md) | A cluster's settings: the fields the manage mode may change, a value only where it is safe by type | 2026-11-29 | accepted |
| [0085](0085-rollout-speed.md) | Rollout speed: node metadata waits for the Node, workers go in batches after the first | 2026-11-29 | accepted |
| [0086](0086-apply-word.md) | The hub's word: a held call that tells the agent an apply request was made or canceled | 2026-11-29 | accepted |
| [0087](0087-intent-format-and-rewrite.md) | A text is formatted and rewritten for Talos 1.14 by the hub on its YAML node tree, checked against itself, and only proposed | 2026-11-30 | accepted |
| [0088](0088-console-admin-look.md) | The console takes an admin console's frame: a dark top bar with the scope, a left navigation, page headers | 2026-12-01 | accepted |
| [0089](0089-published-images-and-chart.md) | A release publishes the three images and the chart, each checked before it is pushed and pinned by digest | 2026-12-01 | accepted, refined by 0090 |
| [0090](0090-chart-installs-by-digest-only.md) | The chart installs images only by digest, and says what it installed | 2026-12-01 | accepted |
| [0091](0091-link-ca-read.md) | The link CA certificate is an API read | 2026-12-02 | accepted |
| [0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md) | The chart takes PostgreSQL by host and Secret; the link CA certificate is in the store | 2026-12-02 | accepted |
| [0093](0093-fleet-apply-requests.md) | The apply requests of the whole fleet | 2026-12-02 | accepted |
| [0095](0095-notifications.md) | Notifications: a closed list of events, stored by the hub, filtered by access at read, one read mark per caller | 2026-12-02 | accepted |
| [0094](0094-member-host-names-in-clear.md) | A machine's host name leaves the cluster in clear when it has the form of a DNS name | 2026-12-02 | accepted |
| [0096](0096-agent-update.md) | A manage agent changes its own image to the hub's manage image, only to a newer signed release, on a right the owner grants | 2026-12-03 | accepted, amended by 0120, amended for Talos 1.15 by 0263 |
| [0097](0097-audit-names-and-checks.md) | The audit log names its users and leaves out calls that change nothing | 2026-12-03 | accepted |
| [0098](0098-kernel-and-boot-time.md) | The agent reads a machine's kernel release and boot time from Talos | 2026-12-03 | accepted |
| [0099](0099-cri-fragment-keys.md) | A CRI configuration fragment is admitted by its keys, not as text | 2026-12-03 | accepted |
| [0100](0100-upgrade-requests.md) | Upgrade requests: the hub's side | 2026-12-03 | accepted, a kind added by 0111 |
| [0101](0101-owner-text.md) | The intent refuses only the cluster's own secrets; the owner's text is stored as written and read by operators | 2026-12-03 | accepted, amended by 0125 |
| [0102](0102-intent-import-proposal.md) | The intent's first version is proposed from what the hub already holds of the cluster | 2026-12-04 | accepted |
| [0103](0103-upgrade-targets.md) | Upgrade targets: the versions a request may name, with the hub's checks | 2026-12-04 | accepted, a kind added by 0111 |
| [0104](0104-upgrade-engine.md) | The agent's Talos upgrade engine: the factory's signature checked in the agent, its own machine last | 2026-12-04 | accepted, amended by 0118, 0121 |
| [0105](0105-upgrade-takeover.md) | Upgrade requests: a later session of the agent takes a run over | 2026-12-04 | accepted |
| [0106](0106-upgrade-drain.md) | The drain of an upgrade: our own eviction loop on client-go, and a ClusterRole of the manage mode | 2026-12-04 | accepted, amended by 0123 |
| [0107](0107-upgrade-wiring.md) | The agent runs upgrade requests: said only with its rights, a reboot only after its report was taken, fenced before the hub's takeover | 2026-12-04 | accepted, amended by 0120 |
| [0108](0108-upgrade-schematic.md) | The installer's schematic: the machine's own by default, the empty schematic for a stock amd64 machine, and an override of official extensions only that the owner acknowledges | 2026-12-04 | accepted |
| [0109](0109-upgrade-reports-revision-and-node-uid.md) | Upgrade reports carry a number, a whole request's refusal word and the UID of the Node the run cordoned; the fence's timer has a generation | 2026-12-06 | accepted |
| [0110](0110-agent-images-from-the-hubs-version.md) | The hub's agent images follow its version: its tag, the digest resolved and its signature checked by the hub | 2026-12-06 | accepted |
| [0111](0111-kubernetes-upgrade-requests.md) | Upgrade requests of kind kubernetes: the contract, the hub's rules and its targets; image fields only, the manifests left to talosctl | 2026-12-06 | accepted, amended by 0115 |
| [0112](0112-the-session-goes-with-the-lease.md) | The session goes with the Lease: a pod that gives up the agent's Lease hands its hub session over | 2026-12-06 | accepted, amended by 0119, amended for Talos 1.15 by 0259 |
| [0113](0113-kubernetes-upgrade-engine.md) | The agent's engine for Kubernetes upgrades: image fields tried and kept one by one, the skew held, a pending try confirmed by the same pod | 2026-12-06 | accepted, amended by 0115, 0116, 0117 and 0118 |
| [0114](0114-upgrade-step-mode.md) | Upgrade requests in steps: a pause after each step, held by the hub, never while a node is cordoned or a change is tried | 2026-12-06 | accepted, amended by 0121 |
| [0115](0115-kubernetes-manifests-sync.md) | A Kubernetes upgrade request ends with the sync of the bootstrap manifests, done by the manage agent as `talosctl upgrade-k8s` does it | 2026-12-07 | accepted, amended by 0242 |
| [0116](0116-kubernetes-image-signatures.md) | The agent checks the signatures of the Kubernetes images an upgrade sets, before any machine changes; an image it cannot check is refused | 2026-12-07 | accepted |
| [0117](0117-kubernetes-early-rollback.md) | A Kubernetes upgrade's try that clearly cannot run is taken back early where the agent can act, on a closed list of signals read from Talos | 2026-12-07 | accepted |
| [0118](0118-apiserver-gate-readyz.md) | The upgrade gates ask an API server for /readyz where it runs, the token sent only to an API server | 2026-12-07 | accepted |
| [0119](0119-talos-without-cluster-dns.md) | The agent reaches Talos through the API servers' addresses it learned, beside the name the credential gives | 2026-12-07 | accepted |
| [0120](0120-two-agent-pods.md) | The agent runs as two pods on one Lease, placed apart and on control planes first, with a rolling update and no disruption budget | 2026-12-07 | accepted, amended by 0121 and 0132, amended for Talos 1.15 by 0263 |
| [0121](0121-own-machine-handed-to-the-standby.md) | Before a step on its own machine the agent hands the upgrade request to its standby pod | 2026-12-07 | accepted, amended by 0232 |
| [0122](0122-upgrades-in-the-history.md) | An upgrade request is an entry of the history, and the image changes it made are its own | 2026-12-08 | accepted |
| [0123](0123-held-drain-pause-and-picked-pods.md) | A drain a disruption budget holds pauses the request on that machine; a person may pick pods to delete | 2026-12-09 | accepted, amended by 0124 |
| [0124](0124-holds-before-a-request.md) | Disruption budgets are reported before a request; one resume picks for every held machine; a held pause says since when | 2026-12-09 | accepted |
| [0125](0125-apply-every-patch-with-warnings.md) | The manage mode applies every patch Talos accepts; what is not proven live goes with named warnings the request acknowledges | 2026-12-09 | accepted |
| [0126](0126-every-api-server-first.md) | A Kubernetes upgrade moves every API server before any other component | 2026-12-10 | accepted |
| [0127](0127-attach-refuses-another-record.md) | `minosctl attach` refuses a cluster whose agent runs for another record | 2026-12-10 | accepted |
| [0128](0128-remove-a-node-label-or-taint.md) | A text removes a node label or taint with `$patch: delete` | 2026-12-10 | accepted |
| [0129](0129-the-join-token-is-checked-before-it-leaves.md) | The join token is checked before it leaves the owner's machine | 2026-12-10 | accepted |
| [0130](0130-attach-checks-the-agent-image-a-link-serves.md) | Attach by link checks the agent image the hub serves | 2026-12-10 | accepted |
| [0131](0131-manage-checks-the-agent-image.md) | `minosctl manage on\|off` checks the agent image it applies | 2026-12-11 | accepted |
| [0132](0132-a-retired-pod-serves-again.md) | A pod that gave the Lease up for the mode serves again when its Deployment manages again | 2026-12-11 | accepted |
| [0133](0133-pods-a-drain-cannot-move.md) | The upgrade checks name the pods a drain cannot move | 2026-12-11 | accepted |
| [0134](0134-one-manifest-takes-the-manage-mode-back.md) | One manifest takes the manage mode back | 2026-12-11 | accepted, amended for Talos 1.15 by 0255 |
| [0135](0135-a-held-drain-shows-what-it-waits-for.md) | A held drain shows what it waits for | 2026-12-12 | accepted |
| [0136](0136-a-mixed-control-plane-is-said.md) | A mixed control plane is said | 2026-12-12 | accepted |
| [0137](0137-the-join-token-dialog-gives-the-command.md) | The join token dialog gives the command | 2026-12-12 | accepted |
| [0138](0138-a-pod-without-an-identity-gives-the-lease-up.md) | A pod without an identity for the hub gives the Lease up | 2026-12-12 | accepted |
| [0139](0139-a-machine-joining-or-leaving-is-kept.md) | A machine joining or leaving a cluster is kept, and said for control planes | 2026-12-12 | accepted |
| [0140](0140-a-warning-is-of-the-paths-that-change.md) | A warning is of the paths that change | 2026-12-12 | accepted |
| [0141](0141-every-kubernetes-version-is-listed.md) | Every Kubernetes version of a cluster is listed | 2026-12-12 | accepted |
| [0142](0142-manage-on-writes-the-way-back.md) | manage on writes the way back | 2026-12-12 | accepted, amended for Talos 1.15 by 0255 |
| [0143](0143-apply-requests-are-taken-over.md) | Apply requests are taken over by the next session | 2026-12-12 | accepted |
| [0144](0144-a-workers-taint-is-refused-and-a-taint-read-back.md) | A worker's taint is refused; a taint is read back from the Node | 2026-12-13 | accepted |
| [0145](0145-a-conflict-the-clusters-machines-hold-is-an-error.md) | A conflict the cluster's machines hold is an error of the validation | 2026-12-13 | accepted |
| [0146](0146-the-hubs-advice-where-an-apply-is-decided.md) | The hub's advice where an apply is decided | 2026-12-13 | accepted |
| [0147](0147-commands-ask-for-what-is-secret.md) | The console's commands ask for what is secret and name the cluster's files | 2026-12-13 | accepted |
| [0148](0148-the-minos-icons.md) | The console draws its own icons, the Minos set | 2026-12-13 | accepted |
| [0153](0153-the-client-of-a-request-behind-a-proxy.md) | The client of a request behind a proxy | 2026-12-13 | accepted |
| [0154](0154-the-fleet-counts-each-cluster-against-its-intent.md) | The fleet counts each cluster against its intent | 2026-12-14 | accepted |
| [0155](0155-config-imports.md) | Config imports: the whole configuration, read on an operator's request | 2026-12-14 | accepted, refined by 0156, 0157 and 0158 |
| [0156](0156-the-whole-form-is-edited-and-rendered.md) | The whole form is edited | 2026-12-14 | accepted, refined by 0157 |
| [0157](0157-the-whole-form-is-compared.md) | The whole form is compared | 2026-12-15 | accepted |
| [0158](0158-the-whole-form-is-applied.md) | The whole form is applied | 2026-12-15 | accepted |
| [0159](0159-a-whole-form-apply-is-bound-to-what-was-shown.md) | A whole-form apply is bound to what was shown | 2026-12-15 | accepted |
| [0160](0160-a-whole-form-apply-is-previewed-from-an-import.md) | A whole-form apply is previewed from an import | 2026-12-15 | accepted |
| [0161](0161-a-whole-form-request-is-bound-to-the-read-it-was-shown.md) | A whole-form request is bound to the read it was shown | 2026-12-15 | accepted |
| [0162](0162-a-whole-form-version-covers-the-machines-it-was-imported-from.md) | A whole-form version covers the machines it was imported from | 2026-12-15 | accepted |
| [0163](0163-the-differences-of-an-import-carry-values-and-a-time.md) | The differences of an import carry values and a time | 2026-12-15 | accepted |
| [0164](0164-a-resolution-takes-the-clusters-values-into-the-part-that-set-them.md) | A resolution takes the cluster's values into the part that set them | 2026-12-15 | accepted, extended by 0222 |
| [0165](0165-the-console-compares-and-imports-a-machine.md) | The console compares with the cluster and imports a machine | 2026-12-15 | accepted |
| [0166](0166-a-request-names-the-previews-it-was-shown.md) | A request names the previews it was shown | 2026-12-15 | accepted |
| [0167](0167-the-configuration-page-shows-differences-first.md) | The Configuration page shows differences first | 2026-12-15 | accepted |
| [0168](0168-a-whole-form-result-keeps-the-machines-order.md) | A whole-form result keeps the machine's order | 2026-12-15 | accepted |
| [0169](0169-the-page-carries-a-style-nonce.md) | The page carries a style nonce of each response | 2026-12-15 | accepted |
| [0170](0170-the-yaml-editor-is-codemirror.md) | The YAML editor is CodeMirror 6 | 2026-12-15 | accepted |
| [0171](0171-read-views-colour-yaml-with-prism.md) | Read views colour YAML with Prism's tokenizer | 2026-12-15 | accepted |
| [0172](0172-talos-fields-complete-in-the-editor.md) | Talos fields complete in the editor, from a read of the hub's schemas | 2026-12-15 | accepted |
| [0173](0173-the-result-on-a-machine-is-its-yaml.md) | The result on a machine is its YAML, each field's line naming its part | 2026-12-15 | accepted |
| [0174](0174-the-hub-serves-the-minosctl-of-its-release.md) | The hub serves the minosctl of its own release | 2026-12-16 | accepted |
| [0175](0175-the-attach-line-checks-minosctl-against-the-release.md) | The attach line checks minosctl against sums of the release | 2026-12-16 | accepted |
| [0176](0176-an-attach-link-is-claimed-by-the-run-that-uses-it.md) | An attach link is claimed by the run that uses it | 2026-12-16 | accepted |
| [0177](0177-the-attach-wizard-asks-in-the-terminal.md) | The attach wizard asks in the terminal, and the mode is chosen there | 2026-12-16 | accepted |
| [0178](0178-a-delete-of-a-configuration-may-name-the-version-read.md) | A delete of a configuration may name the version its caller read | 2026-12-17 | accepted |
| [0179](0179-the-cluster-description-format.md) | A cluster description of our own, over Talos's documents | 2026-12-17 | accepted |
| [0180](0180-machines-listed-without-talos-discovery.md) | Machines listed without Talos discovery: control planes from the API servers and etcd, workers from the Nodes | 2026-12-17 | accepted, extended by 0199 |
| [0181](0181-an-apply-keeps-the-agents-sight.md) | An apply is kept only if the agent still lists every machine | 2026-12-17 | accepted |
| [0182](0182-an-agent-that-cannot-read-says-so.md) | An agent that cannot read its cluster says so | 2026-12-18 | accepted |
| [0183](0183-no-apply-while-the-agent-cannot-read.md) | No apply while the agent cannot read its cluster | 2026-12-18 | accepted |
| [0184](0184-the-cluster-description-checked-and-rendered-offline.md) | The cluster description, checked and rendered offline | 2026-12-18 | accepted, extended by 0186 and 0188 |
| [0185](0185-a-cluster-that-went-back-says-so.md) | A cluster that went back says so | 2026-12-18 | accepted |
| [0186](0186-describe-plan-refuses-an-older-version.md) | describe plan refuses an older version | 2026-12-18 | accepted |
| [0187](0187-a-layer-names-its-machine-by-keys-matched-in-the-agent.md) | A layer names its machine by keys, matched in the agent | 2026-12-18 | accepted |
| [0188](0188-the-hub-keeps-a-description-as-written.md) | The hub keeps a description as written | 2026-12-18 | accepted |
| [0189](0189-a-description-becomes-the-intent.md) | A description becomes the cluster's intent | 2026-12-18 | accepted, amended by 0205 and 0219 |
| [0190](0190-the-hub-exports-an-intent-as-description-files.md) | The hub exports an intent as description files | 2026-12-18 | accepted |
| [0191](0191-the-console-shows-the-description-and-the-plan-by-effect.md) | The console shows the description and the plan by effect | 2026-12-18 | accepted |
| [0192](0192-who-leads-the-configuration.md) | Who leads a cluster's configuration | 2026-12-18 | accepted, refined by 0193 and 0194 |
| [0193](0193-take-the-writers-version.md) | Taking the writer's version that differs | 2026-12-18 | accepted |
| [0194](0194-the-lead-in-the-console.md) | The lead in the console and in minosctl | 2026-12-18 | accepted |
| [0195](0195-attach-through-the-agents-address.md) | Attach through the agents' address | 2026-12-18 | accepted |
| [0196](0196-an-upgrade-from-the-description-waits.md) | An upgrade asked for by a description waits for a person | 2026-12-18 | accepted |
| [0197](0197-one-configuration-model.md) | One configuration model, rendered from Talos's base | 2026-12-19 | accepted, amended by 0200 |
| [0198](0198-the-import-sends-settings.md) | The import sends each machine's settings | 2026-12-19 | accepted |
| [0199](0199-control-planes-without-the-api-servers-addresses.md) | Control planes without the API servers' addresses | 2026-12-20 | accepted |
| [0200](0200-values-kept-on-the-machine.md) | Values the owner wrote where Talos redacts stay on the machine | 2026-12-20 | accepted |
| [0201](0201-settings-placed-once.md) | The import proposes settings, each placed once | 2026-12-20 | accepted |
| [0202](0202-the-agent-builds-the-settings-form.md) | The agent builds an intent of the settings form | 2026-12-20 | accepted, amended by 0207 and 0219 |
| [0203](0203-the-intent-fits-the-agents-read.md) | The intent fits what its agent reads | 2026-12-20 | accepted |
| [0204](0204-a-shared-short-host-name-reaches-none.md) | A short host name shared with another machine's full name reaches none | 2026-12-20 | accepted |
| [0205](0205-a-described-machine-is-held-to-its-role.md) | A described machine is held to the role the description gives it | 2026-12-20 | accepted |
| [0206](0206-whole-form-apply-log-paths.md) | The paths of a whole-form apply log | 2026-12-20 | accepted, extended by 0210 |
| [0207](0207-the-settings-form-end-to-end.md) | The settings form reaches agents through the API | 2026-12-20 | accepted, amended by 0208, 0209, 0211 and 0219, 0246 |
| [0208](0208-the-settings-that-reach-a-machine.md) | A rendering of the settings form shows the settings that reach a machine | 2026-12-21 | accepted, extended by 0209 |
| [0209](0209-the-agent-renders-each-machine-in-an-import.md) | The agent renders each machine in a config import | 2026-12-21 | accepted |
| [0210](0210-settings-form-apply-log-paths.md) | The paths of a settings-form apply log | 2026-12-21 | accepted |
| [0211](0211-the-configuration-page-has-three-views.md) | The configuration page has three views | 2026-12-21 | accepted |
| [0212](0212-the-machine-list-says-how-each-machine-stands.md) | The machine list says how each machine stands against the intent | 2026-12-21 | accepted |
| [0213](0213-the-import-proposes-settings-first.md) | The import proposes settings first | 2026-12-21 | accepted |
| [0214](0214-an-import-reads-against-a-chosen-version.md) | An import reads against a chosen Talos version | 2026-12-21 | accepted |
| [0215](0215-each-view-of-the-configuration-page-loads-on-demand.md) | Each view of the configuration page loads on demand | 2026-12-21 | accepted |
| [0216](0216-an-intent-of-an-old-form-is-converted-by-an-import.md) | An intent of an old form is converted by an import | 2026-12-21 | accepted, 0246 |
| [0217](0217-a-layer-by-keys-in-the-settings-form.md) | A layer by keys in the settings form | 2026-12-21 | accepted |
| [0218](0218-the-timing-gate-calibrates-its-processor-slowdown.md) | The timing gate calibrates its processor slowdown | 2026-12-21 | accepted |
| [0219](0219-a-description-of-base-generated-covers-its-described-machines.md) | A description of base generated covers its described machines | 2026-12-21 | accepted |
| [0220](0220-settings-apply-log-names-paths-back-to-talos-default.md) | A settings apply's log names the paths back to Talos's default | 2026-12-21 | accepted |
| [0221](0221-a-dependency-licence-is-a-text-someone-has-read.md) | A dependency's licence is a text someone has read | 2026-12-22 | accepted |
| [0222](0222-a-hand-change-is-asked-for-in-every-form.md) | A hand change is asked for in every form, whichever way its layer selects | 2026-12-22 | accepted |
| [0223](0223-an-apply-is-bound-to-the-values-its-machines-were-compared-with.md) | An apply is bound to the values its machines were compared with | 2026-12-22 | accepted |
| [0224](0224-a-gate-before-a-change-settles-and-is-named.md) | A gate before a change settles, and an upgrade names the one that failed | 2026-12-22 | accepted |
| [0225](0225-an-upgrade-asks-the-installers-check-first.md) | An upgrade of Talos makes the installer's check of the configuration first | 2026-12-22 | accepted |
| [0226](0226-held-pods-are-deleted-during-the-wait.md) | Held pods are deleted during the wait, on a person's pick | 2026-12-22 | accepted |
| [0227](0227-a-revert-of-settings-brings-them-back-whole.md) | A revert of settings brings the settings before back whole | 2026-12-22 | accepted |
| [0228](0228-a-machine-that-joined-is-added-to-the-settings.md) | A machine that joined later is added to the settings from its read | 2026-12-22 | accepted |
| [0229](0229-settings-written-by-hand-cover-no-machine.md) | Settings written by hand cover no machine until a read adds one | 2026-12-22 | accepted |
| [0230](0230-settings-of-a-cluster-made-long-ago.md) | Every ordinary machine gives settings, whatever made it | 2026-12-22 | accepted |
| [0231](0231-a-hand-change-around-a-save.md) | A hand change made around a save is told from the save's | 2026-12-22 | accepted |
| [0232](0232-a-run-waits-for-the-agents-rollout.md) | An upgrade waits for the agent's rollout before a step on the agent's own machine | 2026-12-22 | accepted |
| [0233](0233-a-machine-keeps-what-it-runs-before-a-try.md) | A machine keeps what it runs before its first try after a boot | 2026-12-23 | accepted |
| [0234](0234-a-takeover-says-what-was-tried.md) | A takeover says what was tried, and when it stops | 2026-12-23 | accepted |
| [0235](0235-why-a-machine-was-not-compared.md) | A machine that could not be compared says why | 2026-12-23 | accepted |
| [0239](0239-a-record-is-of-one-kubernetes-cluster.md) | A record is of one Kubernetes cluster | 2026-12-23 | accepted |
| [0236](0236-the-lease-outlasts-an-api-server-restart.md) | The agent's Lease outlasts a restart of the only API server | 2026-12-23 | accepted, amended for Talos 1.15 by 0259 |
| [0237](0237-a-generated-base-takes-the-settings-tags.md) | A description over a generated base takes the settings' tags, and renders as the hub does | 2026-12-23 | accepted |
| [0238](0238-an-old-description-is-converted-from-a-read-of-its-machines.md) | An old description is converted from a read of its machines | 2026-12-23 | accepted |
| [0240](0240-a-configuration-starts-in-settings.md) | A configuration starts in settings: an import, or a text with its Talos version | 2026-12-23 | accepted, 0246 |
| [0241](0241-the-lists-say-whose-agent-can-be-updated.md) | The lists of clusters say whose agent can be updated | 2026-12-23 | accepted |
| [0242](0242-the-sync-takes-manifests-of-any-kind.md) | The sync takes the owner's manifests of any kind and namespace | 2026-12-24 | accepted |
| [0243](0243-an-upgrade-is-checked-before-it-is-asked.md) | An upgrade is checked before it is asked for, and a finding is accepted by name | 2026-12-24 | accepted |
| [0244](0244-the-upgrade-screens-say-one-thing-each.md) | The upgrade screens say each thing once, in terms the reader knows | 2026-12-24 | accepted |
| [0246](0246-settings-are-the-only-form.md) | Settings are the only form | 2026-12-24 | accepted |
| [0247](0247-the-hub-checks-a-description-before-the-merge.md) | The hub checks a description before the merge | 2026-12-24 | accepted |
| [0248](0248-out-of-sync-is-said-where-people-look.md) | Out of sync is said where people look | 2026-12-24 | accepted |
| [0249](0249-the-console-speaks-in-usual-words.md) | The console speaks in short, usual words | 2026-12-24 | accepted |
| [0250](0250-one-minosctl-command-for-the-configuration.md) | One minosctl command for the configuration | 2026-12-24 | accepted |
| [0251](0251-every-choice-of-the-console-is-one-menu.md) | Every choice of the console is one menu | 2026-12-24 | accepted |
| [0252](0252-a-removal-counts-where-the-setting-is.md) | A removal counts where the setting is | 2026-12-25 | accepted |
| [0253](0253-the-talos-library-may-be-of-a-line-not-yet-supported.md) | The Talos library may be of a line not yet supported | 2026-12-29 | accepted |
| [0254](0254-on-talos-1-15-the-agent-is-a-container-talos-runs.md) | On Talos 1.15 the agent is a container that Talos runs on every control plane | 2026-12-29 | accepted, not built |
| [0255](0255-the-manage-mode-is-a-second-container.md) | The manage mode is a second container, taken back by removing its documents | 2026-12-29 | accepted, not built |
| [0256](0256-the-manage-mode-writes-only-where-every-control-plane-carries-it.md) | The manage mode writes only where every control plane carries it | 2026-12-29 | accepted, not built |
| [0257](0257-the-engine-never-sees-the-agents-own-documents.md) | The engine never sees the agent's own documents | 2026-12-29 | accepted, not built |
| [0258](0258-each-agent-has-its-own-identity-towards-the-hub.md) | Each agent has its own identity towards the hub | 2026-12-29 | accepted, not built |
| [0259](0259-one-writer-by-a-term-the-hub-grants.md) | One writer at a time, by a term the hub grants | 2026-12-29 | accepted, not built |
| [0260](0260-known-machines-are-remembered-in-the-cluster.md) | Known machines are remembered in the cluster, by every agent | 2026-12-29 | accepted, not built |
| [0261](0261-the-agent-signs-its-own-short-certificate-for-kubernetes.md) | The agent signs its own short certificate for Kubernetes, and mints a short key for the other machines | 2026-12-29 | accepted, not built |
| [0262](0262-attach-and-detach-write-the-agents-documents.md) | Attach and detach write the agent's documents one control plane at a time | 2026-12-29 | accepted, not built |
| [0263](0263-the-agents-update-on-talos-1-15.md) | The agent's update on Talos 1.15: one machine at a time, with a way back | 2026-12-29 | accepted, not built |
| [0150](0150-kernel-parameter-names-and-registry-hosts-in-clear.md) | Kernel parameter names and registry hosts leave the cluster in clear | 2026-12-13 | accepted |
| [0151](0151-the-slider-says-what-the-cluster-says.md) | The management slider says what the cluster says; a pause is resumed where it is said | 2026-12-13 | accepted |
