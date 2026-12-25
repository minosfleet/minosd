# Questions an operator asks

minosd observes by default; the manage mode is experimental. See
[limits](limits.md).

## The hub is down for a day. What happens to my clusters?

Nothing changes in them. No cluster needs the hub: `talosctl`, `kubectl`
and `minosctl detach` work with your own files. The cluster keeps
renewing the agent's Talos certificate itself.

You lose the hub's view, API, console and audit log for that day, and the
steps of changes made during it. When the hub is back, the agent reports
the cluster as it is then.

The agent's certificate for the hub lives seven days. If it ran out while
the hub was away, attach the cluster again with a new join token.

## The hub lost its state. What now?

The clusters lose nothing: no cluster secret and nothing a cluster needs
was in the hub.

Gone with the database: users, role bindings, tokens, join tokens, the
record of attached clusters, configurations, the audit log and the history of
changes. The current view of each cluster comes back once it is attached
to the new hub.

If you restore the database without the hub's link CA files, the hub
does not start and says which CA it expects.

To recover:

1. Start the hub with an empty store and set up the first admin again
   ([install](install.md)).
2. For each cluster, create it and a join token in the new hub, run
   `minosctl detach` on the cluster (it needs no hub), save the CA with
   `minosctl link-ca`, and run `minosctl attach --apply` with the new
   cluster id and join token ([attach](attach.md)).

A copy of the database avoids most of this ([install](install.md)).

## The hub came back. What happens?

With its store intact, the hub knows its users, clusters and tokens. The
agent reports again by itself with a whole snapshot. A change that came
and went during the outage is missing from the history.

If the hub ran for a while on another store, or an empty one, with the
same link CA, the agents that asked it then have stopped: it did not know
them. Once it has its own store again, restart their pods in each cluster.
They keep their identity, unless that store is an older copy that never
saw them attach:

```sh
kubectl -n minosd-system rollout restart deployment/minosd-agent
```

With an old backup, everything made after it is missing. The project has
not tested a restore.

## The agent restarted. Do I need to do anything?

No. The agent keeps its key and certificate for the hub in the Secret
`minosd-system/minosd-agent-link` and spends no join token again. 
A pod that ends in order hands its session over, and the next one reports
within seconds. After a pod or machine stops dead, the first report can
take about two minutes; the agent says so in its log.

## Two agents of one cluster. Is that a problem?

- **Two pods of the one agent**: by design. One works; the other waits.
- **A copy of the agent's key and certificate for the hub** (a volume
  backup, a cloned node) stands for the agent until the certificate runs
  out. Delete the cluster in the hub to cut it off.
- **The cluster attached a second time** to the same record with a new
  join token: the new agent replaces the first, which stops reporting.
  `minosctl attach` refuses a cluster whose agent runs for another
  record, of this hub or another.

Run one agent per cluster.

## The network between the cluster and the hub is unstable.

- The cluster does not care: nothing in it depends on the link.
- The agent dials out over HTTPS; the hub never dials the cluster. It
  retries with a pause that grows to five minutes, and logs each try:
  since when it fails, how many tries, when the next comes.
- A proxy that ends TLS breaks the link: the agent trusts only the hub's
  own CA and proves itself with a client certificate.
- After an outage longer than seven days, attach the cluster again with a
  new join token and restart the agent's pod.

## Can a machine without a browser use the API or `minosctl`?

Yes, with a token. A person signs in once in a browser, on any computer,
and makes one under **Access**, for at most their own rights. Give
`minosctl` the token's file, mode 0600, with `--token-file FILE
--hub-url https://HOST`. Only a signed-in person makes tokens.

## Can the hub change my cluster?

In the observe mode, the default, no. The agent's image has no code that
changes a machine.

In the manage mode, yes, because you allowed it. Only you switch it on, in
the cluster. An operator in the hub can then apply the cluster's configuration,
one machine at a time with health gates, and run Talos and Kubernetes
upgrades, which drain and reboot machines. Whoever controls the hub can do
the same. The agent takes only images this project's release signed, and
Kubernetes images signed upstream. `minosctl manage off` or detach takes
it back, also when the hub is gone.

## Does the hub hold my cluster's secrets?

No. Secrets that Talos defines are withheld in the cluster; other values
leave as keyed digests unless they are on a reviewed allow-list. A config
import sends the rest of the machines' configuration in clear: kept an
hour, and as the configuration once saved. You may forbid imports. The hub refuses a report that holds key
material. See [limits](limits.md).

## Someone copied the agent's Talos certificate.

Treat it as a compromise of the cluster. The certificate is an admin
credential for up to six hours, from anywhere that reaches the nodes, also
after detach, and Talos cannot revoke it. In that time it can read the
cluster's CA keys and mint a Kubernetes admin kubeconfig valid for a year.
Rotate the Talos and Kubernetes CAs (`talosctl rotate-ca`); detaching does
not end it.

Whoever can read Secrets in `minosd-system` can copy it.

## How do I leave minosd?

Run `minosctl detach` on the cluster, `--dry-run` first. It removes what
attach added, using your kubeconfig and talosconfig, also when the hub no
longer exists. Give it every `attach-record.yaml` that attach wrote, with
`--record-file`, so it can put the Talos configuration back. Without them
it leaves the configuration, prints the patch to apply by hand and exits
with 1. Detach by hand is on [attach](attach.md).

What stays is what Talos creates for its own feature, listed in
[the attach inventory](attach.md). Do not delete its
CustomResourceDefinition by hand.
