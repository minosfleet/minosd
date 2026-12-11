# 0134. One manifest takes the manage mode back

Date: 2026-12-11

## Context

The manage mode is the owner's grant, and the owner takes it back with
one `kubectl` command, also when minosd is gone. Its rights are six
objects (Role and RoleBinding in `minosd-system` and in `kube-system`,
ClusterRole and ClusterRoleBinding). Applying `agent.yaml` alone stops
the write code and leaves those rights bound to the agent's account, so
the way back by hand took four commands. `kubectl apply` cannot delete
an object, and its pruning is alpha.

## Decision

Attach writes `manage-off.yaml` beside `manage.yaml`. It holds the six
objects under their names and attach's mark, with `rules: []` and
`subjects: []`, first, then the agent's Deployment exactly as
`agent.yaml` writes it. In RBAC v1 `rules` and `subjects` are atomic
lists: an apply writes over the whole list. A role with no rule and a
binding with no subject grant nothing.

```sh
kubectl apply --server-side --field-manager=minosctl --force-conflicts -f manage-off.yaml
```

Attach reads such an object, with attach's mark, no rule and no
aggregation (a role), or no subject (a binding), as taken back. It goes
on over it instead of refusing for the manage mode. The same object
without the mark is still someone else's.

## Consequences

- The six objects stay, empty, until `minosctl manage off`, `manage on`
  or detach takes them. The inventory says so. `manage off` still
  deletes them.
- `--force-conflicts` makes the apply win over another field manager on
  the same fields: a way back must not fail on who wrote last.
- An attach by the console's link does not write the file yet.
- A Job, or the agent itself, deleting the objects was not taken: the
  observe mode holds no write right.
