// Package msync is the manage agent's sync of a cluster's bootstrap
// manifests, the last step of a Kubernetes upgrade request, and the checks
// before one: what talosctl upgrade-k8s does after it moved the images,
// done the same way, with the same library (go-kubernetes, MPL-2.0, of
// Sidero Labs): the Manifest resources a control plane renders, applied
// server-side as Talos's field manager with Talos's inventory, adopting
// objects no inventory holds and pruning what the inventory holds and
// Talos no longer renders, ConfigMaps and Secrets before the workloads
// that read them, then waited on until ready.
//
// It is linked only into the manage build (cmd/minosd-agent, upgrade_on.go):
// the observe agent reads no Manifest and holds no code that applies
// anything.
//
// What it reads holds the cluster's kubelet bootstrap token (a Secret) and
// whatever the owner's inline manifests hold. Nothing of an object leaves
// this package but its kind, its namespace and, for every kind but a
// Secret, its name: no value, no diff, no text of Kubernetes or of Talos
// (which may quote an object), no Secret's name (it holds the token's
// id). The library's own logging and printing are never used: its retry
// loop writes errors to the standard logger, which Quiet silences.
package msync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	fluxobj "github.com/fluxcd/cli-utils/pkg/object"
	fluxssa "github.com/fluxcd/pkg/ssa"
	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	"golang.org/x/mod/semver"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	agentupgrade "github.com/minosfleet/minosd/internal/agent/upgrade"
)

// Talos's names for the sync, as talosctl upgrade-k8s uses them (the
// machinery's constants KubernetesFieldManagerName,
// KubernetesInventoryNamespace, KubernetesBootstrapManifestsInventoryName):
// a later talosctl upgrade-k8s finds the objects its own.
const (
	FieldManager       = "talos"
	InventoryNamespace = "kube-system"
	InventoryName      = "talos-bootstrap-manifests-inventory"
)

// The bounds of the sync: a stage of the apply waits for its objects
// (CRDs, ClusterRoles) at most applyWait, as talosctl upgrade-k8s does; the
// readiness of what was created or changed is waited on at most readyWait
// and readyPerNode for every member of the cluster (kube-proxy and flannel
// roll their pods one node at a time; talosctl waits five minutes
// whatever the size), read every readyEvery, and a failed object ends it
// at once. The library's stage wait runs on a context of its own, not the
// sync's: a sync whose context ended there goes on reading those objects
// for up to applyWait, and the writes after it then fail on the ended
// context.
const (
	applyWait    = 5 * time.Minute
	readyWait    = 5 * time.Minute
	readyPerNode = 15 * time.Second
	readyEvery   = 2 * time.Second
)

// readyFor is the bound of the readiness wait in a cluster of nodes
// members.
func readyFor(nodes int) time.Duration { return readyWait + time.Duration(max(nodes, 0))*readyPerNode }

// A kind the sync applies: its group and kind, and whether it is of a
// namespace (then only of InventoryNamespace) or of none.
type kind struct {
	gk         schema.GroupKind
	namespaced bool
}

// Kinds are the kinds of what Talos renders for a stock cluster
// (kube-proxy, CoreDNS, flannel, their RBAC, the kubelet bootstrap token
// and its RBAC, Talos's ServiceAccount CRD), of kube-system or of no
// namespace: Rights are the rights of exactly these. An owner's inline and
// extra manifests (a CNI, most often) are rendered beside them, of any kind
// and namespace, and are synced too, as talosctl upgrade-k8s syncs them,
// under WideRights: those are asked only where such an object is rendered
// or held by the inventory, since an agent updated in place keeps the
// rights of the release that attached it.
var Kinds = []kind{
	{schema.GroupKind{Kind: "ConfigMap"}, true},
	{schema.GroupKind{Kind: "Secret"}, true},
	{schema.GroupKind{Kind: "ServiceAccount"}, true},
	{schema.GroupKind{Kind: "Service"}, true},
	{schema.GroupKind{Group: "apps", Kind: "Deployment"}, true},
	{schema.GroupKind{Group: "apps", Kind: "DaemonSet"}, true},
	{schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}, false},
	{schema.GroupKind{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}, false},
	{schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}, false},
}

// fits says whether an object of gk in namespace ns is of Kinds: one the
// sync applies and prunes under Rights alone.
func fits(gk schema.GroupKind, ns string) bool {
	for _, k := range Kinds {
		if k.gk == gk {
			if k.namespaced {
				return ns == InventoryNamespace
			}
			return ns == ""
		}
	}
	return false
}

// Manager is what the sync needs of go-kubernetes's ssa.Manager.
type Manager interface {
	Apply(ctx context.Context, objects []*unstructured.Unstructured, ops ssa.ApplyOptions) ([]ssa.Change, error)
	Wait(ctx context.Context, set fluxobj.ObjMetadataSet, ops ssa.WaitOptions) error
	Diff(ctx context.Context, objects []*unstructured.Unstructured, ops ssa.DiffOptions) ([]ssa.DiffResult, error)
	Close()
}

// holdDeletes is rm held by guarded: what the library's manager is made on.
func holdDeletes(rm ssa.ResourceManager, log *slog.Logger) ssa.ResourceManager {
	return guarded{ResourceManager: rm, log: log}
}

// guarded is the resource manager the library's apply deletes through when
// it prunes: it deletes no CustomResourceDefinition (deleting one deletes
// every object of its kind) and no Namespace (deleting one deletes
// everything in it, objects of others included), whatever the inventory
// the library read held, and no object that does not carry the
// annotation of Talos's inventory. The checks before the apply (Check,
// Sync) refuse a prune of the first two with a word; this holds the
// delete itself. The third is stricter than talosctl upgrade-k8s, which
// deletes an object of the inventory that carries no annotation. Whose
// such an object is cannot be told: Talos's own manifest controller
// writes objects that already exist into the inventory without the
// annotation (every bootstrap object of a cluster born before Talos 1.13
// is so until its first sync), and an object of the owner's of the same
// name looks the same. It is kept, and the sync says so.
type guarded struct {
	ssa.ResourceManager
	log *slog.Logger
}

// errDeleteRefused names no object: what the library makes of it may be
// logged nowhere but as a class.
var errDeleteRefused = errors.New("msync: the sync deletes no object of this kind")

// errDeleteNotOwned names no object either: the guard logs which.
var errDeleteNotOwned = errors.New("msync: the sync deletes no object of the inventory that carries no inventory annotation")

func (g guarded) Delete(ctx context.Context, o *unstructured.Unstructured, ops fluxssa.DeleteOptions) (*fluxssa.ChangeSetEntry, error) {
	gk := o.GroupVersionKind().GroupKind()
	if keeps(gk) {
		return nil, errDeleteRefused
	}
	if o.GetAnnotations()[ssa.InventoryAnnotationKey] != InventoryName {
		name := o.GetName()
		if gk.Kind == "Secret" {
			// A bootstrap token's Secret is named by the token's id.
			name = ""
		}
		g.log.Warn("agent: upgrade: an object in Talos's inventory carries no inventory annotation; it was kept",
			"kind", gk.String(), "namespace", o.GetNamespace(), "name", name)
		return nil, errDeleteNotOwned
	}
	return g.ResourceManager.Delete(ctx, o, ops)
}

// onlyNotOwned says whether err is made of errDeleteNotOwned alone: an
// apply whose every other step went through, but for objects kept for
// want of an inventory annotation. Any other error joined to it (another
// delete that failed, the inventory not written) makes it not so.
func onlyNotOwned(err error) bool {
	if err == nil {
		return false
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		errs := j.Unwrap()
		if len(errs) == 0 {
			return false
		}
		for _, e := range errs {
			if !onlyNotOwned(e) {
				return false
			}
		}
		return true
	}
	if err == errDeleteNotOwned {
		return true
	}
	if u := errors.Unwrap(err); u != nil {
		return onlyNotOwned(u)
	}
	return false
}

// Syncer is the engine's agentupgrade.Manifests in the manage build.
type Syncer struct {
	log *slog.Logger
	// readFor bounds each read of a control plane's manifests, so that one
	// that does not answer does not take the whole sync's time;
	// agentupgrade.DefaultReadTimeout when zero.
	readFor time.Duration
	// read reads the Manifest resources of the control plane at node.
	read func(ctx context.Context, node string) ([]*unstructured.Unstructured, error)
	// inventory reads the entries of Talos's inventory: none when it does
	// not exist yet.
	inventory func(ctx context.Context) ([]fluxobj.ObjMetadata, error)
	// manager makes the server-side apply's manager.
	manager func(ctx context.Context) (Manager, error)
	// preview makes the manager of a dry run: its inventory is read and
	// never made, which the library's own does where there is none.
	preview func(ctx context.Context) (Manager, error)
	// checks runs talosctl upgrade-k8s's pre-checks of path.
	checks func(ctx context.Context, path *upgrade.Path, controlPlanes, workers []string) error
	// wide asks the API server whether the agent's account has WideRights.
	wide func(ctx context.Context) error
}

var _ agentupgrade.Manifests = (*Syncer)(nil)

// Check reads what the sync will apply and prune, from every control plane
// and from the inventory, holds the agent's rights to it, and runs the pre-checks of a
// minor step from from to to. Every control plane must give its manifests,
// and all must render the same objects: the sync applies one control
// plane's rendering and prunes what the inventory holds beyond it, so a
// control plane that renders less (one whose configuration lacks a
// document another has, such as the Talos API access that renders Talos's
// ServiceAccount CRD) would have the others' objects deleted.
func (s *Syncer) Check(ctx context.Context, p agentupgrade.PreCheck) ([]agentupgrade.Finding, agentupgrade.Reason) {
	if !p.Leave {
		objs, why := s.readAll(ctx, p.ControlPlanes, "", nil)
		if why != "" {
			return nil, why
		}
		if why := s.holdPrune(ctx, objs); why != "" {
			return nil, why
		}
	}
	if semver.MajorMinor(p.From) == semver.MajorMinor(p.To) {
		return nil, ""
	}
	path, err := upgrade.NewPath(p.From, p.To)
	if err != nil || !path.IsSupported() {
		return nil, agentupgrade.ReasonPath
	}
	return s.findings(s.checks(ctx, path, p.ControlPlanes, p.Workers))
}

// Preview is a dry run of the sync by the API server: what it would create,
// change and delete now, with kube-proxy at target. The library's text of a
// difference quotes the objects: it is dropped here.
func (s *Syncer) Preview(ctx context.Context, target string, controlPlanes []string) ([]agentupgrade.ManifestDiff, bool) {
	objs, why := s.readAll(ctx, controlPlanes, "", nil)
	if why != "" {
		return nil, false
	}
	proxyTo(objs, target)
	m, err := s.preview(ctx)
	if err != nil {
		s.log.Warn("agent: upgrade: the dry run of the manifests' sync cannot be made", "class", classOf(err))
		return nil, false
	}
	defer m.Close()
	results, err := m.Diff(ctx, objs, ssa.DiffOptions{InventoryPolicy: ssa.InventoryPolicyAdoptIfNoInventory})
	if err != nil {
		s.log.Warn("agent: upgrade: the dry run of the manifests' sync did not end", "class", classOf(err))
		return nil, false
	}
	var out []agentupgrade.ManifestDiff
	for _, r := range results {
		var action agentupgrade.ManifestAction
		switch r.Action {
		case ssa.DiffCreatedAction:
			action = agentupgrade.ManifestCreate
		case ssa.DiffConfiguredAction:
			action = agentupgrade.ManifestChange
		case ssa.DiffPrunedAction:
			action = agentupgrade.ManifestDelete
		default:
			continue
		}
		d := agentupgrade.ManifestDiff{Action: action, Group: r.ObjMetadata.GroupKind.Group, Kind: r.ObjMetadata.GroupKind.Kind,
			Namespace: r.ObjMetadata.Namespace, Name: r.ObjMetadata.Name}
		if r.ObjMetadata.GroupKind == (schema.GroupKind{Kind: "Secret"}) {
			d.Name = ""
		}
		out = append(out, d)
	}
	return out, true
}

// holdPrune reads the inventory now and holds what the sync would touch:
// where objs or the inventory hold an object outside Kinds, the agent's
// account has WideRights; and nothing the sync never deletes (keeps) is to
// be pruned. Nothing is written.
func (s *Syncer) holdPrune(ctx context.Context, objs []*unstructured.Unstructured) agentupgrade.Reason {
	inv, err := s.inventory(ctx)
	if err != nil {
		s.log.Warn("agent: upgrade: the inventory of the bootstrap manifests cannot be read", "class", classOf(err))
		return agentupgrade.ReasonManifestsUnread
	}
	if gk, ns, ok := outside(inv, objs); ok {
		if err := s.wide(ctx); err != nil {
			// The owner's word for more is one command, minosctl manage on.
			s.log.Warn("agent: upgrade: the cluster has a bootstrap manifest of its owner's, and the agent's account has no right to sync it; run minosctl manage on again",
				"kind", gk.String(), "namespace", ns, "class", classOf(err))
			return agentupgrade.ReasonRights
		}
	}
	for _, m := range prunes(inv, objs) {
		if keeps(m.GroupKind) {
			s.log.Warn("agent: upgrade: the sync would delete an object no control plane renders any more, and with it all it holds",
				"kind", m.GroupKind.String())
			return agentupgrade.ReasonManifestsOutside
		}
	}
	return ""
}

// The kinds the sync never deletes: with one of them goes what it holds,
// every object of a CRD's kind (Talos's ServiceAccounts, the agent's own
// credential among them) and everything in a Namespace.
var (
	crd       = schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}
	namespace = schema.GroupKind{Kind: "Namespace"}
)

// keeps says whether the sync never deletes an object of gk.
func keeps(gk schema.GroupKind) bool { return gk == crd || gk == namespace }

// outside is the kind and the namespace of the first object, rendered or
// held by the inventory, that is not of Kinds.
func outside(inv []fluxobj.ObjMetadata, objs []*unstructured.Unstructured) (schema.GroupKind, string, bool) {
	for _, o := range objs {
		if gk := o.GroupVersionKind().GroupKind(); !fits(gk, o.GetNamespace()) {
			return gk, o.GetNamespace(), true
		}
	}
	for _, m := range inv {
		if !fits(m.GroupKind, m.Namespace) {
			return m.GroupKind, m.Namespace, true
		}
	}
	return schema.GroupKind{}, "", false
}

// prunes is what the library's apply deletes after it applied objs: every
// entry of the inventory that no object of objs is, an object of no
// namespace matched by its kind and name alone, as the library matches
// them (go-kubernetes ssa, calculatePruneObjects).
func prunes(inv []fluxobj.ObjMetadata, objs []*unstructured.Unstructured) []fluxobj.ObjMetadata {
	var out []fluxobj.ObjMetadata
	for _, m := range inv {
		found := false
		for _, o := range objs {
			if o.GroupVersionKind().GroupKind() == m.GroupKind && o.GetName() == m.Name &&
				(o.GetNamespace() == m.Namespace || m.Namespace == "") {
				found = true
				break
			}
		}
		if !found {
			out = append(out, m)
		}
	}
	return out
}

// findings are what the pre-checks name: each flag, gate, plugin and API
// once, with the machines it was found on, sorted by name. What names them
// is the library's own list, never an object of the cluster.
func (s *Syncer) findings(err error) ([]agentupgrade.Finding, agentupgrade.Reason) {
	if err == nil {
		return nil, ""
	}
	var removed upgrade.ComponentRemovedItemsError
	if !errors.As(err, &removed) {
		s.log.Warn("agent: upgrade: the pre-checks of the minor step could not be run", "class", classOf(err))
		return nil, agentupgrade.ReasonPreCheckUnread
	}
	by := map[string]*agentupgrade.Finding{}
	add := func(kind agentupgrade.FindingKind, items []upgrade.ComponentItem) {
		for _, i := range items {
			f := agentupgrade.Finding{Kind: kind, Component: i.Component, Value: i.Value}
			if by[f.Name()] == nil {
				by[f.Name()] = &f
			}
			if g := by[f.Name()]; i.Node != "" && !slices.Contains(g.Machines, i.Node) {
				g.Machines = append(g.Machines, i.Node)
			}
		}
	}
	add(agentupgrade.FindingAdmissionPlugin, removed.AdmissionFlags)
	add(agentupgrade.FindingFeatureGate, removed.FeatureGates)
	add(agentupgrade.FindingFlag, removed.CLIFlags)
	for api, n := range removed.APIResources {
		f := agentupgrade.Finding{Kind: agentupgrade.FindingAPI, Value: api, Objects: n}
		by[f.Name()] = &f
	}
	if len(by) == 0 {
		return nil, agentupgrade.ReasonPreCheckUnread
	}
	out := make([]agentupgrade.Finding, 0, len(by))
	for _, n := range slices.Sorted(maps.Keys(by)) {
		f := *by[n]
		slices.Sort(f.Machines)
		s.log.Warn("agent: upgrade: the minor step removes what the cluster uses", "finding", n, "machines", len(f.Machines), "objects", f.Objects)
		out = append(out, f)
	}
	return out, ""
}

// readOne reads the manifests of the control plane at node, within its
// own bound.
func (s *Syncer) readOne(ctx context.Context, node string) ([]*unstructured.Unstructured, error) {
	d := s.readFor
	if d <= 0 {
		d = agentupgrade.DefaultReadTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return s.read(ctx, node)
}

// readAll reads the manifests of every control plane and holds them to
// one set of objects (by kind, namespace and name; their content may
// differ, as the kube-proxy image does while the upgrade runs): the
// rendering of first, or of the first control plane when first is "",
// with its objects in have when it was read already.
func (s *Syncer) readAll(ctx context.Context, controlPlanes []string, first string, have []*unstructured.Unstructured) ([]*unstructured.Unstructured, agentupgrade.Reason) {
	if len(controlPlanes) == 0 {
		s.log.Warn("agent: upgrade: no control plane to read the bootstrap manifests of")
		return nil, agentupgrade.ReasonManifestsUnread
	}
	if first == "" {
		first = controlPlanes[0]
	}
	objs := have
	if objs == nil {
		var err error
		if objs, err = s.readOne(ctx, first); err != nil || len(objs) == 0 {
			s.log.Warn("agent: upgrade: a control plane did not give its bootstrap manifests", "machine", first, "class", classOf(err))
			return nil, agentupgrade.ReasonManifestsUnread
		}
	}
	want := idsOf(objs)
	for _, n := range controlPlanes {
		if n == first {
			continue
		}
		other, err := s.readOne(ctx, n)
		if err != nil || len(other) == 0 {
			s.log.Warn("agent: upgrade: a control plane did not give its bootstrap manifests", "machine", n, "class", classOf(err))
			return nil, agentupgrade.ReasonManifestsUnread
		}
		if !slices.Equal(idsOf(other), want) {
			// Counts only: a Secret's name holds the bootstrap token's id.
			s.log.Warn("agent: upgrade: two control planes render different bootstrap manifests",
				"machine", first, "objects", len(objs), "other", n, "otherObjects", len(other))
			return nil, agentupgrade.ReasonManifestsDiffer
		}
	}
	return objs, ""
}

// idsOf is the sorted kinds, namespaces and names of objs.
func idsOf(objs []*unstructured.Unstructured) []string {
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.GroupVersionKind().GroupKind().String()+"/"+o.GetNamespace()+"/"+o.GetName())
	}
	slices.Sort(out)
	return out
}

// Sync reads the manifests of the control plane at node, which runs
// target, holds them, every other control plane's and the inventory as
// Check does, again, right before it applies them. The kube-proxy they
// render must be one of proxies, the images whose signatures the run
// checked.
func (s *Syncer) Sync(ctx context.Context, node, target string, controlPlanes []string, nodes int, proxies []string) agentupgrade.Reason {
	objs, err := s.readOne(ctx, node)
	if err != nil || len(objs) == 0 {
		s.log.Warn("agent: upgrade: the control plane did not give its bootstrap manifests", "machine", node, "class", classOf(err))
		return agentupgrade.ReasonManifestsUnread
	}
	if !proxyOn(objs, target) {
		// The control plane's configuration does not render kube-proxy at
		// the target yet: syncing it would move kube-proxy back.
		s.log.Warn("agent: upgrade: the control plane renders kube-proxy at another version", "machine", node)
		return agentupgrade.ReasonProxyNotOnTarget
	}
	if !proxyChecked(objs, proxies) {
		// kube-proxy at an image no check of the run passed: a control
		// plane the request left out, or one changed beside the request.
		s.log.Warn("agent: upgrade: the control plane renders a kube-proxy image the run did not check", "machine", node)
		return agentupgrade.ReasonImageRepository
	}
	if !slices.Contains(controlPlanes, node) {
		controlPlanes = append(slices.Clone(controlPlanes), node)
	}
	if _, why := s.readAll(ctx, controlPlanes, node, objs); why != "" {
		return why
	}
	if why := s.holdPrune(ctx, objs); why != "" {
		return why
	}
	s.log.Info("agent: upgrade: syncing the bootstrap manifests", "machine", node, "objects", len(objs), "kinds", kindsOf(objs))
	m, err := s.manager(ctx)
	if err != nil {
		s.log.Warn("agent: upgrade: the server-side apply cannot be made", "class", classOf(err))
		return agentupgrade.ReasonManifestsNotApplied
	}
	defer m.Close()
	changes, err := m.Apply(ctx, objs, ssa.ApplyOptions{
		InventoryPolicy: ssa.InventoryPolicyAdoptIfNoInventory,
		WaitTimeout:     applyWait,
		// ConfigMaps and Secrets before the workloads that read them, as
		// talosctl upgrade-k8s stages them.
		CustomStageKinds: map[schema.GroupKind]struct{}{{Kind: "ConfigMap"}: {}, {Kind: "Secret"}: {}},
	})
	s.logChanges(changes)
	if onlyNotOwned(err) {
		s.log.Warn("agent: upgrade: the bootstrap manifests were applied; an object in Talos's inventory that Talos no longer renders carries no inventory annotation and was kept")
		return agentupgrade.ReasonManifestsNotOwned
	}
	if err != nil {
		s.log.Warn("agent: upgrade: the bootstrap manifests were not all applied", "class", classOf(err))
		return agentupgrade.ReasonManifestsNotApplied
	}
	wait := waitSet(changes)
	if err := m.Wait(ctx, wait, ssa.WaitOptions{Interval: readyEvery, Timeout: readyFor(nodes), FailFast: true}); err != nil {
		s.log.Warn("agent: upgrade: the bootstrap manifests did not become ready", "objects", len(wait), "class", classOf(err))
		return agentupgrade.ReasonManifestsNotReady
	}
	s.log.Info("agent: upgrade: the bootstrap manifests are synced and ready", "machine", node, "waited", len(wait))
	return ""
}

// waitSet is what the sync waits on to be ready: what the apply created or
// changed, but Secrets and ConfigMaps. Those are ready once written, and the
// library's status poller reads a kind by listing every object of it in the
// namespace: waiting on the token's Secret would read every Secret of
// kube-system.
func waitSet(changes []ssa.Change) fluxobj.ObjMetadataSet {
	wait := fluxobj.ObjMetadataSet{}
	for _, c := range changes {
		switch c.ObjMetadata.GroupKind {
		case schema.GroupKind{Kind: "Secret"}, schema.GroupKind{Kind: "ConfigMap"}:
			continue
		}
		if c.Action == ssa.CreatedAction || c.Action == ssa.ConfiguredAction {
			wait = append(wait, c.ObjMetadata)
		}
	}
	return wait
}

// logChanges logs what the apply did: counts by action, and each object
// created, changed or deleted by its kind, namespace and name; a Secret's
// name is withheld.
func (s *Syncer) logChanges(changes []ssa.Change) {
	count := map[string]int{}
	for _, c := range changes {
		count[string(c.Action)]++
		switch c.Action {
		case ssa.CreatedAction, ssa.ConfiguredAction, ssa.DeletedAction:
			name := c.ObjMetadata.Name
			if c.ObjMetadata.GroupKind == (schema.GroupKind{Kind: "Secret"}) {
				name = "-"
			}
			s.log.Info("agent: upgrade: a bootstrap manifest", "action", string(c.Action),
				"kind", c.ObjMetadata.GroupKind.String(), "namespace", c.ObjMetadata.Namespace, "name", name)
		}
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, count[k]))
	}
	s.log.Info("agent: upgrade: the bootstrap manifests applied", "actions", strings.Join(parts, ","))
}

// kindsOf counts objects by kind.
func kindsOf(objs []*unstructured.Unstructured) string {
	count := map[string]int{}
	for _, o := range objs {
		count[o.GroupVersionKind().GroupKind().String()]++
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, count[k]))
	}
	return strings.Join(parts, ",")
}

// proxyOn says that the kube-proxy DaemonSet the manifests hold, if any,
// runs the image of target: what a control plane renders follows its own
// configuration, whose kube-proxy field the engine moved with its images.
// A cluster without kube-proxy (the owner switched it off) has none.
func proxyOn(objs []*unstructured.Unstructured, target string) bool {
	for _, o := range objs {
		if o.GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "apps", Kind: "DaemonSet"}) ||
			o.GetNamespace() != InventoryNamespace || o.GetName() != "kube-proxy" {
			continue
		}
		cs, found, err := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		if err != nil || !found || len(cs) == 0 {
			return false
		}
		for _, c := range cs {
			m, ok := c.(map[string]any)
			if !ok {
				return false
			}
			image, _ := m["image"].(string)
			if tagOf(image) != target {
				return false
			}
		}
	}
	return true
}

// proxyTo sets the images of the kube-proxy DaemonSet the manifests hold, if
// any, to target, as the run's machines will render it: only its tag is
// told from what a control plane renders now.
func proxyTo(objs []*unstructured.Unstructured, target string) {
	for _, o := range objs {
		if o.GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "apps", Kind: "DaemonSet"}) ||
			o.GetNamespace() != InventoryNamespace || o.GetName() != "kube-proxy" {
			continue
		}
		cs, found, err := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		if err != nil || !found {
			continue
		}
		for _, c := range cs {
			if m, ok := c.(map[string]any); ok {
				image, _ := m["image"].(string)
				if tag := tagOf(image); tag != "" {
					m["image"] = strings.TrimSuffix(image, tag) + target
				}
			}
		}
		_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "template", "spec", "containers")
	}
}

// proxyChecked says that every image of the kube-proxy DaemonSet the
// manifests hold, if any, is one of proxies.
func proxyChecked(objs []*unstructured.Unstructured, proxies []string) bool {
	for _, o := range objs {
		if o.GroupVersionKind().GroupKind() != (schema.GroupKind{Group: "apps", Kind: "DaemonSet"}) ||
			o.GetNamespace() != InventoryNamespace || o.GetName() != "kube-proxy" {
			continue
		}
		cs, found, err := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		if err != nil || !found || len(cs) == 0 {
			return false
		}
		for _, c := range cs {
			m, ok := c.(map[string]any)
			if !ok {
				return false
			}
			image, _ := m["image"].(string)
			if !slices.Contains(proxies, image) {
				return false
			}
		}
	}
	return true
}

// tagOf is the tag of an image reference, without its digest.
func tagOf(ref string) string {
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	i := strings.LastIndexByte(ref, ':')
	if i < 0 || strings.ContainsRune(ref[i:], '/') {
		return ""
	}
	return ref[i+1:]
}

// classOf is a word for an error that says nothing of what it is about:
// the reason of a Kubernetes API status, a timeout, or "other". The text
// of an error of Kubernetes or of the library may quote an object.
func classOf(err error) string {
	switch {
	case err == nil:
		return "none"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	if r := apierrors.ReasonForError(err); r != "" {
		return string(r)
	}
	return "other"
}
