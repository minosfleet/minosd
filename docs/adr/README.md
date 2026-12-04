# Architecture decision records

Short records of the decisions that shape minosd: context, decision,
consequences. Dates are when the decision was taken. A record says
"decided, not built yet" where nothing of it is implemented. A later record that amends or refines an earlier one is named in the
earlier one's final "Later" paragraph and in the status below.

| ADR | Decision | Date | Status |
|---|---|---|---|
| [0001](0001-clean-room.md) | A clean room towards Sidero Omni | 2026-11-20 | accepted |
| [0002](0002-agent-in-the-cluster.md) | Attach and detach freely; authority comes from an agent inside the cluster | 2026-11-20 | accepted, amended by 0012 and 0013, refined by 0015 and 0017 |
| [0003](0003-a-layer-over-the-clusters.md) | A layer over the clusters, not the store of their configuration | 2026-11-20 | accepted, refined by 0020 |
| [0004](0004-secrets-of-created-clusters.md) | Secrets of clusters created through minosd are not stored | 2026-11-20 | accepted |
| [0005](0005-api-first.md) | API first: TypeSpec, a committed OpenAPI 3.1 contract, generated Go | 2026-11-20 | accepted, refined by 0014 |
| [0006](0006-one-binary-hub.md) | A hub: one static binary with its own HTTP API and a small store | 2026-11-20 | accepted, refined by 0016 and 0020 |
| [0007](0007-license.md) | Apache License 2.0, open for good | 2026-11-20 | accepted |
| [0008](0008-web-interface.md) | The web interface: a client-only React single-page application with a measured budget | 2026-11-20 | accepted, confirmed again on 2026-11-21, refined by 0031 and 0034 |
| [0009](0009-first-release-observes.md) | The first release only observes | 2026-11-20 | accepted, refined by 0012, and by 0017 |
| [0010](0010-talos-versions-and-names.md) | Supported Talos versions, and names | 2026-11-20 | accepted, refined by 0013, and by 0016 and 0018 |
| [0011](0011-sidero-link.md) | SideroLink for fresh machines and created clusters | 2026-11-20 | accepted |
| [0012](0012-agent-holds-os-admin.md) | The agent holds os:admin inside the cluster; its certificate never leaves the pod | 2026-11-21 | accepted, amended by 0015 |
| [0013](0013-what-detach-leaves.md) | Detach leaves what Talos itself creates for its feature, and says so | 2026-11-21 | accepted |
| [0014](0014-contract-chain.md) | The contract chain: tools and gates | 2026-11-21 | accepted |
| [0015](0015-allow-list-and-digests.md) | What the agent sends is an allow-list; every other value leaves as a keyed digest | 2026-11-21 | accepted, refined by 0018 and 0057 |
| [0016](0016-roles-and-scaling-seams.md) | One binary with roles and scaling seams; Kubernetes practice in the chart | 2026-11-21 | accepted |
| [0017](0017-agent-link.md) | The agent link: typed calls out to the hub, a join token and a CSR | 2026-11-21 | accepted, refined by 0033 and 0035 |
| [0018](0018-allow-list-from-machinery-types.md) | The allow-list is generated from the Talos machinery's Go types | 2026-11-21 | accepted |
| [0019](0019-sign-in-and-permissions.md) | Sign-in and permissions: OIDC in the hub, a cookie session, roles, hub-issued tokens, audit | 2026-11-21 | accepted, refined by 0053, 0054 and 0055 |
| [0020](0020-storage.md) | Storage: SQLite without cgo, goose, sqlc, PostgreSQL later, marked tables | 2026-11-21 | accepted |
| [0021](0021-releases.md) | Releases: goreleaser, cosign, SBOM, attestations once public | 2026-11-21 | accepted, refined by 0028 |
| [0022](0022-permissions.md) | Permissions: one table, no access by default, tokens bound to their creator | 2026-11-22 | accepted, refined by 0052, 0053, 0054 and 0055 |
| [0023](0023-hub-process.md) | The hub process: configuration, listeners, sign-in paths, sessions | 2026-11-22 | accepted |
| [0024](0024-agent-reports-are-checked.md) | The hub checks a report of an agent before it stores any of it | 2026-11-22 | accepted |
| [0025](0025-agent-observation.md) | The agent's observation: three forms of a value, forms for clear values, one Secret the agent writes | 2026-11-22 | accepted, refines 0012, 0015 and 0018 |
| [0026](0026-attach-with-the-owners-tools.md) | Attach and detach run with the owner's own tools and files, and never read the join token; refines 0002, 0013 and 0017 | 2026-11-22 | accepted, refined by 0062 |
| [0028](0028-release-build.md) | The release build: from the commit only, a draft on a tag; refines 0021 | 2026-11-22 | accepted |
| [0029](0029-image-and-chart.md) | The image is built with ko; the chart runs one restricted pod | 2026-11-22 | accepted |
| [0030](0030-attach-records-what-the-feature-was.md) | Attach records what the Talos feature was, and detach puts back exactly that; refines 0013 and 0026 | 2026-11-22 | accepted |
| [0031](0031-interface-look-and-structure.md) | The interface's look and structure: a dense console in the "slate" style | 2026-11-22 | accepted; its look and frame superseded by 0088 |
| [0032](0032-dependency-updates.md) | Dependency updates: version updates follow rules, security updates are never held back | 2026-11-22 | accepted |
| [0033](0033-agent-link-protocol.md) | The agent link protocol: sessions fenced by epochs, streams with sequence numbers, snapshots that cannot go back; refines 0017 | 2026-11-22 | accepted |
| [0034](0034-interface-in-the-binary.md) | The web interface is embedded in the hub binary and served from the API's origin | 2026-11-22 | accepted |
| [0036](0036-detach-needs-the-owners-record.md) | Detach acts on the record in the cluster only where the owner's own copy agrees; refines 0030 | 2026-11-22 | accepted, refined by 0062 |
| [0035](0035-link-ca.md) | The hub's link CA: what it signs, for how long, and where its key lives; refines 0017 | 2026-11-22 | accepted |
| [0037](0037-link-ca-on-the-data-volume.md) | The hub creates its link CA at its first start; the chart keeps it on the data volume; refines 0035 | 2026-11-23 | accepted |
| [0038](0038-enrolment-and-sessions.md) | Enrolment on the link's own port; sessions as an epoch in the store and a timer in memory; refines 0017, 0033 and 0035 | 2026-11-23 | accepted |
| [0039](0039-snapshot-commits.md) | A snapshot is assembled in memory and published in one commit; what a chunk may carry is checked by the hub; refines 0020, 0024 and 0033 | 2026-11-23 | accepted |
| [0040](0040-agent-process.md) | The agent as a process: identity in its Secret, one pod by its Lease, full snapshots every period; refines 0017, 0026, 0033 and 0038 | 2026-11-23 | accepted, refined by 0057 and 0059 |
| [0041](0041-disconnected-from-the-last-report.md) | A cluster is disconnected when its agent has not reported for five minutes; refines 0038 and 0040 | 2026-11-23 | accepted, refined by 0060 |
| [0042](0042-link-connection-health-check.md) | The agent checks its connection to the hub with HTTP/2 PINGs; refines 0038 and 0040 | 2026-11-23 | accepted |
| [0043](0043-unchecked-credential-is-503.md) | A credential the store could not check is answered 503, not 401; refines 0022 | 2026-11-24 | accepted |
| [0044](0044-sign-out-and-cross-site-bodies.md) | Sign-out ends the session in the store first and then at the provider; bodies are JSON only; refines 0019 | 2026-11-24 | accepted |
| [0045](0045-who-am-i.md) | Who am I: one read of the caller's identity, grants and end; refines 0019 and 0022 | 2026-11-24 | accepted, refined by 0052 |
| [0046](0046-console-sign-in.md) | The console signs in through one card and shows who is signed in in its status line; refines 0044 and 0045 | 2026-11-24 | accepted, refined by 0053 |
| [0047](0047-agent-goodbye.md) | The agent says goodbye only when its own Deployment is going; refines 0036, 0038 and 0041 | 2026-11-24 | accepted |
| [0048](0048-open-response-enums.md) | Enum values in responses are open; an added value is not a break | 2026-11-24 | accepted |
| [0049](0049-postgresql-store.md) | The PostgreSQL store: pgx under database/sql, one write lock for all replicas, a connection string from a file; refines 0020 | 2026-11-22 | accepted |
| [0050](0050-why-no-groups.md) | Why a person has no groups: the state of the groups claim is recorded at sign-in and told by "who am I"; a distributed claim is never fetched | 2026-11-24 | accepted, refined by 0052 |
| [0051](0051-no-comparison-of-machines-of-a-role.md) | The comparison of machines of a role is removed; changes of 0009, 0012, 0022, 0024, 0031 and 0039 | 2026-11-24 | accepted |
| [0052](0052-groups-the-hub-has-seen.md) | The groups the hub has seen at sign-ins, and a user's groups in the user read, for admins of the fleet | 2026-11-24 | accepted |
| [0053](0053-minosctl-login.md) | minosctl login: a browser sign-in through the hub, a loopback link with PKCE, a token of the kind login; refines 0019, 0022 and 0046 | 2026-11-24 | accepted |
| [0054](0054-no-self-lockout.md) | Nobody disables or deletes their own user, nobody disables the bootstrap admin, and a start enables a disabled bootstrap admin; refines 0019 and 0022 | 2026-11-25 | accepted |
| [0055](0055-groups-read-again.md) | A person's groups are read again through the provider's refresh token, held in memory; refines 0019 and 0022 | 2026-11-25 | accepted |
| [0056](0056-numbered-snapshots.md) | The agent numbers its snapshots for a hub that takes them; a snapshot read before a session is not sent in it; refines 0033, 0039 and 0040 | 2026-11-25 | accepted |
| [0057](0057-cluster-intent.md) | The owner's intent for a cluster, compared in the agent on a redacted copy; only document, path and state leave the cluster; refines 0015 and 0040 | 2026-11-25 | accepted, refined by 0059 and 0075 |
| [0058](0058-intent-in-the-console.md) | The console shows a cluster's intent as a fifth tab of the cluster, with a block on the machine's page and an item in Needs attention; refines 0031 and 0057 | 2026-11-25 | accepted |
| [0059](0059-intent-over-the-link.md) | The intent reaches the agent over its link, and the comparison comes back the same way; refines 0033, 0040 and 0057 | 2026-11-25 | accepted |
| [0060](0060-stale-and-last-known.md) | A quiet agent's cluster is stale after two minutes and disconnected after three; what it reported is shown as last known; refines 0041 | 2026-11-25 | accepted |
| [0061](0061-one-time-attach-link.md) | Attach from the console: a one-time link the hub serves once, two commands (talosctl, then kubectl); builds on 0026 and 0038 | 2026-11-25 | accepted |
| [0062](0062-attach-token-by-value-and-a-directory-per-run.md) | Attach takes the join token by value, writes into a directory of its own per run, and reports in one line; refines 0026 and 0036 | 2026-11-25 | accepted |
| [0063](0063-system-components.md) | A cluster's system components: the control plane, etcd and the kubelet from Talos, kube-system's workloads as Tables without objects; refines 0025, 0033 and 0060 | 2026-11-26 | accepted |
| [0064](0064-agent-version-in-hello.md) | The agent says its version in its Hello; the cluster shows it with every snapshot of the session; refines 0033 and 0040 | 2026-11-26 | accepted |
| [0065](0065-ready-when-serving.md) | The hub is ready only once it serves, and its start cannot wait unseen; refines 0023 | 2026-11-26 | accepted |
| [0066](0066-agent-apply-engine.md) | The agent's manage mode: a separate image and Role the owner switches on, an engine that builds from the real configuration and applies one machine at a time in Talos's try mode; builds on 0040 and 0057 | 2026-11-26 | accepted, refined by 0074 and 0079 |
| [0067](0067-apply-requests.md) | Apply requests: a resource of the API, a per-cluster setting, the agent's mode said in its Hello, and two calls of the link that only an agent in the manage mode makes; builds on 0059 and 0066 | 2026-11-26 | accepted, refined by 0074 and 0079 |
| [0068](0068-machine-named-by-node-ip.md) | A machine is named by its node IP; host names stay digests; refines 0025 | 2026-11-26 | accepted, refined by 0074 |
| [0069](0069-panels-grow-and-close-outside.md) | Panels and dialogs grow with the page, which is the one scroll; a click outside closes them unless something would be lost | 2026-11-27 | accepted |
| [0070](0070-management-slider.md) | The console shows a cluster's management as one slider that opens the owner's minosctl command; refines 0058 and 0067 | 2026-11-27 | accepted |
| [0071](0071-actor-names.md) | Who saved an intent or asked for an apply is named by the user's e-mail or display name, read at the read; refines 0022, 0057 and 0067 | 2026-11-27 | accepted |
| [0072](0072-minosctl-talks-to-the-apis-itself.md) | minosctl talks to the Kubernetes and Talos APIs itself, prints its plan and asks before it changes a cluster; takes the one-time link and switches the mode; supersedes the transport of 0026 | 2026-11-27 | accepted |
| [0073](0073-a-users-access-and-where-it-comes-from.md) | A user's read says what they hold and from where (own bindings, groups, the bootstrap admin); admin is granted on the fleet only; refines 0022, 0052 and 0054 | 2026-11-27 | accepted |
| [0074](0074-apply-to-chosen-machines.md) | An apply request may be limited to chosen machines, given only to an agent that says it takes one; the engine names machines by their node IP; refines 0066, 0067 and 0068 | 2026-11-27 | accepted |
| [0075](0075-intent-versions.md) | Every saved version of a cluster's intent is kept, the newest 100, read-only through the API; refines 0057 | 2026-11-27 | accepted |
| [0076](0076-targeted-intent-layers.md) | The intent is a text for every machine and targeted layers for a role, node labels or one machine; narrower wins; every write gives the intent its next version; refines 0057 and 0075 | 2026-11-27 | accepted, refined by 0078 |
| [0077](0077-intent-validation.md) | A text is validated per Talos line on request: Talos's own checks on generated configurations, the line's schema for what it no longer describes; advice, nothing kept; refines 0057 and 0076 | 2026-11-27 | accepted |
| [0078](0078-agent-takes-layers.md) | The agent compares and applies each machine on the text and the layers that reach it; it says it takes layers, and an older agent is given none; labels are read before; refines 0066, 0074 and 0076 | 2026-11-27 | accepted |
| [0079](0079-search-in-lists.md) | A list's search: `q`, words found as parts of what the row shows, ignoring case, matched in the hub before paging; the console sends bare words as `q`; builds on 0005 and 0008 | 2026-11-29 | accepted |
| [0080](0080-apply-log-per-machine.md) | The apply log per machine: the agent's own steps from closed lists, with times, gates and the intent's paths, never a value or Talos's text; the hub holds every word and path; refines 0066 and 0067 | 2026-11-29 | accepted |
| [0081](0081-cluster-history.md) | A cluster's history: kept versions, apply requests and observed changes in one read-only feed, named in words from the line's schema, the new value only where the intent sets it, no old values; builds on 0067, 0075 and 0077 | 2026-11-29 | accepted |
| [0082](0082-revert-of-an-apply.md) | The revert of an apply: the version before it again, with field removals only the hub writes, decided per path from the machines' reports kept when the apply was asked for; an unknown earlier value is the owner's choice; older agents get no removals; builds on 0067, 0075 and 0078 | 2026-11-29 | accepted |
| [0083](0083-bindings-by-labels.md) | Role bindings by labels, decided at each request; a cluster's labels change only by an admin of the fleet, with the bindings it moved in the audit log; who reaches a cluster as a read for its viewers; builds on 0073 | 2026-11-29 | accepted |
| [0084](0084-cluster-settings.md) | A cluster's settings: the fields the manage mode may change, reported in the snapshot with their kind, a value only where it is safe by type, free text as a keyed digest; the hub keeps a cache and serves them; the console edits them through the intent; refines 0015 and 0066 | 2026-11-29 | accepted |
| [0085](0085-rollout-speed.md) | Rollout speed: a change of node labels and annotations only waits for the Node, not the settling time; workers in batches after the first, control planes alone, a failure stops later batches; refines 0066, 0067 and 0080 | 2026-11-29 | accepted |
| [0086](0086-apply-word.md) | The hub's word: a held call (ApplyWait) that tells a manage agent an apply request of its cluster was made or canceled, carrying nothing; the agent then polls or reports at once; the poll stays; builds on 0067 | 2026-11-29 | accepted |
| [0087](0087-intent-format-and-rewrite.md) | A text is laid out, put in Talos's order or rewritten for Talos 1.14 by the hub on its YAML node tree, checked against itself, and only proposed; a rewrite needs one line from 1.14.0 and machines without the old fields; builds on 0077 and 0084 | 2026-11-30 | accepted |
| [0088](0088-console-admin-look.md) | The console takes the look and frame of an admin console: a dark top bar with the scope and who is signed in, a left navigation that becomes a cluster's tree in place of its tabs, a page header on every page, shared parts; supersedes the look and frame of 0031 | 2026-12-01 | accepted |
| [0089](0089-published-images-and-chart.md) | A release publishes the three images and the chart, each checked before it is pushed and pinned by digest | 2026-12-01 | accepted, refined by 0090 |
| [0090](0090-chart-installs-by-digest-only.md) | The chart installs images only by digest (one escape for local development), and its notes say what it installed and what real use still needs | 2026-12-01 | accepted |
| [0091](0091-link-ca-read.md) | The link CA certificate and its fingerprint are an API read for anyone with a grant, built from the parsed certificate alone; `minosctl link-ca` saves it; builds on 0037 and 0061 | 2026-12-02 | accepted |
| [0092](0092-chart-postgresql-and-the-link-ca-in-the-store.md) | The chart takes an external PostgreSQL by host and an existing Secret, the password and user as files of their own; roles apart and more replicas of api and worker; the link CA certificate is recorded in the store for processes without the link; builds on 0049, 0037 and 0091 | 2026-12-02 | accepted |
| [0093](0093-fleet-apply-requests.md) | The apply requests of the whole fleet are one read-only list, filtered by the rule of the list of clusters and by the state shown; the console's top bar shows the running ones from it; builds on 0022, 0067 and 0083 | 2026-12-02 | accepted |
| [0095](0095-notifications.md) | Notifications of the bell: a closed list of events stored by the hub with a key from stored data, so several processes write one row; the newest 100 of each cluster and 1,000 in all; shown by the rule of the list of clusters at each read; one read mark per person or token that only moves forward; builds on 0041, 0067 and 0022 | 2026-12-02 | accepted |
| [0094](0094-member-host-names-in-clear.md) | A member's and an etcd member's host name leave the cluster in clear when they have the strict form of a DNS name, a digest otherwise; the console names machines by them; changes 0015 and 0025 for two paths | 2026-12-02 | accepted |
| [0096](0096-agent-update.md) | The agent of a manage cluster changes the image of its own container to the hub's manage image, on one rule of the manage mode's Role; a request resource with states; the owner rolls back with minosctl; builds on 0067 | 2026-12-03 | accepted |
| [0097](0097-audit-names-and-checks.md) | The audit log names its users and leaves out calls that change nothing (a text's check, format, a revert's dry run); amends 0022 | 2026-12-03 | accepted |
| [0098](0098-kernel-and-boot-time.md) | The agent reads a machine's kernel release from /proc/sys/kernel/osrelease and its boot time from SystemStat, sent to a hub that takes them; builds on 0025 and 0063 | 2026-12-03 | accepted |
| [0099](0099-cri-fragment-keys.md) | A CRI configuration fragment is admitted by its keys (a reviewed list, typed), never as free text; the manage mode applies it on Talos 1.14 (Later line) | 2026-12-03 | accepted |
| [0100](0100-upgrade-requests.md) | Upgrade requests, the hub's side: a resource beside apply requests and agent updates, one of them open per cluster, cancel and resume; no agent of this release runs them, so the hub refuses them (agentCannotUpgrade); builds on 0067 and 0096 | 2026-12-03 | accepted |
| [0101](0101-owner-text.md) | The intent refuses only the cluster's own secrets (fields Talos redacts, registry credential documents, private keys); the owner's free-form text is stored as written and read by operators and admins only; supersedes the refusal classes of 0057; the key list of 0099 gates what the manage mode applies | 2026-12-03 | accepted |
| [0102](0102-intent-import-proposal.md) | The intent's first version is proposed from the agent's last report of the settings: equal on every machine to the text, on a role to its layer, the rest to each machine's layer, at most 100 layers; settings held only as digests and the kubelet's image left out; a read that stores nothing, for operators; builds on 0084, 0057 and 0101 | 2026-12-04 | accepted |
| [0103](0103-upgrade-targets.md) | Upgrade targets: the Talos versions an upgrade request may name for a cluster, from the image factory's list (or an operator's file), with the hub's checks of the path, Kubernetes, etcd, the agent and what is open, from the Talos machinery's tables and the cluster's view; what only the agent checks is said; builds on 0100 | 2026-12-04 | accepted |
| [0104](0104-upgrade-engine.md) | The agent's Talos upgrade engine, not yet wired: path, Kubernetes and the installer decided before any machine changes; the installer named from the machine's schematic and its image factory signature checked in the agent offline; control planes, a first worker, batches, the agent's own machine last; takeover from the last report; builds on 0100 and 0096 | 2026-12-04 | accepted |
| [0105](0105-upgrade-takeover.md) | Upgrade requests: a later session of the agent takes a run over with the last step of each machine; a run the hub ended holds the cluster for its drain and ten minutes; a request of every machine is frozen to the view when first given; a machine's reason is the agent's word; builds on 0100 | 2026-12-04 | accepted |
| [0105](0105-upgrade-drain.md) | The drain of an upgrade: our own eviction loop on client-go (kubectl's helper weighed and measured), cordon by `spec.unschedulable` with its resourceVersion, the pods of the first listing by UID, the agent's own pod from the Downward API left, who cordoned said in the report; the manage mode's ClusterRole (nodes list, patch; pods list; pods/eviction create), applied by `minosctl manage on`, removed by `manage off` and detach; builds on 0104 and 0096 | 2026-12-04 | accepted |
