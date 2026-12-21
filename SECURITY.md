# Security

## Reporting a vulnerability

Use GitHub's private vulnerability reporting for this repository
([Security → Report a vulnerability](https://github.com/minosfleet/minosd/security/advisories/new)).
Do not open a public issue for something exploitable. You get an answer
within a week; a fix or a workaround follows as the next release, with the
advisory published once it is out. There is no bounty, and no embargo
coordination beyond GitHub's advisory workflow.

A vulnerability of Talos Linux, Kubernetes or an identity provider goes to
that project. If minosd makes it worse or relies on it, report it here as
well.

## Supported versions

| Version | Fixes |
|---|---|
| the latest release | yes |
| anything older | no |

minosd is in alpha. A fix comes as the next pre-release; earlier
pre-releases get none. Upgrade to the latest release to get a fix.

## What is in scope

- The hub (`cmd/minosd`), the command-line client (`cmd/minosctl`), the
  agent in both its builds (`cmd/minosd-agent`: the observe image, and the
  manage image built with the tag `manage`), the code under `internal/`,
  the web interface (`web/`), the API contract (`api/`) and the Helm chart
  (`deploy/helm/minosd`).
- What a release publishes, as [docs/release.md](docs/release.md) lists it.

## What the design relies on

A way around any item below is a vulnerability. Each is stated in the
page it links to, with the tests that hold it.

- **The hub stores no secret of a cluster.** The agent reads the machine
  configuration inside the cluster and, before anything leaves, removes
  every value that Talos's own redaction treats as a secret. Every other
  value leaves in clear only when it is on a reviewed allow-list and has
  the form the list names; anything else leaves as a keyed digest whose
  key never leaves the cluster. A config import an operator asks for is
  the exception: it sends the configuration in clear after that redaction,
  unless the agent runs with `--config-import=forbidden`
  ([how minosd works](README.md#how-it-works),
  [what the agent observes](docs/design/agent-observe.md)).
- **The hub refuses key material it is given.** It refuses an agent's
  report whole when it holds a value in clear at a path named like a
  secret, or anything shaped like key material
  ([ADR-0024](docs/adr/0024-agent-reports-are-checked.md)). It refuses an
  intent whose text holds key material, comments included, sets a field
  Talos redacts, or names a registry credential in a CRI fragment
  ([the API contract](api/README.md)).
- **The agent's Talos certificate never leaves the cluster.** It is issued
  by the cluster itself through Talos's "Talos API access from Kubernetes"
  and stays in the agent's pod and its Secret in `minosd-system`; the link
  to the hub has no field for it. Neither does the agent send its own link
  key, the digest key, or a machine configuration as the machine holds it
  ([the agent](docs/manage.md),
  [how minosd works](README.md#how-it-works)).
- **The agent dials out; the hub never connects to a cluster.** The hub
  does not speak the Talos API and holds no `talosconfig` or `kubeconfig`
  of a cluster. The agent trusts only the hub's own CA given at attach
  ([how minosd works](README.md#how-it-works),
  [the hub](docs/hub.md#the-agent-link)).
- **The observe image cannot change a machine.** It is built without the
  apply engine, refuses `--mode=manage`, and its Kubernetes account may
  create nothing. Tests hold its reading package to reads, the rest of the
  binary to no Talos client at all, and the built binary to no symbol of
  the engine ([the agent](docs/manage.md)).
- **Only the owner switches the manage mode on, in the cluster.** The mode
  is the image and the argument of the agent's Deployment, which the owner
  sets with `minosctl manage on` or by applying `manage.yaml` with their
  own credentials. The agent takes no mode from the hub, and the hub has
  no right in the cluster to set one. An apply runs only when the agent is
  in the manage mode and the cluster's setting `apply` is `onRequest`
  ([the agent's manage mode](docs/manage.md),
  [apply requests](docs/manage.md)).
- **An apply sends nothing of a configuration out.** The
  agent builds each configuration from the one the machine holds, applies
  it inside the cluster, and refuses a change that adds, removes or
  changes a value Talos counts as a secret, or a path the manage mode
  does not apply (the cluster's keys, identity, access and network). Its reports, Events and logs carry addresses, paths, states
  and reasons from closed lists, never a value and never Talos's own
  messages ([the agent's manage mode](docs/manage.md)).
- **Sign-in and permissions.** People sign in with OpenID Connect; a
  person the hub does not know can do nothing until a role binding names
  them or a group they are in. Reading needs `viewer`, changing a
  cluster's intent or asking for an apply needs `operator` on that
  cluster, and managing access needs `admin` on the whole fleet. A token
  never grants more than its creator holds at the moment of use. Tokens,
  join tokens, attach links and sessions are stored as hashes only
  ([roles and tokens](docs/hub.md#roles-and-tokens),
  [how minosd works](docs/hub.md)).
- **The hub's settings hold no secret values.** Every secret it needs (the
  identity provider's client secret, the TLS key, a database connection
  string) is a file, and the setting is its path
  ([the hub](docs/hub.md#settings)).
- **A join token and an attach link are spent when used.** An enrolment
  revokes the cluster's other unused join tokens; an attach link is served
  once ([limits](docs/limits.md#attach-and-detach),
  [attach links](docs/hub.md#attach-links)).

## Deliberate limits

These are stated, not hidden, and are not vulnerabilities in themselves;
[docs/limits.md](docs/limits.md) has each with its reason:

- In the manage mode, whoever controls the hub can change the cluster's
  configuration, whatever Talos accepts but its secrets and identity
  (the code machines run included), upgrade Kubernetes, and upgrade
  Talos, which drains and reboots machines. That is what the
  owner grants by switching the mode on; switching it off takes it back.
- A leaked copy of the agent's Talos certificate is a compromise of the
  cluster: it is `os:admin` for up to six hours, Talos cannot revoke it,
  and within those hours it can make credentials that last much longer
  (a year-long Kubernetes admin certificate among them). Whoever can read
  Secrets in `minosd-system` can take that copy.
- Free text in an intent (an argument, a label) is not proven free of
  secrets; keep secrets out of an intent and set them with `talosctl`.
- What leaves a cluster in clear is the owner's text where it has an
  allowed form: a secret written into an image tag or a document's name
  leaves with it.
- With an attach link, the hub writes the manifest that the owner's
  `kubectl` applies; `minosctl attach` renders it on the owner's machine
  instead.
- The hub's ops listener (`/metrics`) has no authentication.
- Every address in a range that `trusted-proxies` lists may name any
  client in `X-Forwarded-For`.

## What the project does itself

- Go modules come from `go.sum`, Node packages from committed lock files
  with integrity hashes, and downloaded tools are checked against a pinned
  checksum. Every dependency is recorded with its licence and health
  before it is added ([dependencies](docs/dependencies.md)).
- `make check`, which CI runs on every pull request, includes
  `govulncheck`, which fails when the code calls a function with a known
  vulnerability.
