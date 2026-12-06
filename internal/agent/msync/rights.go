package msync

import (
	authorizationv1 "k8s.io/api/authorization/v1"
)

// writeVerbs are what the server-side apply, its inventory and its prune
// do to an object of Kinds: read it, create it, patch it (the apply and its
// dry run), update it (the inventory) and delete it (the prune).
var writeVerbs = []string{"get", "list", "create", "patch", "update", "delete"}

// Rights are the rights the sync and its checks use, as the manage mode's
// ClusterRole grants them (internal/attach/templates, manage.yaml.tmpl); a
// test holds the two equal. Taken together they are close to
// cluster-admin: escalate and bind on ClusterRoles let the agent's
// account grant any right, as applying Talos's RBAC needs.
var Rights = func() []authorizationv1.ResourceAttributes {
	var out []authorizationv1.ResourceAttributes
	add := func(group, resource string, verbs ...string) {
		for _, v := range verbs {
			out = append(out, authorizationv1.ResourceAttributes{Group: group, Resource: resource, Verb: v})
		}
	}
	for _, r := range []string{"configmaps", "secrets", "serviceaccounts", "services"} {
		add("", r, writeVerbs...)
	}
	for _, r := range []string{"deployments", "daemonsets"} {
		add("apps", r, writeVerbs...)
	}
	for _, r := range []string{"clusterroles", "clusterrolebindings"} {
		add("rbac.authorization.k8s.io", r, writeVerbs...)
	}
	// Applying Talos's ClusterRoles and their bindings grants rights the
	// agent's account does not hold itself.
	add("rbac.authorization.k8s.io", "clusterroles", "escalate", "bind")
	add("apiextensions.k8s.io", "customresourcedefinitions", writeVerbs...)
	// The inventory's namespace is read before its ConfigMap (it exists:
	// kube-system), never created.
	add("", "namespaces", "get")
	// The readiness of a Deployment is read from its ReplicaSets and Pods
	// (pods list is the drain's already).
	add("apps", "replicasets", "list")
	// The pre-checks count objects of the API versions a minor step removes
	// (the steps a supported Talos may take).
	add("resource.k8s.io", "podschedulingcontexts", "list")
	add("scheduling.k8s.io", "workloads", "list")
	add("scheduling.k8s.io", "podgroups", "list")
	return out
}()
