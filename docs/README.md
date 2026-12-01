# minosd documentation

minosd is an open hub for Kubernetes clusters on Talos Linux nodes. It
attaches existing clusters and shows them in one place, compares them with
the owner's intent, and applies that intent where the owner switched the
manage mode on in the cluster (experimental). Attach adds to a cluster only what [the attach inventory](attach.md)
lists, and detach removes it, apart from what Talos itself creates for its
feature, which the inventory names. It is built for Talos Linux and is not
affiliated with Sidero Labs.

This version is an alpha. Every page says what is built and what is
only decided.

## For the person who runs the clusters

| Page | What it answers |
|---|---|
| [How minosd works](concepts.md) | What the hub is to a cluster; what leaves a cluster and what never does; detach; what the hub keeps |
| [Installing the hub](install.md) | The binary, the container, the Helm chart, sign-in, the first admin, the store and its backup |
| [Attach and detach](attach.md) | Everything attach adds to a cluster, for each Talos line, and what detach removes and leaves |
| [Questions an operator asks](faq.md) | The hub is down, the hub lost its state, the hub came back, the agent restarted, two agents, an unstable network |
| [Limits](limits.md) | Every stated limit, in one place |

## Reference

| Page | What it holds |
|---|---|
| [The hub](hub.md) | Every setting, sign-in, roles and tokens, logs and metrics, the store, intents, apply requests and the revert, the checks of an agent's report |
| [The agent](agent.md) | The agent's command: its arguments, what it may do, the manage mode, what it does on each answer of the hub, what it writes |
| [What the agent observes](design/agent-observe.md) | What the agent reads, the allow-list and digests, the digest key, and the tests that hold them |
| [The end-to-end stand test in CI](design/stand-ci.md) | `make stand-ci`: a Talos cluster in Docker made for the run, the end-to-end test on it, and the cluster destroyed afterwards |
| [The link's certificates](design/link-certificates.md) | The hub's CA for the agent link: what it signs, where its key lives, what a backup holds, what follows when the key is lost |
| [The API contract](../api/README.md) | The OpenAPI document and its gates |
| [The web interface](../web/README.md) | The interface and its checks |
| [Releases](release.md) | How a release is built, what it holds, and how to check it |
| [Decision records](adr/README.md) | Why minosd is built the way it is |
| [Dependencies](dependencies.md) | Every dependency, with its licence and health |
