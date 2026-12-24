package attach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// What the manage mode adds outside attach's namespace: one ClusterRole
// and its ClusterRoleBinding, which let the agent cordon, drain and
// uncordon the nodes of the machines it upgrades and apply Talos's RBAC and
// CRDs, and one Role and its RoleBinding in kube-system, which let it
// apply and prune the bootstrap manifests there. "minosctl manage on"
// applies them from manage.yaml (attach never does), "minosctl manage off"
// deletes them, and so does detach. They do not go with attach's
// namespace: each is deleted by its kind, namespace and name, and only
// with attach's mark; one of their names without it is someone else's and
// is never touched.

// ClusterWide are the objects of the manage mode outside attach's
// namespace, in the order in which detach and "manage off" delete them:
// the bindings first.
var ClusterWide = []Object{
	{"rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the ClusterRole below to the agent's service account. It belongs to no namespace: `minosctl manage off` and detach delete it by its name"},
	{"rbac.authorization.k8s.io/v1", "RoleBinding", OutsideNamespace, ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account. Not in attach's namespace: `minosctl manage off` and detach delete it by its name"},
	{"rbac.authorization.k8s.io/v1", "ClusterRole", "", ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent list and patch Nodes, list Pods in every namespace, and create evictions of Pods, so that an upgrade request with a drain can cordon a machine's node (`spec.unschedulable`), evict its pods through the Eviction API, which every PodDisruptionBudget holds, and uncordon it. The rule covers every field of every Node; the agent's code changes only `spec.unschedulable`, of the node of the machine it upgrades, and evicts no DaemonSet pod, no mirror pod and not itself. The list of Pods reads whole pod objects, their environment values included, into the agent's memory; nothing of them leaves it. The same right, on its own namespace and matched on its own pod's name and UID, gives the agent the image of its own pod, which it says to the hub, and lists the agent's pods to find a standby that is ready on another node before a step on its own machine. It lets the agent list PodDisruptionBudgets in every namespace and delete Pods: with each report, the names and UIDs of the pods budgets hold now, with the budgets, their counts and the pods' controllers, leave the cluster (nothing else of a pod or a budget), so that the hub can say before an upgrade where a drain would pause; it lets the agent list PersistentVolumes and PersistentVolumeClaims in every namespace, which reads whole objects into the agent's memory, so that with each report the names and UIDs of the pods whose claim is bound to a volume only their node can mount leave the cluster, with the claim's name and the pods' controllers (nothing else of a volume, a claim or a pod), and the hub can say before an upgrade which pods a drain could not move; when budgets hold a drain, the request pauses on that machine with the pods named, and the agent deletes, with its own grace period, only a pod picked by its UID, during the wait or in the resume (by an operator, or a token of that role), on that machine's node; no pod is deleted otherwise. It also lets the agent get, list, create, patch and delete ClusterRoles and ClusterRoleBindings, get, list, create and patch CustomResourceDefinitions (no delete), escalate and bind ClusterRoles, get the namespace `kube-system` alone, and list the objects of API versions a minor step removes, so that a Kubernetes upgrade request ends with the sync of the bootstrap manifests as `talosctl upgrade-k8s` does ([ADR-0115](adr/0115-kubernetes-manifests-sync.md)); the owner's inline and extra manifests are among them and may be of any kind, so it lets the agent get, list, create, patch and delete every object of every namespace, Secrets included, and escalate and bind Roles; the agent's code applies only what Talos renders and deletes no CustomResourceDefinition and no Namespace. **These rights have the reach of cluster-admin.** It belongs to no namespace: `minosctl manage off` and detach delete it by its name"},
	{"rbac.authorization.k8s.io/v1", "Role", OutsideNamespace, ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which `minosctl manage on` applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent get, create, patch and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets of `kube-system`, list ServiceAccounts, Services, Deployments, DaemonSets and ReplicaSets there, and update Talos's inventory ConfigMap `talos-bootstrap-manifests-inventory` alone, so that the sync of the bootstrap manifests applies what Talos renders there and deletes what Talos no longer renders. It may read every Secret of `kube-system` by its name; the agent's code reads none but those Talos renders or its inventory names. Not in attach's namespace: `minosctl manage off` and detach delete it by its name"},
}

// clusterResource is how kubectl is told the kinds of ClusterWide.
var clusterResource = map[string]string{
	"ClusterRole":        "clusterroles.v1.rbac.authorization.k8s.io",
	"ClusterRoleBinding": "clusterrolebindings.v1.rbac.authorization.k8s.io",
	"Role":               "roles.v1.rbac.authorization.k8s.io",
	"RoleBinding":        "rolebindings.v1.rbac.authorization.k8s.io",
}

// clusterScoped reports whether a kind of the inventory belongs to no
// namespace.
func clusterScoped(apiVersion, kind string) bool {
	return apiVersion == "rbac.authorization.k8s.io/v1" && (kind == "ClusterRole" || kind == "ClusterRoleBinding")
}

// clusterWideOf returns the object of ClusterWide an entry is, by kind,
// namespace and name.
func clusterWideOf(e Entry) (Object, bool) {
	for _, o := range ClusterWide {
		if e.APIVersion == o.APIVersion && e.Kind == o.Kind && e.Namespace == o.Namespace && e.Name == o.Name {
			return o, true
		}
	}
	return Object{}, false
}

// clusterWideTarget names an object of ClusterWide to kubectl, with its
// namespace when it has one.
func clusterWideTarget(e Entry) ([]string, error) {
	o, ok := clusterWideOf(e)
	if !ok {
		return nil, errTarget
	}
	if o.Namespace != "" {
		return []string{clusterResource[o.Kind], o.Name, "--namespace", o.Namespace}, nil
	}
	return []string{clusterResource[o.Kind], o.Name}, nil
}

// readClusterWide reads the objects of ClusterWide's kinds and names,
// whatever their labels: the ClusterRole and ClusterRoleBinding, then the
// Role and RoleBinding in kube-system; their kind, name, labels and what
// holds them, and their body for the check of what was applied.
func (a *Access) readClusterWide(ctx context.Context) ([]Entry, error) {
	all, err := a.readManageRights(ctx, "")
	if err != nil {
		return nil, err
	}
	inNS, err := a.readManageRights(ctx, OutsideNamespace)
	if err != nil {
		return nil, err
	}
	return append(all, inNS...), nil
}

// readManageRights reads the manage mode's objects of one place: of no
// namespace (ns empty), or of ns.
func (a *Access) readManageRights(ctx context.Context, ns string) ([]Entry, error) {
	args := []string{"get", clusterResource["ClusterRole"] + "," + clusterResource["ClusterRoleBinding"]}
	bad := errAnswer("the ClusterRole and ClusterRoleBinding " + ManageRBAC)
	if ns != "" {
		args = []string{"get", clusterResource["Role"] + "," + clusterResource["RoleBinding"], "--namespace", ns}
		bad = errAnswer("the Role and RoleBinding " + ManageRBAC + " in " + ns)
	}
	out, err := a.kubectl(ctx, nil, append(args, "--field-selector", "metadata.name="+ManageRBAC, "-o", "json")...)
	if err != nil {
		return nil, err
	}
	var list struct {
		Kind  string                       `json:"kind"`
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := decodeOne(out, &list); err != nil || list.Kind != "List" {
		return nil, bad
	}
	var entries []Entry
	for _, item := range list.Items {
		var apiVersion, kind string
		var m objectMeta
		if json.Unmarshal(item["apiVersion"], &apiVersion) != nil || json.Unmarshal(item["kind"], &kind) != nil ||
			item["metadata"] == nil || json.Unmarshal(item["metadata"], &m) != nil || m.Namespace != ns || m.Name != ManageRBAC ||
			clusterScoped(apiVersion, kind) != (ns == "") || (ns != "" && (apiVersion != "rbac.authorization.k8s.io/v1" || (kind != "Role" && kind != "RoleBinding"))) {
			return nil, bad
		}
		e := Entry{APIVersion: apiVersion, Kind: kind, Namespace: ns, Name: m.Name, PartOf: m.Labels[LabelPartOf], Labels: m.Labels,
			Terminating: m.DeletionTimestamp != nil, Finalizers: m.Finalizers, Annotations: len(m.Annotations)}
		for _, o := range m.OwnerReferences {
			e.Owners = append(e.Owners, Owner{Kind: o.Kind, Name: o.Name})
		}
		delete(item, "apiVersion")
		delete(item, "kind")
		delete(item, "metadata")
		delete(item, "status")
		e.Body = item
		entries = append(entries, e)
	}
	return entries, nil
}

// classifyClusterWide sorts what readClusterWide found: attach's own (kind,
// name and attach's mark), and the rest, which nothing of minosctl touches.
func classifyClusterWide(entries []Entry) (ours, foreign []Entry) {
	for _, o := range ClusterWide {
		for _, e := range entries {
			if x, ok := clusterWideOf(e); ok && x == o && e.marked() {
				ours = append(ours, e)
			}
		}
	}
	for _, e := range entries {
		if _, ok := clusterWideOf(e); !ok || !e.marked() {
			foreign = append(foreign, e)
		}
	}
	return ours, foreign
}

// removeClusterWide deletes one object of ClusterWide and waits until it is
// gone. It asks for nothing when attach's namespace is there without
// attach's label (stillAttachs). It removes no finalizer: attach puts none
// on them, and one found there is said. (In the manage mode the agent may
// write ClusterRoles and their bindings itself.)
func (a *Access) removeClusterWide(ctx context.Context, e Entry) error {
	t, err := clusterWideTarget(e)
	if err != nil {
		return err
	}
	if err := a.stillAttachs(ctx); err != nil {
		return err
	}
	if _, err := a.kubectl(ctx, nil, append(append([]string{"delete"}, t...), "--ignore-not-found", "--wait=false")...); err != nil {
		return err
	}
	return poll(ctx, "it is gone", func() (bool, error) {
		now, err := a.readClusterWide(ctx)
		if err != nil {
			return false, err
		}
		for _, x := range now {
			if x.Kind == e.Kind && x.Namespace == e.Namespace && x.Name == e.Name {
				if holding, _ := x.heldBy(); len(holding) > 0 {
					return false, fmt.Errorf("it carries the finalizer %s, which minosctl does not remove from it: its delete does not end while the finalizer is there", shown(holding))
				}
				return false, nil
			}
		}
		return true, nil
	})
}

// ClusterWideLeftError is what Detach returns when an object of attach that
// belongs to no namespace is still there at the end.
type ClusterWideLeftError struct {
	Objects []Entry
	access  *Access
}

func (e *ClusterWideLeftError) Error() string {
	var names []string
	for _, o := range e.Objects {
		names = append(names, o.ref()+held(o))
	}
	return "still in the cluster, outside every namespace: " + strings.Join(names, "; ")
}

// ByHand returns the commands that show what holds each object and that
// delete it.
func (e *ClusterWideLeftError) ByHand() string {
	a := e.access
	if a == nil {
		a = &Access{Kubeconfig: "FILE", KubeContext: "NAME"}
	}
	var b strings.Builder
	for _, o := range e.Objects {
		t, err := clusterWideTarget(o)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n  shows whether it is being deleted, and its finalizers:\n    %s\n  deletes it, only with attach's mark:\n    %s\n", o.ref(),
			a.command(append(append([]string{"get"}, t...), "-o", "jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}")...),
			a.command(append(append([]string{"delete", t[0]}, t[2:]...), markedOnly...)...))
	}
	return b.String()
}

// printClusterWide writes what the plan says of the objects of the whole
// cluster.
func (p *Plan) printClusterWide(w io.Writer, dryRun bool) {
	will := "Removing"
	if dryRun {
		will = "Would remove"
	}
	fmt.Fprintf(w, "\n%s, outside attach's namespace (created by \"minosctl manage on\"):\n", will)
	if len(p.ClusterWide) == 0 {
		fmt.Fprintf(w, "  nothing: no ClusterRole or ClusterRoleBinding %s, and no Role or RoleBinding %s/%s, of attach's is in the cluster\n", ManageRBAC, OutsideNamespace, ManageRBAC)
	}
	for _, e := range p.ClusterWide {
		fmt.Fprintf(w, "  %s%s\n", e.ref(), held(e))
	}
	for _, e := range p.ClusterWideForeign {
		fmt.Fprintf(w, "  left: %s (it has attach's name, not attach's mark, the label %s=%s: not taken for attach's)\n", e.ref(), LabelManagedBy, ManagedBy)
	}
}

// detachClusterWide is the step of Detach that deletes attach's objects of
// the whole cluster. It returns what is still there afterwards.
func (a *Access) detachClusterWide(ctx context.Context, w io.Writer, halted func(error) bool) (*ClusterWideLeftError, error) {
	now, err := a.readClusterWide(ctx)
	if err != nil {
		fmt.Fprintf(w, "COULD NOT read the manage mode's ClusterRole, ClusterRoleBinding, and Role and RoleBinding in %s, %s (%v)\n", OutsideNamespace, ManageRBAC, err)
		return nil, err
	}
	ours, _ := classifyClusterWide(now)
	for _, e := range ours {
		if err := a.removeClusterWide(ctx, e); halted(err) {
			return nil, nil
		} else if err != nil {
			fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
			continue
		}
		fmt.Fprintf(w, "removed %s\n", e.ref())
	}
	after, err := a.readClusterWide(ctx)
	if err != nil {
		return nil, err
	}
	if left, _ := classifyClusterWide(after); len(left) > 0 {
		return &ClusterWideLeftError{Objects: left, access: a}, nil
	}
	return nil, nil
}

// markedOnly are the selectors a printed delete of the manage mode's
// rights carries: their name, and attach's mark, so that the command
// deletes nothing that is not attach's.
var markedOnly = []string{"--selector=" + LabelManagedBy + "=" + ManagedBy, "--field-selector=metadata.name=" + ManageRBAC}

// deleteManageRights are the three commands, as the owner runs them, that
// delete the manage mode's ClusterRoleBinding and ClusterRole, its
// RoleBinding and Role in kube-system, and its RoleBinding and Role in
// attach's namespace, only where they carry attach's mark.
func (a *Access) deleteManageRights() string {
	return a.deleteManageRightsOutside() +
		" and " + a.command(append([]string{"--namespace", Namespace, "delete", "rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io"}, markedOnly...)...)
}

// deleteManageRightsOutside are the two commands that delete the manage
// mode's objects outside attach's namespace, the cluster-wide binding
// first, only where they carry attach's mark.
func (a *Access) deleteManageRightsOutside() string {
	return a.command(append([]string{"delete", "clusterrolebindings.v1.rbac.authorization.k8s.io,clusterroles.v1.rbac.authorization.k8s.io"}, markedOnly...)...) +
		" and " + a.command(append([]string{"--namespace", OutsideNamespace, "delete", "rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io"}, markedOnly...)...)
}

// drainRights are rights of the manage mode's ClusterRole that write, one
// of the drain's for each kind it changes and one of the sync of the
// bootstrap manifests: the agent's account must hold none of them outside
// the manage mode.
var drainRights = []struct{ ns, verb, group, resource, subresource, words string }{
	{"", "patch", "", "nodes", "", "patch Nodes"},
	{"", "create", "", "pods", "eviction", "evict Pods"},
	{"", "create", "rbac.authorization.k8s.io", "clusterrolebindings", "", "create ClusterRoleBindings"},
	{OutsideNamespace, "create", "", "secrets", "", "create Secrets in " + OutsideNamespace},
}

// refuseDrainRights asks the cluster whether the agent's account holds any
// of drainRights, and refuses when it does: outside the manage mode
// nothing gives it those rights. what says what was done and what stays,
// for the refusal.
func (a *Access) refuseDrainRights(ctx context.Context, what string) error {
	for _, q := range drainRights {
		may, err := a.agentMayIn(ctx, q.ns, q.verb, q.group, q.resource, q.subresource)
		if err != nil {
			return fmt.Errorf("asking the cluster whether the agent's account may %s: %w. %s", q.words, err, what)
		}
		if may {
			where, grants := "in every namespace (the cluster was asked for a request of no namespace and no object name)", "a ClusterRoleBinding"
			if q.ns != "" {
				where, grants = "(the cluster was asked for a request of no object name)", "a RoleBinding there or a ClusterRoleBinding"
			}
			return fmt.Errorf("the agent's account (ServiceAccount %s/%s) may %s %s, a right of the manage mode only: something gives it that right, %s that names the account or a group it is in. When this release's \"minosctl manage on\" ran and an earlier minosctl's \"manage off\" followed, the manage mode's rights %s outside attach's namespace are still there: %s. Otherwise find the grant (%s, %s) and remove it. %s",
				Namespace, AgentName, q.words, where, grants, ManageRBAC, a.deleteManageRightsOutside(),
				a.command("get", "clusterrolebindings.v1.rbac.authorization.k8s.io", "-o", "wide"),
				a.command("--namespace", OutsideNamespace, "get", "rolebindings.v1.rbac.authorization.k8s.io", "-o", "wide"), what)
		}
	}
	return nil
}

// errClusterWideUnread is joined into what Detach returns when the objects
// of the whole cluster could not be read.
var errClusterWideUnread = errors.New("whether the manage mode's ClusterRole and ClusterRoleBinding " + ManageRBAC + ", and its Role and RoleBinding in " + OutsideNamespace + ", are still there could not be read; run detach again")
