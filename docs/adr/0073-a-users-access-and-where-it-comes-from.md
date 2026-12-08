# 0073. A user's access and where it comes from; admin only on the fleet

Date: 2026-11-27

## Context

The console told one person's rights three ways: for a bootstrap admin with
no binding the status line said "admin on all clusters", the user page "No
access", and the Access tab counted 0 fleet admins. The user read carried
no grants and the API did not name the bootstrap admin, so the console
worked access out itself and could differ from the hub's rule. The API also
accepted `admin` scoped to chosen clusters, which gave nothing beyond
`operator` there: every admin operation needs the whole fleet.

## Decision

- The user read carries `access`: what the user holds now, each part with
  its `source` (`user`, `group`, `bootstrap`) and its binding, computed by
  the function that decides the user's requests; covered grants are listed
  too. It also carries `bootstrapAdmin`. Fleet admins only.
- A role binding grants `admin` only on the fleet; creating one on chosen
  clusters is refused with 422.
- A stored admin-on-clusters binding grants nothing from now on, is read
  with `notInEffect: adminOnClusters`, and is logged once per process.
- The console's user page shows access as a table (role, where, from
  where), and the Access tab counts the bootstrap admin once.

## Options weighed

- Correcting the caption instead would keep a binding that promises what it
  does not give.
- Keeping such bindings working as operator would silently reinterpret a
  stored grant.
- Computing access in the console would be two copies of the rule.

## Consequences

- A person whose only binding was admin on chosen clusters loses it on
  upgrade; replacing it with `operator` keeps what it gave.
- A bootstrap admin who never signed in has no user and is not counted.
