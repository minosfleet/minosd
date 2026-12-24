package msync

import (
	authorizationv1 "k8s.io/api/authorization/v1"
)

// SyncRights are the rights the server-side apply, its inventory and its
// prune use, as the library makes its calls (a test runs the sync through
// New against an API server that records every call, and holds the calls
// and these rights equal):
//
//   - in kube-system, as the manage mode's Role there grants them: get,
//     create (a server-side apply that creates an object is also a
//     create), patch (the apply and its dry run) and delete (the prune) of
//     the namespaced kinds; list of the kinds whose readiness is waited on
//     and of the ReplicaSets a Deployment's readiness is read from; update
//     of Talos's inventory ConfigMap alone (by name); get of the namespace
//     kube-system alone (by name), read before the inventory;
//   - cluster-wide, as the manage mode's ClusterRole grants them: get,
//     create, patch and delete of ClusterRoles and ClusterRoleBindings,
//     get, create and patch of CRDs (the sync never deletes a CRD), and
//     escalate and bind on ClusterRoles, which the API server asks when a
//     ClusterRole or its binding grants rights the agent's account does
//     not hold itself. Taken together they are close to cluster-admin:
//     escalate and bind let the agent's account grant any right, as
//     applying Talos's RBAC needs.
var SyncRights = func() []authorizationv1.ResourceAttributes {
	var out []authorizationv1.ResourceAttributes
	add := func(ns, group, resource string, verbs ...string) {
		for _, v := range verbs {
			out = append(out, authorizationv1.ResourceAttributes{Namespace: ns, Group: group, Resource: resource, Verb: v})
		}
	}
	for _, r := range []string{"configmaps", "secrets", "serviceaccounts", "services"} {
		add(InventoryNamespace, "", r, "get", "create", "patch", "delete")
	}
	for _, r := range []string{"deployments", "daemonsets"} {
		add(InventoryNamespace, "apps", r, "get", "list", "create", "patch", "delete")
	}
	add(InventoryNamespace, "", "serviceaccounts", "list")
	add(InventoryNamespace, "", "services", "list")
	add(InventoryNamespace, "apps", "replicasets", "list")
	out = append(out,
		authorizationv1.ResourceAttributes{Namespace: InventoryNamespace, Resource: "configmaps", Verb: "update", Name: InventoryName},
		authorizationv1.ResourceAttributes{Resource: "namespaces", Verb: "get", Name: InventoryNamespace})
	for _, r := range []string{"clusterroles", "clusterrolebindings"} {
		add("", "rbac.authorization.k8s.io", r, "get", "list", "create", "patch", "delete")
	}
	add("", "apiextensions.k8s.io", "customresourcedefinitions", "get", "list", "create", "patch")
	add("", "rbac.authorization.k8s.io", "clusterroles", "escalate", "bind")
	return out
}()

// CheckRights are the lists the pre-checks of a minor step make, cluster
// wide: they count objects of the API versions the step removes (the steps
// a supported Talos may take).
var CheckRights = []authorizationv1.ResourceAttributes{
	{Group: "resource.k8s.io", Resource: "podschedulingcontexts", Verb: "list"},
	{Group: "scheduling.k8s.io", Resource: "workloads", Verb: "list"},
	{Group: "scheduling.k8s.io", Resource: "podgroups", Verb: "list"},
}

// Rights are the rights of the sync and its checks, which the agent asks
// for, one by one, before a Kubernetes upgrade request begins.
var Rights = append(append(SyncRights[:0:0], SyncRights...), CheckRights...)

// WideRights are the rights an owner's manifests need, of any kind and
// namespace: the verbs of the sync on everything, and escalate and bind on
// Roles, which the API server asks when a Role or its binding grants
// rights the agent's account does not hold itself. They give the account
// nothing it could not take with SyncRights (escalate and bind on
// ClusterRoles), and they say plainly what the manage mode is. Asked only
// where such an object is there (Kinds). The code deletes no
// CustomResourceDefinition and no Namespace all the same (guarded).
var WideRights = []authorizationv1.ResourceAttributes{
	{Group: "*", Resource: "*", Verb: "get"},
	{Group: "*", Resource: "*", Verb: "list"},
	{Group: "*", Resource: "*", Verb: "create"},
	{Group: "*", Resource: "*", Verb: "patch"},
	{Group: "*", Resource: "*", Verb: "delete"},
	{Group: "rbac.authorization.k8s.io", Resource: "roles", Verb: "escalate"},
	{Group: "rbac.authorization.k8s.io", Resource: "roles", Verb: "bind"},
}
