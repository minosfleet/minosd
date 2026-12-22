# 0230. Every ordinary machine gives settings, whatever made it

Date: 2026-12-22

## Context

An import gives a machine's settings or a reason why not
([0198](0198-the-import-sends-settings.md)). Counted over configurations
made with the contracts of Talos 1.0 to 1.14, each with thirty patches owners
commonly give, 279 of 838 machines gave none. Three causes were ours:

- a worker made before Talos 1.8 holds no cluster name, and the base was not
  made without one, so no worker of an older cluster gave settings;
- a setting of etcd on a worker (one patch for all machines) makes Talos
  write `cluster.etcd.ca: null` there, which was taken for a change of the
  cluster's identity;
- an authority the owner accepts besides the cluster's (`acceptedCAs`), as an
  owner's own tools or a CA rotation leave it, was refused as identity.

## Decision

- The base is made with the name the control plane holds where a machine
  holds none.
- The cluster's name and the accepted authorities are taken from the machine
  when its configuration is rendered, like the images upgrades own. Not the
  ones of 1.14's Kubernetes CA documents: in `KubeAPIServerCAConfig` a
  worker's are the cluster's own CA, and a worker that trusts another is
  still refused. Settings
  still never name them, and an apply still never changes them.
- A null at a field of the identity is left out of the settings.
- A contract asked for by name that would put the cluster's secrets in the
  settings is refused as that, not as a fault of each machine.
- Every reason left has words in the console that say what the owner can do.
  A test holds the link's list of reasons to those words.

## Consequences

- Of the same configurations, those without settings are now the ones that
  hold a private key in a text (refused on purpose), and rare shapes of
  1.14: an aescbc key, an authority added to the API server's, and the
  endpoint written in the old form and the new.
- A change of the accepted authorities by hand is not named as a difference.
- An earlier agent goes on giving the reason: the agent is updated first.
