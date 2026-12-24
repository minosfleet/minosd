package msync

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	fluxobj "github.com/fluxcd/cli-utils/pkg/object"
	fluxssa "github.com/fluxcd/pkg/ssa"
	fluxutils "github.com/fluxcd/pkg/ssa/utils"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	agentupgrade "github.com/minosfleet/minosd/internal/agent/upgrade"
)

// The value of the test's bootstrap token, and its Secret's name, which
// holds the token's id: neither may leave the sync.
const (
	tokenValue  = "q8wz3k1v9m2xr7tn"
	tokenSecret = "bootstrap-token-d4f1a2"
	oldSecret   = "bootstrap-token-0ld0ld"
	oldValue    = "z9y8x7w6v5u4t3s2"
)

func obj(apiVersion, kind, ns, name string, more map[string]any) *unstructured.Unstructured {
	o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": name}}
	if ns != "" {
		o["metadata"].(map[string]any)["namespace"] = ns
	}
	for k, v := range more {
		o[k] = v
	}
	return &unstructured.Unstructured{Object: o}
}

func secret(name, value string) *unstructured.Unstructured {
	return obj("v1", "Secret", "kube-system", name, map[string]any{"type": "bootstrap.kubernetes.io/token",
		"stringData": map[string]any{"token-id": strings.TrimPrefix(name, "bootstrap-token-"), "token-secret": value}})
}

// marked is o with the annotation of the inventory id: what an apply
// through that inventory leaves on the objects it applies.
func marked(o *unstructured.Unstructured, id string) *unstructured.Unstructured {
	o.SetAnnotations(map[string]string{ssa.InventoryAnnotationKey: id})
	return o
}

// testProxies are the kube-proxy images a run checked, as the engine
// passes them to Sync.
var testProxies = []string{"registry.k8s.io/kube-proxy:v1.37.2"}

func proxy(tag string) *unstructured.Unstructured {
	return obj("apps/v1", "DaemonSet", "kube-system", "kube-proxy", map[string]any{"spec": map[string]any{"template": map[string]any{
		"spec": map[string]any{"containers": []any{map[string]any{"name": "kube-proxy", "image": "registry.k8s.io/kube-proxy:" + tag}}}}}})
}

// rendered is what a stock control plane renders, at the tag.
func rendered(tag string) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		secret(tokenSecret, tokenValue),
		obj("v1", "ConfigMap", "kube-system", "coredns", map[string]any{"data": map[string]any{"Corefile": ".:53 {}"}}),
		obj("v1", "ServiceAccount", "kube-system", "kube-proxy", nil),
		proxy(tag),
		obj("rbac.authorization.k8s.io/v1", "ClusterRole", "", "system:flannel", map[string]any{"rules": []any{}}),
		obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "serviceaccounts.talos.dev", nil),
	}
}

// fakeRM is the server-side apply's resource manager, as the library's
// Manager drives it: each answer that may quote an object quotes the
// token's value.
type fakeRM struct {
	mu sync.Mutex
	// diffRetry answers the first dry run of the token's Secret with a
	// retryable error quoting its value.
	diffRetry bool
	diffErr   error
	waitErr   error
	// deleteFails names an object whose delete the server refuses.
	deleteFails string
	applied     []string
	deleted     []string
	waited      int
	// waitedOn is every object the waits were given.
	waitedOn fluxobj.ObjMetadataSet
	// waitFor is the bound the last wait was given.
	waitFor time.Duration
}

func (f *fakeRM) Apply(context.Context, *unstructured.Unstructured, fluxssa.ApplyOptions) (*fluxssa.ChangeSetEntry, error) {
	return nil, errors.New("not used")
}

func (f *fakeRM) ApplyAllStaged(_ context.Context, objs []*unstructured.Unstructured, _ fluxssa.ApplyOptions) (*fluxssa.ChangeSet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cs := fluxssa.NewChangeSet()
	for i, o := range objs {
		f.applied = append(f.applied, fluxutils.FmtUnstructured(o))
		a := fluxssa.ConfiguredAction
		if i%2 == 0 {
			a = fluxssa.CreatedAction
		}
		cs.Add(fluxssa.ChangeSetEntry{ObjMetadata: fluxobj.UnstructuredToObjMetadata(o), GroupVersion: o.GetAPIVersion(),
			Subject: fluxutils.FmtUnstructured(o), Action: a})
	}
	return cs, nil
}

func (f *fakeRM) Delete(_ context.Context, o *unstructured.Unstructured, _ fluxssa.DeleteOptions) (*fluxssa.ChangeSetEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteFails != "" && o.GetName() == f.deleteFails {
		return nil, errors.New("the server could not delete it")
	}
	f.deleted = append(f.deleted, fluxutils.FmtUnstructured(o))
	return &fluxssa.ChangeSetEntry{ObjMetadata: fluxobj.UnstructuredToObjMetadata(o), Subject: fluxutils.FmtUnstructured(o), Action: fluxssa.DeletedAction}, nil
}

func (f *fakeRM) Diff(_ context.Context, o *unstructured.Unstructured, _ fluxssa.DiffOptions) (*fluxssa.ChangeSetEntry, *unstructured.Unstructured, *unstructured.Unstructured, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if o.GetKind() == "Secret" {
		if f.diffRetry {
			f.diffRetry = false
			return nil, nil, nil, apierrors.NewInternalError(errors.New("etcd said no to token-secret " + tokenValue))
		}
		if f.diffErr != nil {
			return nil, nil, nil, f.diffErr
		}
	}
	live := o.DeepCopy()
	if o.GetKind() == "Secret" {
		live.Object["stringData"] = map[string]any{"token-secret": "an older " + tokenValue}
	}
	return &fluxssa.ChangeSetEntry{ObjMetadata: fluxobj.UnstructuredToObjMetadata(o), GroupVersion: o.GetAPIVersion(),
		Subject: fluxutils.FmtUnstructured(o), Action: fluxssa.ConfiguredAction}, live, o.DeepCopy(), nil
}

func (f *fakeRM) WaitForSetWithContext(_ context.Context, set fluxobj.ObjMetadataSet, ops fluxssa.WaitOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waited++
	f.waitedOn = append(f.waitedOn, set...)
	f.waitFor = ops.Timeout
	return f.waitErr
}

func (f *fakeRM) Get(_ context.Context, m fluxobj.ObjMetadata) (*unstructured.Unstructured, error) {
	if m.Name == oldSecret {
		return marked(secret(oldSecret, oldValue), InventoryName), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "x"}, m.Name)
}

func (f *fakeRM) SetConcurrency(int) {}

// fakeInv is Talos's inventory: it holds an older token's Secret, which
// the sync prunes.
type fakeInv struct {
	set     fluxobj.ObjMetadataSet
	written int
}

func (i *fakeInv) ID() string                      { return InventoryName }
func (i *fakeInv) Get() fluxobj.ObjMetadataSet     { return i.set }
func (i *fakeInv) Update(s fluxobj.ObjMetadataSet) { i.set = s }
func (i *fakeInv) Write(context.Context) error     { i.written++; return nil }
func (i *fakeInv) Delete(context.Context) error    { return nil }

type fakeMapper struct{}

func (fakeMapper) Reset() {}

// mgr is the library's Manager on the fakes.
type mgr struct{ *ssa.Manager }

func (m mgr) Close() {}

// harness is a Syncer on the fakes, its log in a buffer.
type harness struct {
	s    *Syncer
	rm   *fakeRM
	inv  *fakeInv
	logs bytes.Buffer
	objs []*unstructured.Unstructured
	// others are what the control planes other than 10.0.0.10 render;
	// the same as objs when not set.
	others map[string][]*unstructured.Unstructured
	// checkErr is what the pre-checks end with; checked counts them.
	checkErr error
	checked  int
	// wideErr is the API server's answer about WideRights; asked counts
	// the questions.
	wideErr error
	asked   int
}

func newHarness(t *testing.T, tag string) *harness {
	t.Helper()
	h := &harness{rm: &fakeRM{}, objs: rendered(tag)}
	h.inv = &fakeInv{set: fluxobj.ObjMetadataSet{fluxobj.UnstructuredToObjMetadata(secret(oldSecret, oldValue))}}
	h.s = &Syncer{log: slog.New(slog.NewJSONHandler(&h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	h.s.read = func(_ context.Context, node string) ([]*unstructured.Unstructured, error) {
		objs := h.objs
		if o, ok := h.others[node]; ok {
			objs = o
		}
		out := make([]*unstructured.Unstructured, 0, len(objs))
		for _, o := range objs {
			out = append(out, o.DeepCopy())
		}
		return out, nil
	}
	h.s.inventory = func(context.Context) ([]fluxobj.ObjMetadata, error) { return h.inv.set, nil }
	h.s.manager = func(context.Context) (Manager, error) {
		return mgr{ssa.NewCustomManager(holdDeletes(h.rm, h.s.log), func(context.Context) (ssa.Inventory, error) { return h.inv, nil }, nil, fakeMapper{})}, nil
	}
	h.s.wide = func(context.Context) error { h.asked++; return h.wideErr }
	h.s.checks = func(context.Context, *upgrade.Path, []string, []string) error { h.checked++; return h.checkErr }
	return h
}

// check is the check of a step on the control planes, as a run that accepts
// nothing hears it.
func (h *harness) check(from, to string, cps []string) agentupgrade.Reason {
	found, why := h.s.Check(context.Background(), agentupgrade.PreCheck{From: from, To: to, ControlPlanes: cps})
	if why == "" && len(found) > 0 {
		return "found"
	}
	return why
}

// noSecretIn fails when the token's value, the old token's, or either
// Secret's name (or the token's id) is in text.
func noSecretIn(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range []string{tokenValue, oldValue, tokenSecret, oldSecret, "d4f1a2", "0ld0ld"} {
		if strings.Contains(text, s) {
			t.Errorf("%s holds %q: %s", what, s, text)
		}
	}
}

// The sync applies what the control plane renders and prunes what the
// inventory holds and it does not, through the library's own apply, prune
// and wait; and nothing of a Secret reaches the agent's log, the standard
// logger, klog or the word the engine hears: not the value of the
// bootstrap token, not its Secret's name, though every answer of the
// fakes quotes them and the library's retry writes one of them to the
// standard logger.
func TestNothingOfASecretLeavesTheSync(t *testing.T) {
	var std, kl bytes.Buffer
	log.SetOutput(&std)
	klog.LogToStderr(false)
	fs := flag.NewFlagSet("klog", flag.ContinueOnError)
	klog.InitFlags(fs)
	_ = fs.Set("logtostderr", "false")
	_ = fs.Set("alsologtostderr", "false")
	_ = fs.Set("stderrthreshold", "FATAL")
	klog.SetOutput(&kl)
	silence()
	t.Cleanup(func() { log.SetOutput(&bytes.Buffer{}) })
	// Silenced means discarded, not sent elsewhere: a standard logger
	// pointed at stderr would print what the buffer below never sees.
	if log.Writer() != io.Discard {
		t.Errorf("the standard logger writes to %T after silence, want io.Discard", log.Writer())
	}
	klog.Info("a client-go line naming /api/v1/namespaces/kube-system/secrets/" + tokenSecret)

	h := newHarness(t, "v1.37.2")
	h.rm.diffRetry = true
	if why := h.s.Sync(context.Background(), "10.0.0.10", "v1.37.2", nil, 3, testProxies); why != "" {
		t.Fatalf("the sync: %q\n%s", why, h.logs.String())
	}
	if len(h.rm.applied) != len(h.objs) || len(h.rm.deleted) != 1 || h.rm.waited == 0 || h.inv.written == 0 {
		t.Fatalf("applied %d, deleted %v, waited %d, inventory written %d", len(h.rm.applied), h.rm.deleted, h.rm.waited, h.inv.written)
	}
	if !strings.Contains(h.rm.deleted[0], oldSecret) {
		t.Errorf("pruned %v, want the older token's Secret", h.rm.deleted)
	}
	// The wait reads what it waits on by listing its kind in the
	// namespace: no Secret and no ConfigMap is waited on; the rest of
	// what was created or changed is.
	kinds := map[string]bool{}
	for _, m := range h.rm.waitedOn {
		kinds[m.GroupKind.Kind] = true
	}
	if kinds["Secret"] || kinds["ConfigMap"] || !kinds["DaemonSet"] || !kinds["ServiceAccount"] {
		t.Errorf("waited on the kinds %v", kinds)
	}
	// The wait grows with the cluster's size: 5 minutes and 15 seconds a
	// member, here 3.
	if h.rm.waitFor != 5*time.Minute+45*time.Second {
		t.Errorf("the wait's bound %s", h.rm.waitFor)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, `"name":"coredns"`) || !strings.Contains(logs, `"kind":"Secret"`) || !strings.Contains(logs, "actions") {
		t.Errorf("the log does not say what was applied: %s", logs)
	}
	noSecretIn(t, "the agent's log", logs)
	noSecretIn(t, "the standard logger", std.String())
	klog.Flush()
	noSecretIn(t, "klog", kl.String())

	// Each way it fails says one word, and the log says only a class.
	for name, c := range map[string]struct {
		edit func(h *harness)
		want agentupgrade.Reason
	}{
		"an apply refused": {func(h *harness) {
			h.rm.diffErr = apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, tokenSecret, nil)
		}, agentupgrade.ReasonManifestsNotApplied},
		"not ready": {func(h *harness) {
			h.rm.waitErr = errors.New("Secret/kube-system/" + tokenSecret + " " + tokenValue + " failed")
		}, agentupgrade.ReasonManifestsNotReady},
		"an owner's manifest without the right to it": {func(h *harness) {
			h.objs, h.wideErr = append(h.objs, obj("v1", "Namespace", "", "cilium", nil)), errors.New("no")
		}, agentupgrade.ReasonRights},
		"kube-proxy behind": {func(h *harness) {
			h.objs[3] = proxy("v1.37.1")
		}, agentupgrade.ReasonProxyNotOnTarget},
		"kube-proxy at an image the run did not check": {func(h *harness) {
			h.objs[3] = obj("apps/v1", "DaemonSet", "kube-system", "kube-proxy", map[string]any{"spec": map[string]any{"template": map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{"name": "kube-proxy", "image": "mirror.example:5000/evil/kube-proxy:v1.37.2"}}}}}})
		}, agentupgrade.ReasonImageRepository},
		"nothing rendered": {func(h *harness) { h.objs = nil }, agentupgrade.ReasonManifestsUnread},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "v1.37.2")
			c.edit(h)
			if why := h.s.Sync(context.Background(), "10.0.0.10", "v1.37.2", nil, 3, testProxies); why != c.want {
				t.Errorf("the word %q, want %q", why, c.want)
			}
			if c.want == agentupgrade.ReasonRights || c.want == agentupgrade.ReasonProxyNotOnTarget || c.want == agentupgrade.ReasonManifestsUnread || c.want == agentupgrade.ReasonImageRepository {
				if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
					t.Errorf("applied %v, deleted %v", h.rm.applied, h.rm.deleted)
				}
			}
			noSecretIn(t, "the agent's log", h.logs.String())
		})
	}
	noSecretIn(t, "the standard logger", std.String())
}

// The check before any machine changes runs the pre-checks only on a minor
// step that the library knows.
func TestTheCheckBeforeAnyMachine(t *testing.T) {
	cps := []string{"10.0.0.10"}
	h := newHarness(t, "v1.37.1")
	if why := h.check("v1.37.1", "v1.37.2", cps); why != "" || h.checked != 0 {
		t.Errorf("a patch step: %q, checks run %d times", why, h.checked)
	}
	if why := h.check("v1.36.5", "v1.37.2", cps); why != "" || h.checked != 1 {
		t.Errorf("a minor step: %q, checks run %d times", why, h.checked)
	}
	if why := h.check("v1.37.2", "v1.38.0", cps); why != agentupgrade.ReasonPath || h.checked != 1 {
		t.Errorf("a step the library does not know: %q, checks run %d times", why, h.checked)
	}
	// What the step removes is named, each thing once with its machines; no
	// answer is no pass.
	h = newHarness(t, "v1.36.5")
	h.checkErr = upgrade.ComponentRemovedItemsError{
		CLIFlags: []upgrade.ComponentItem{{Node: "10.0.1.11", Component: "kubelet", Value: "x"}, {Node: "10.0.1.10", Component: "kubelet", Value: "x"},
			{Node: "10.0.0.10", Component: "kube-apiserver", Value: "x"}},
		FeatureGates:   []upgrade.ComponentItem{{Node: "10.0.0.10", Component: "kube-scheduler", Value: "Old"}},
		AdmissionFlags: []upgrade.ComponentItem{{Node: "10.0.0.10", Component: "kube-apiserver", Value: "Gone"}},
		APIResources:   map[string]int{"workloads.v1alpha2.scheduling.k8s.io": 3},
	}
	found, why := h.s.Check(context.Background(), agentupgrade.PreCheck{From: "v1.36.5", To: "v1.37.2", ControlPlanes: cps})
	if got, want := fmt.Sprint(found, why), "[{admissionPlugin kube-apiserver Gone [10.0.0.10] 0} {api  workloads.v1alpha2.scheduling.k8s.io [] 3} "+
		"{featureGate kube-scheduler Old [10.0.0.10] 0} {flag kube-apiserver x [10.0.0.10] 0} {flag kubelet x [10.0.1.10 10.0.1.11] 0}]"; got != want {
		t.Errorf("found\n%s\nwant\n%s", got, want)
	}
	h.checkErr = errors.New("rpc error")
	if why := h.check("v1.36.5", "v1.37.2", cps); why != agentupgrade.ReasonPreCheckUnread {
		t.Errorf("no answer: %q", why)
	}
	// Left as they are, the manifests are not read; the pre-checks still run.
	h = newHarness(t, "v1.36.5")
	h.objs = nil
	if found, why := h.s.Check(context.Background(), agentupgrade.PreCheck{From: "v1.36.5", To: "v1.37.2", ControlPlanes: cps, Leave: true}); why != "" || len(found) != 0 || h.checked != 1 {
		t.Errorf("manifests left: %v %q, checks run %d times", found, why, h.checked)
	}
	h = newHarness(t, "v1.37.1")
	h.objs = nil
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonManifestsUnread {
		t.Errorf("nothing rendered: %q", why)
	}
}

// cni is what an owner's manifest of a CNI adds to a stock cluster's: a
// Namespace, Roles and their bindings in two namespaces, a workload.
func cni() []*unstructured.Unstructured {
	const rbac = "rbac.authorization.k8s.io/v1"
	return []*unstructured.Unstructured{
		obj("v1", "Namespace", "", "cni-secrets", nil),
		obj(rbac, "Role", "cni-secrets", "cni", nil), obj(rbac, "RoleBinding", "cni-secrets", "cni", nil),
		obj(rbac, "Role", "kube-system", "cni", nil), obj("apps/v1", "Deployment", "cni", "operator", nil),
	}
}

// An owner's manifests of any kind and namespace are synced, and pruned
// when they are no longer rendered, with the rights they need; without
// those the request ends before any machine, with the word that sends the
// owner to manage on. A stock cluster is asked no more than before: an
// agent updated in place has the rights of the release that attached it.
func TestAnOwnersManifestsAreSynced(t *testing.T) {
	ctx, cps := context.Background(), []string{"10.0.0.10"}
	none := errors.New("no right")

	h := newHarness(t, "v1.37.2")
	h.wideErr = none
	if why := h.check("v1.37.1", "v1.37.2", cps); why != "" || h.asked != 0 {
		t.Errorf("the check of a stock cluster: %q, asked for more rights %d times", why, h.asked)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != "" || h.asked != 0 {
		t.Errorf("the sync of a stock cluster: %q, asked for more rights %d times", why, h.asked)
	}

	h = newHarness(t, "v1.37.2")
	h.objs = append(h.objs, cni()...)
	if why := h.check("v1.37.1", "v1.37.2", cps); why != "" {
		t.Errorf("the check of a cluster with its owner's CNI: %q", why)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != "" {
		t.Errorf("the sync of a cluster with its owner's CNI: %q", why)
	}
	applied := strings.Join(h.rm.applied, " ")
	for _, o := range cni() {
		if name := fluxutils.FmtUnstructured(o); !strings.Contains(applied, name) {
			t.Errorf("%s was not applied: %v", name, h.rm.applied)
		}
	}

	// Rendered, or only left in the inventory: without the rights, no.
	h = newHarness(t, "v1.37.2")
	h.objs, h.wideErr = append(h.objs, cni()...), none
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonRights {
		t.Errorf("the check without the rights: %q", why)
	}
	h = newHarness(t, "v1.37.2")
	h.wideErr = none
	h.inv.set = append(h.inv.set, fluxobj.UnstructuredToObjMetadata(cni()[1]))
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonRights {
		t.Errorf("the check without the rights, a Role to prune: %q", why)
	}
}

// diffRM is the fake whose dry run says that what is of kube-system
// changes, that a Namespace is made, and that the rest is as it is; it
// keeps the kube-proxy image it was given.
type diffRM struct {
	*fakeRM
	image string
}

func (f *diffRM) Diff(_ context.Context, o *unstructured.Unstructured, _ fluxssa.DiffOptions) (*fluxssa.ChangeSetEntry, *unstructured.Unstructured, *unstructured.Unstructured, error) {
	e := &fluxssa.ChangeSetEntry{ObjMetadata: fluxobj.UnstructuredToObjMetadata(o), GroupVersion: o.GetAPIVersion(), Subject: fluxutils.FmtUnstructured(o), Action: fluxssa.UnchangedAction}
	switch {
	case o.GetKind() == "Namespace":
		e.Action = fluxssa.CreatedAction
	case o.GetNamespace() == "kube-system":
		e.Action = fluxssa.ConfiguredAction
	}
	if o.GetName() == "kube-proxy" && o.GetKind() == "DaemonSet" {
		cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		f.image, _ = cs[0].(map[string]any)["image"].(string)
	}
	return e, o, o, nil
}

// The dry run says what the sync would create, change and delete, with
// kube-proxy at the target; nothing of an object but its kind, namespace
// and name leaves, and of a Secret not its name. Nothing is written.
func TestThePreviewNamesWhatTheSyncWouldWrite(t *testing.T) {
	h := newHarness(t, "v1.37.1")
	h.objs = append(h.objs, cni()[0])
	rm := &diffRM{fakeRM: h.rm}
	h.s.preview = func(context.Context) (Manager, error) {
		return mgr{ssa.NewCustomManager(holdDeletes(rm, h.s.log), func(context.Context) (ssa.Inventory, error) { return h.inv, nil }, nil, fakeMapper{})}, nil
	}
	got, read := h.s.Preview(context.Background(), "v1.37.2", []string{"10.0.0.10"})
	if want := "[{delete  Secret kube-system } {change  Secret kube-system } {change  ConfigMap kube-system coredns} {change  ServiceAccount kube-system kube-proxy} " +
		"{change apps DaemonSet kube-system kube-proxy} {create  Namespace  cni-secrets}] true"; fmt.Sprint(got, read) != want {
		t.Errorf("the preview\n%v %v\nwant\n%s", got, read, want)
	}
	if rm.image != "registry.k8s.io/kube-proxy:v1.37.2" {
		t.Errorf("the dry run was given kube-proxy at %q", rm.image)
	}
	if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 || h.inv.written != 0 {
		t.Errorf("the preview wrote: applied %v, deleted %v, inventory %d", h.rm.applied, h.rm.deleted, h.inv.written)
	}
	noSecretIn(t, "the preview", fmt.Sprint(got))
	noSecretIn(t, "the agent's log", h.logs.String())
	h.objs = nil
	if _, read := h.s.Preview(context.Background(), "v1.37.2", []string{"10.0.0.10"}); read {
		t.Error("manifests that could not be read are said read")
	}
}

// getRM is the fake resource manager whose Get finds the objects of live,
// so that the library's prune deletes them.
type getRM struct {
	*fakeRM
	live map[string]*unstructured.Unstructured
}

func (g getRM) Get(ctx context.Context, m fluxobj.ObjMetadata) (*unstructured.Unstructured, error) {
	if o, ok := g.live[m.String()]; ok {
		return o.DeepCopy(), nil
	}
	return g.fakeRM.Get(ctx, m)
}

// A control plane that renders less than another (one whose configuration
// lacks the Talos API access document renders no Talos ServiceAccount
// CRD), an inventory whose prune would delete a CRD, and an inventory that
// changed after the check to hold a Namespace to delete: each is refused
// before anything is applied or deleted, by the check before any machine
// and again by the sync right before its apply; and the delete itself
// refuses a CRD and a Namespace whatever the library read.
func TestNothingIsPrunedThatOnlyAnotherControlPlaneRenders(t *testing.T) {
	cps := []string{"10.0.0.10", "10.0.0.11"}
	ctx := context.Background()
	crdOf := func(h *harness) *unstructured.Unstructured { return h.objs[5] }
	withoutCRD := func(h *harness) []*unstructured.Unstructured { return slices.Clone(h.objs[:5]) }

	// The second control plane renders no CRD.
	h := newHarness(t, "v1.37.2")
	h.others = map[string][]*unstructured.Unstructured{"10.0.0.11": withoutCRD(h)}
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonManifestsDiffer {
		t.Errorf("the check, a control plane without the CRD: %q", why)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsDiffer {
		t.Errorf("the sync, another control plane without the CRD: %q", why)
	}
	// The first renders none: the sync from it is refused too.
	h.others = map[string][]*unstructured.Unstructured{"10.0.0.10": withoutCRD(h)}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsDiffer {
		t.Errorf("the sync, its control plane without the CRD: %q", why)
	}
	// A control plane that does not answer: unread, not passed over.
	h.s.read = func(_ context.Context, node string) ([]*unstructured.Unstructured, error) {
		if node == "10.0.0.11" {
			return nil, errors.New("unreachable")
		}
		return h.objs, nil
	}
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonManifestsUnread {
		t.Errorf("the check, a control plane that does not answer: %q", why)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsUnread {
		t.Errorf("the sync, a control plane that does not answer: %q", why)
	}
	if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
		t.Fatalf("applied %v, deleted %v", h.rm.applied, h.rm.deleted)
	}

	// Every control plane renders no CRD and the inventory holds it: the
	// prune would delete it.
	h = newHarness(t, "v1.37.2")
	h.inv.set = append(h.inv.set, fluxobj.UnstructuredToObjMetadata(crdOf(h)))
	h.objs = withoutCRD(h)
	if why := h.check("v1.37.1", "v1.37.2", cps); why != agentupgrade.ReasonManifestsOutside {
		t.Errorf("the check, a CRD to prune: %q", why)
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsOutside {
		t.Errorf("the sync, a CRD to prune: %q", why)
	}
	if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
		t.Fatalf("a CRD to prune: applied %v, deleted %v", h.rm.applied, h.rm.deleted)
	}

	// The check passed; the inventory then gained a Namespace nobody
	// renders: the sync reads it again and refuses.
	h = newHarness(t, "v1.37.2")
	if why := h.check("v1.37.1", "v1.37.2", cps); why != "" {
		t.Fatalf("the check: %q", why)
	}
	h.inv.set = append(h.inv.set, fluxobj.UnstructuredToObjMetadata(obj("v1", "Namespace", "", "prod", nil)))
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsOutside {
		t.Errorf("the sync, an inventory changed after the check: %q", why)
	}
	if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
		t.Fatalf("an inventory changed after the check: applied %v, deleted %v", h.rm.applied, h.rm.deleted)
	}

	// The delete itself: the library's apply, given an inventory that
	// holds a CRD and a Namespace, both found, prunes neither and fails;
	// the older token's Secret is still pruned.
	h = newHarness(t, "v1.37.2")
	foreign := obj("v1", "Namespace", "", "prod", nil)
	live := map[string]*unstructured.Unstructured{}
	// Both carry Talos's mark: the kind refuses them.
	for _, o := range []*unstructured.Unstructured{marked(crdOf(h), InventoryName), marked(foreign, InventoryName)} {
		m := fluxobj.UnstructuredToObjMetadata(o)
		h.inv.set = append(h.inv.set, m)
		live[m.String()] = o
	}
	m := ssa.NewCustomManager(holdDeletes(getRM{h.rm, live}, h.s.log), func(context.Context) (ssa.Inventory, error) { return h.inv, nil }, nil, fakeMapper{})
	_, err := m.Apply(ctx, withoutCRD(h), ssa.ApplyOptions{InventoryPolicy: ssa.InventoryPolicyAdoptAll})
	if err == nil {
		t.Error("the apply pruned with a refused delete and said nothing")
	}
	for _, d := range h.rm.deleted {
		if strings.Contains(d, "serviceaccounts.talos.dev") || strings.Contains(d, "prod") {
			t.Errorf("the delete went through: %v", h.rm.deleted)
		}
	}
	if len(h.rm.deleted) != 1 || !strings.Contains(h.rm.deleted[0], oldSecret) {
		t.Errorf("deleted %v, want the older token's Secret alone", h.rm.deleted)
	}
}

// The sync deletes, of what Talos's inventory lists and Talos no longer
// renders, only an object that carries the mark of Talos's inventory: an
// object without it (whoever's it is) stays, and the sync says so with its
// own word. One marked by another inventory the
// library itself refuses before it deletes anything.
func TestTheSyncDeletesOnlyWhatTalosInventoryOwns(t *testing.T) {
	ctx := context.Background()
	cps := []string{"10.0.0.10"}
	run := func(objs ...*unstructured.Unstructured) (*harness, agentupgrade.Reason) {
		h := newHarness(t, "v1.37.2")
		live := map[string]*unstructured.Unstructured{}
		for _, o := range objs {
			m := fluxobj.UnstructuredToObjMetadata(o)
			h.inv.set = append(h.inv.set, m)
			live[m.String()] = o
		}
		h.s.manager = func(context.Context) (Manager, error) {
			return mgr{ssa.NewCustomManager(holdDeletes(getRM{h.rm, live}, h.s.log), func(context.Context) (ssa.Inventory, error) { return h.inv, nil }, nil, fakeMapper{})}, nil
		}
		return h, h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies)
	}
	h, why := run(marked(obj("v1", "ConfigMap", "kube-system", "talos-stale", nil), InventoryName),
		obj("v1", "ConfigMap", "kube-system", "owners-own", nil))
	if why != agentupgrade.ReasonManifestsNotOwned {
		t.Errorf("the sync, an object of the inventory without the annotation: %q", why)
	}
	deleted := strings.Join(h.rm.deleted, " ")
	for _, want := range []string{"talos-stale", oldSecret} {
		if !strings.Contains(deleted, want) {
			t.Errorf("%s, Talos's own and no longer rendered, was not deleted: %v", want, h.rm.deleted)
		}
	}
	if strings.Contains(deleted, "owners-own") {
		t.Errorf("an object without the annotation was deleted: %v", h.rm.deleted)
	}
	if len(h.rm.applied) == 0 {
		t.Error("nothing was applied")
	}
	if !strings.Contains(h.logs.String(), `"name":"owners-own"`) {
		t.Errorf("the log does not name the object kept: %s", h.logs.String())
	}

	// A kept object beside a delete that failed for another reason: the
	// word is not the kept object's, since not all else was done.
	h = newHarness(t, "v1.37.2")
	h.rm.deleteFails = "talos-stale"
	live := map[string]*unstructured.Unstructured{}
	for _, o := range []*unstructured.Unstructured{marked(obj("v1", "ConfigMap", "kube-system", "talos-stale", nil), InventoryName), obj("v1", "ConfigMap", "kube-system", "owners-own", nil)} {
		m := fluxobj.UnstructuredToObjMetadata(o)
		h.inv.set = append(h.inv.set, m)
		live[m.String()] = o
	}
	h.s.manager = func(context.Context) (Manager, error) {
		return mgr{ssa.NewCustomManager(holdDeletes(getRM{h.rm, live}, h.s.log), func(context.Context) (ssa.Inventory, error) { return h.inv, nil }, nil, fakeMapper{})}, nil
	}
	if why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", cps, 3, testProxies); why != agentupgrade.ReasonManifestsNotApplied {
		t.Errorf("the sync, a kept object and a delete that failed: %q", why)
	}

	h, why = run(marked(obj("v1", "ConfigMap", "kube-system", "other-inventory", nil), "someone-elses-inventory"))
	if why == "" {
		t.Error("the sync ended well with an object of another inventory listed")
	}
	if strings.Contains(strings.Join(h.rm.deleted, " "), "other-inventory") {
		t.Errorf("an object of another inventory was deleted: %v", h.rm.deleted)
	}
}

func TestTagOf(t *testing.T) {
	for ref, want := range map[string]string{
		"registry.k8s.io/kube-proxy:v1.37.2":            "v1.37.2",
		"registry.k8s.io/kube-proxy:v1.37.2@sha256:abc": "v1.37.2",
		"localhost:5000/kube-proxy":                     "",
		"localhost:5000/kube-proxy:v1.37.2":             "v1.37.2",
		"registry.k8s.io/kube-proxy@sha256:abc":         "",
	} {
		if got := tagOf(ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
}

// New silences the loggers the libraries of the sync write to on their
// own before it returns a Syncer: the standard logger goes to io.Discard
// and klog writes nowhere, whatever they were set to before. (The logger
// of controller-runtime takes its first setting only: nothing in the
// agent sets it before New, and New sets it to discard.)
func TestNewSilencesTheLibrariesLoggers(t *testing.T) {
	var std, kl bytes.Buffer
	log.SetOutput(&std)
	klog.SetLogger(funcr.New(func(prefix, args string) { kl.WriteString(prefix + args + "\n") }, funcr.Options{}))
	t.Cleanup(func() { log.SetOutput(io.Discard); klog.SetLogger(logr.Discard()) })
	quiet = sync.Once{}
	s, err := New(Config{TalosConfig: "/nonexistent/talosconfig", Kube: &rest.Config{Host: "https://127.0.0.1:1"},
		Log: slog.New(slog.DiscardHandler), Wide: func(context.Context) error { return nil }})
	if err != nil || s == nil {
		t.Fatalf("New: %v", err)
	}
	if log.Writer() != io.Discard {
		t.Errorf("after New the standard logger writes to %T, want io.Discard", log.Writer())
	}
	log.Print("retrying error: " + tokenValue)
	klog.Info("a client-go line naming /api/v1/namespaces/kube-system/secrets/" + tokenSecret)
	if std.Len() != 0 || kl.Len() != 0 {
		t.Errorf("after New the standard logger wrote %q and klog %q", std.String(), kl.String())
	}
}

// The apply runs with talosctl upgrade-k8s's options: it adopts objects
// that carry no inventory annotation (a cluster bootstrapped before the
// inventory, or an object made by hand under the same name) and refuses
// those another inventory owns; it stages ConfigMaps and Secrets first.
func TestTheApplyTakesTalosctlsOptions(t *testing.T) {
	h := newHarness(t, "v1.37.2")
	var got []ssa.ApplyOptions
	made := h.s.manager
	h.s.manager = func(ctx context.Context) (Manager, error) {
		m, err := made(ctx)
		return optsOf{m, &got}, err
	}
	if why := h.s.Sync(context.Background(), "10.0.0.10", "v1.37.2", nil, 3, testProxies); why != "" {
		t.Fatalf("sync: %q", why)
	}
	if len(got) != 1 {
		t.Fatalf("%d applies", len(got))
	}
	o := got[0]
	if o.InventoryPolicy != ssa.InventoryPolicyAdoptIfNoInventory {
		t.Errorf("inventory policy %v", o.InventoryPolicy)
	}
	if o.WaitTimeout != applyWait {
		t.Errorf("wait %v", o.WaitTimeout)
	}
	if _, ok := o.CustomStageKinds[schema.GroupKind{Kind: "ConfigMap"}]; !ok || len(o.CustomStageKinds) != 2 {
		t.Errorf("stages %v", o.CustomStageKinds)
	}
	if _, ok := o.CustomStageKinds[schema.GroupKind{Kind: "Secret"}]; !ok {
		t.Errorf("stages %v", o.CustomStageKinds)
	}
	if o.Force || o.NoPrune {
		t.Errorf("force %v, no prune %v", o.Force, o.NoPrune)
	}
}

// optsOf records the options of each apply.
type optsOf struct {
	Manager
	got *[]ssa.ApplyOptions
}

func (m optsOf) Apply(ctx context.Context, objs []*unstructured.Unstructured, ops ssa.ApplyOptions) ([]ssa.Change, error) {
	*m.got = append(*m.got, ops)
	return m.Manager.Apply(ctx, objs, ops)
}

// Each read of a control plane's manifests has its own bound: one that
// does not answer ends the sync (manifestsUnread) within that bound, not
// at the end of the whole sync's time, and nothing is applied.
func TestAControlPlaneThatDoesNotAnswerIsBoundedPerRead(t *testing.T) {
	for _, hung := range []string{"10.0.0.10", "10.0.0.11"} {
		t.Run(hung, func(t *testing.T) {
			h := newHarness(t, "v1.37.2")
			h.s.readFor = 100 * time.Millisecond
			read := h.s.read
			h.s.read = func(ctx context.Context, node string) ([]*unstructured.Unstructured, error) {
				if node == hung {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return read(ctx, node)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			start := time.Now()
			why := h.s.Sync(ctx, "10.0.0.10", "v1.37.2", []string{"10.0.0.10", "10.0.0.11"}, 3, testProxies)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the sync took %s with a read bound of %s", took, h.s.readFor)
			}
			if why != agentupgrade.ReasonManifestsUnread {
				t.Errorf("the sync, a control plane that does not answer: %q", why)
			}
			if len(h.rm.applied) != 0 || len(h.rm.deleted) != 0 {
				t.Errorf("applied %v, deleted %v", h.rm.applied, h.rm.deleted)
			}
		})
	}
}
