package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Attach never creates the manage mode's ClusterRole or ClusterRoleBinding:
// an attached cluster in the observe mode holds of no namespace only the
// agent's right to list Nodes (Outside).
func TestAttachCreatesNothingOfNoNamespace(t *testing.T) {
	f, _, _, _ := attached(t, "v1.14.5")
	if k := f.clusterKinds(); k != "" {
		t.Errorf("after attach, of no namespace: %q", k)
	}
	nodes := 0
	for _, m := range f.mutations {
		if strings.Contains(m, NodesRBAC) {
			nodes++
			continue
		}
		if strings.Contains(m, "Cluster") || strings.Contains(m, ManageRBAC) {
			t.Errorf("attach changed %s", m)
		}
	}
	if nodes != 2 {
		t.Errorf("attach applied %d objects named %s, want its ClusterRole and ClusterRoleBinding", nodes, NodesRBAC)
	}
}

// Detach removes the manage mode's ClusterRole and ClusterRoleBinding by
// their names, also when the namespace is gone already and minosd with it,
// and leaves one that does not carry attach's mark.
func TestDetachRemovesTheManageClusterRole(t *testing.T) {
	t.Run("with the namespace gone", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		ownerSwitchesToManage(f)
		f.nsExists, f.entries, f.record = false, nil, ""
		out, err := detachPrinted(t, a)
		var left *ConfigLeftError
		if err != nil && !errors.As(err, &left) {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if k := f.clusterKinds(); k != "" {
			t.Errorf("left of no namespace: %q\n%s", k, out)
		}
		for _, o := range ClusterWide {
			if !strings.Contains(out, "removed "+o.ref()+"\n") {
				t.Errorf("detach does not say it removed %s:\n%s", o.ref(), out)
			}
		}
	})
	t.Run("one without the mark is left", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		ownerSwitchesToManage(f)
		for i := range f.clusterObjs {
			if f.clusterObjs[i].Kind == "ClusterRole" {
				// A map of its own: the helper shares one between objects.
				f.clusterObjs[i].Labels = map[string]string{"app.kubernetes.io/name": AgentName}
			}
		}
		out, err := detachPrinted(t, a)
		if err != nil {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if k := f.clusterKinds(); k != "ClusterRole" {
			t.Errorf("of no namespace after detach: %q, want the unmarked ClusterRole alone", k)
		}
		if !strings.Contains(out, "left: ClusterRole.rbac.authorization.k8s.io "+ManageRBAC+" (it has attach's name, not attach's mark") {
			t.Errorf("detach does not say it leaves the unmarked ClusterRole:\n%s", out)
		}
	})
	t.Run("an observe cluster leaves nothing to do", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.mutations = nil
		out, err := detachPrinted(t, a)
		if err != nil {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		for _, m := range f.mutations {
			if strings.Contains(m, NodesRBAC) {
				// The agent's own right to list Nodes goes with the agent.
				continue
			}
			if strings.Contains(m, "Cluster") || strings.Contains(m, ManageRBAC) {
				t.Errorf("detach changed %s", m)
			}
		}
		if !strings.Contains(out, "nothing: no ClusterRole or ClusterRoleBinding "+ManageRBAC+", and no Role or RoleBinding "+OutsideNamespace+"/"+ManageRBAC+", of attach's is in the cluster") {
			t.Errorf("the plan does not say there is nothing of no namespace:\n%s", out)
		}
	})
	t.Run("a namespace that is not attach's: nothing is touched", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		ownerSwitchesToManage(f)
		f.nsLabeled = false
		f.mutations = nil
		_, _ = detachPrinted(t, a)
		for _, m := range f.mutations {
			if strings.Contains(m, "Cluster") || strings.Contains(m, ManageRBAC) {
				t.Errorf("detach changed %s although the namespace is not attach's", m)
			}
		}
		if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding Role RoleBinding" {
			t.Errorf("of no namespace: %q", k)
		}
	})
	t.Run("a delete that is refused is said, with the commands", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		ownerSwitchesToManage(f)
		f.refuseDelete = map[string]bool{"cluster/ClusterRole": true}
		out, err := detachPrinted(t, a)
		var left *ClusterWideLeftError
		if !errors.As(err, &left) || len(left.Objects) != 1 || left.Objects[0].Kind != "ClusterRole" {
			t.Fatalf("detach with the ClusterRole's delete refused: %v\n%s", err, out)
		}
		by := left.ByHand()
		if !strings.Contains(by, "delete clusterroles.v1.rbac.authorization.k8s.io --selector="+LabelManagedBy+"="+ManagedBy+" --field-selector=metadata.name="+ManageRBAC) || strings.Contains(by, "--namespace") {
			t.Errorf("the commands by hand:\n%s", by)
		}
		if k := f.clusterKinds(); k != "ClusterRole" {
			t.Errorf("of no namespace: %q, want the ClusterRole whose delete was refused", k)
		}
	})
}

// Manage off that cannot delete the ClusterRole stops before the agent's
// Deployment: the agent stays in the manage mode, and the error says to
// run it again.
func TestManageOffStopsWhenTheClusterRoleStays(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	a.Confirm = func(*ChangePlan) error { return nil }
	var out bytes.Buffer
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &out); err != nil {
		t.Fatalf("on: %v\n%s", err, out.String())
	}
	f.refuseDelete = map[string]bool{"cluster/ClusterRoleBinding": true}
	err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &out)
	if err == nil || !strings.Contains(err.Error(), "deleting ClusterRoleBinding.rbac.authorization.k8s.io "+ManageRBAC) || !strings.Contains(err.Error(), "Run \"minosctl manage off\" again") {
		t.Fatalf("off with the binding's delete refused: %v", err)
	}
	if agent, rerr := a.readRunningAgent(context.Background()); rerr != nil || !agent.manage {
		t.Errorf("the Deployment was switched although the ClusterRoleBinding stays: %+v %v", agent, rerr)
	}
}

// The label goes while detach is at work, on a cluster in the manage mode:
// the ClusterRole and its binding are not touched after that, and the
// report and the way out name them.
func TestALabelLostMidRunLeavesTheClusterRoleAndSaysSo(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The manage mode's rights go right after the agent's Deployment:
	// the label goes while the Deployment is being deleted.
	a.Runner = &during{fakeCluster: f, before: "delete deployments.v1.apps " + AgentName + " ", do: func() { f.nsLabeled = false }}
	var out bytes.Buffer
	err = a.Detach(context.Background(), plan, &out)
	if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding Role RoleBinding" {
		t.Errorf("the label went mid-run, and of no namespace is left %q (err %v)", k, err)
	}
	i := strings.Index(out.String(), "STOPPED")
	if i < 0 {
		t.Fatalf("detach did not stop:\n%s", out.String())
	}
	for _, o := range ClusterWide {
		if !strings.Contains(out.String()[i:], "    "+o.ref()+"\n") {
			t.Errorf("the report after the stop does not name %s:\n%s", o.ref(), out.String()[i:])
		}
	}
	var kept *NamespaceLeftError
	if !errors.As(err, &kept) || !strings.Contains(kept.WayOut(), "delete clusterrolebindings.v1.rbac.authorization.k8s.io,clusterroles.v1.rbac.authorization.k8s.io --selector="+LabelManagedBy+"="+ManagedBy+" --field-selector=metadata.name="+ManageRBAC) ||
		!strings.Contains(kept.WayOut(), "--namespace "+OutsideNamespace+" delete rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io --selector="+LabelManagedBy+"="+ManagedBy+" --field-selector=metadata.name="+ManageRBAC) {
		t.Errorf("the way out does not say how to delete the ClusterRole: %v", err)
	}
}

// The label of attach is read again right before each delete outside the
// namespace: where it is gone, the object stays.
func TestNoObjectOfTheClusterGoesWithoutAttachsLabel(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	before := f.clusterKinds()
	there, err := a.readClusterWide(context.Background())
	if err != nil || len(there) != len(ClusterWide) {
		t.Fatalf("%d objects of attach outside its namespace, want %d: %v", len(there), len(ClusterWide), err)
	}
	f.nsLabeled = false
	for _, o := range there {
		var not *notAttachsNow
		if err := a.removeClusterWide(context.Background(), o); !errors.As(err, &not) {
			t.Errorf("%s: %v, want a refusal for the label that is gone", o.ref(), err)
		}
	}
	if now := f.clusterKinds(); now != before {
		t.Errorf("of no namespace %q, was %q", now, before)
	}
}

// Manage on applies and checks the roles before any binding: a ClusterRole
// that holds more than manage.yaml (one that aggregates others) is never
// bound, and what the run created is deleted again; what was there before
// is put back as it was, and the refusal says so.
func TestManageOnBindsNoRoleItDidNotCheck(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	marked := map[string]string{LabelManagedBy: ManagedBy}
	f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: ManageRBAC, PartOf: PartOf, Labels: marked, ClusterScoped: true,
		Body: map[string]any{"rules": []any{}, "aggregationRule": map[string]any{"clusterRoleSelectors": []any{map[string]any{"matchLabels": map[string]any{"rbac.example.com/aggregate-to-admin": "true"}}}}}})
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	a.Confirm = func(*ChangePlan) error { return nil }
	err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "differs at") || !strings.Contains(err.Error(), "put back as it was before: ClusterRole") {
		t.Fatalf("on over an aggregating ClusterRole: %v", err)
	}
	for _, e := range f.clusterObjs {
		if e.Kind == "ClusterRole" && (!reflect.DeepEqual(e.Body["rules"], []any{}) || e.Body["aggregationRule"] == nil) {
			t.Errorf("the aggregating ClusterRole is not as it was: %v", e.Body)
		}
	}
	if k := f.clusterKinds(); k != "ClusterRole" {
		t.Errorf("of no namespace after the refusal: %q, want the ClusterRole that was there, unbound", k)
	}
	if f.has("RoleBinding", ManageRBAC) || f.has("Role", ManageRBAC) {
		t.Error("the run's Role or RoleBinding stays after the refusal")
	}
	// Not even for a moment: no binding was applied.
	for _, m := range f.mutations {
		if strings.Contains(m, "Binding/"+ManageRBAC) && strings.HasPrefix(m, "apply ") {
			t.Errorf("a binding was applied before its role was checked: %s", m)
		}
	}
	if agent, rerr := a.readRunningAgent(context.Background()); rerr != nil || agent.manage {
		t.Errorf("the agent: %+v %v", agent, rerr)
	}
}

// Outside the manage mode the agent's account may not patch Nodes,
// evict Pods or create ClusterRoleBindings: manage off and attach ask the
// cluster, and refuse to end
// when something else grants it.
func TestNoDrainRightOutsideTheManageMode(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for _, right := range []string{"nodes", "pods/eviction", "clusterrolebindings", OutsideNamespace + "/secrets"} {
		t.Run("manage off, "+right, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			a.Confirm = func(*ChangePlan) error { return nil }
			if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			f.alsoMayCreate[right] = true
			err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "a right of the manage mode only") || !strings.Contains(err.Error(), "get clusterrolebindings.v1.rbac.authorization.k8s.io -o wide") ||
				!strings.Contains(err.Error(), "--namespace "+OutsideNamespace+" get rolebindings.v1.rbac.authorization.k8s.io -o wide") {
				t.Fatalf("off with a grant of someone else's: %v", err)
			}
			// The observe agent runs first; the grant is said loudly after.
			if agent, rerr := a.readRunningAgent(context.Background()); rerr != nil || agent.manage {
				t.Errorf("the manage Deployment still runs: %+v %v", agent, rerr)
			}
			if !strings.Contains(err.Error(), "The agent runs the observe image now") {
				t.Errorf("the refusal does not say the agent observes now: %v", err)
			}
		})
	}
	t.Run("attach", func(t *testing.T) {
		f := newFakeCluster(t, "v1.14.5")
		f.alsoMayCreate["pods/eviction"] = true
		a := f.access1()
		m, err := render(testParams(t, Line114), testNow)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "out")
		if err := m.Write(dir); err != nil {
			t.Fatal(err)
		}
		err = a.Apply(context.Background(), m, dir, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "may evict Pods") {
			t.Fatalf("attach with the eviction right granted: %v", err)
		}
		for _, p := range f.patched {
			t.Errorf("a machine was changed: %v", p)
		}
	})
}

// With the namespace gone (an earlier minosctl's detach) and the manage
// mode's ClusterRole left, attach and manage off name the ways that work:
// minosctl detach, or the kubectl delete.
func TestTheNamespaceGoneNamesTheWayOut(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	f.nsExists, f.entries, f.record = false, nil, ""
	dir := filepath.Join(t.TempDir(), "again")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	f.mutations = nil
	err := a.Apply(context.Background(), m, dir, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "minosctl detach") || strings.Contains(err.Error(), "Run \"minosctl manage off\"") {
		t.Errorf("attach: %v", err)
	}
	a.Confirm = func(*ChangePlan) error { return nil }
	err = a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "minosctl detach") || !strings.Contains(err.Error(), "delete clusterrolebindings.v1.rbac.authorization.k8s.io,clusterroles.v1.rbac.authorization.k8s.io --selector="+LabelManagedBy+"="+ManagedBy+" --field-selector=metadata.name="+ManageRBAC) || !strings.Contains(err.Error(), "--namespace minosd-system delete rolebindings.v1.rbac.authorization.k8s.io,roles.v1.rbac.authorization.k8s.io --selector=") {
		t.Errorf("manage off: %v", err)
	}
	for _, mu := range f.mutations {
		if !strings.HasPrefix(mu, "get ") {
			t.Errorf("changed: %s", mu)
		}
	}
}

// One of the names without attach's mark stops manage off, and the refusal
// gives the way back by hand.
func TestAForeignClusterRoleStopsManageOffWithTheWayBack(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: ManageRBAC, ClusterScoped: true})
	a.Confirm = func(*ChangePlan) error { return nil }
	err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "without attach's mark") || !strings.Contains(err.Error(), "The way back by hand") || !strings.Contains(err.Error(), "apply --server-side --field-manager=minosctl -f agent.yaml") {
		t.Errorf("off over a foreign binding: %v", err)
	}
}

// The undo of a failed manage on deletes only what this run created: an
// object there after the owner's yes stays, and so does one that lost
// attach's mark; the error says what was asked to be deleted and what
// stays, and that the agent stays in its mode.
func TestManageOnUndoesOnlyItsOwn(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	marked := map[string]string{LabelManagedBy: ManagedBy}
	// Made between the plan and the yes: not this run's.
	a.Confirm = func(*ChangePlan) error {
		f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: ManageRBAC, PartOf: PartOf, Labels: marked, ClusterScoped: true,
			Body: map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": ManageRBAC},
				"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace}}}})
		return nil
	}
	// The run fails as it applies the agent's Deployment; just before, the
	// RoleBinding it created loses attach's mark.
	a.Runner = &failApply{fakeCluster: f, holding: "kind: Deployment", first: func() {
		for i := range f.entries {
			if f.entries[i].Kind == "RoleBinding" && f.entries[i].Name == ManageRBAC {
				f.entries[i].Labels = map[string]string{"app.kubernetes.io/name": AgentName}
			}
		}
	}}
	err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "in the observe mode") || !strings.Contains(err.Error(), "asked to be deleted again") {
		t.Fatalf("on that fails at the Deployment: %v", err)
	}
	if f.has("Role", ManageRBAC) {
		t.Error("the run's Role stays")
	}
	if !f.has("RoleBinding", ManageRBAC) {
		t.Error("the RoleBinding without attach's mark was deleted")
	}
	if k := f.clusterKinds(); k != "ClusterRoleBinding" {
		t.Errorf("of no namespace: %q, want the binding made before the run alone", k)
	}
}

// A manage on that fails on an agent in the manage mode already says that
// the agent stays in the manage mode.
func TestAFailedManageOnSaysTheModeItStaysIn(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	a.Confirm = func(*ChangePlan) error { return nil }
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	a.Runner = &failApply{fakeCluster: f, holding: "kind: ClusterRoleBinding"}
	err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "the agent stays in the manage mode") || strings.Contains(err.Error(), "observe mode") {
		t.Errorf("on again, failing: %v", err)
	}
	if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding Role RoleBinding" {
		t.Errorf("what was there before the run was deleted: %q", k)
	}
}

// failApply fails the apply whose input holds a text, as the API server's
// refusal would.
type failApply struct {
	*fakeCluster
	holding string
	// first runs before the refusal.
	first func()
}

func (r *failApply) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if slices.Contains(args, "apply") && bytes.Contains(stdin, []byte(r.holding)) {
		if r.first != nil {
			r.first()
		}
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// swapApply replaces a text in what kubectl apply is given, as something
// in the cluster that rewrites the agent's Deployment does.
type swapApply struct {
	*fakeCluster
	from, to string
}

func (r *swapApply) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if slices.Contains(args, "apply") {
		stdin = bytes.ReplaceAll(stdin, []byte(r.from), []byte(r.to))
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// A switch whose Deployment, read back, is in the other mode is no
// success, and a manage on takes the rights back.
func TestTheSwitchReadsTheModeBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	f, a, _, _ := attached(t, "v1.14.5")
	a.Confirm = func(*ChangePlan) error { return nil }
	a.Runner = &swapApply{fakeCluster: f, from: "--mode=manage", to: "--mode=observe"}
	err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "read back it does not say so") {
		t.Errorf("manage on that left the observe mode: %v", err)
	}
	if k := f.clusterKinds(); k != "" || f.has("Role", ManageRBAC) || f.has("RoleBinding", ManageRBAC) {
		t.Errorf("the run's rights stay: %q", k)
	}
}

// A namespace that attach did not create is refused before anything is
// asked or changed, both ways.
func TestTheSwitchRefusesANamespaceWithoutAttachsLabel(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for _, manage := range []bool{true, false} {
		f, a, _, _ := attached(t, "v1.14.5")
		f.nsLabeled = false
		a.Confirm = func(*ChangePlan) error { t.Errorf("manage %v: a plan was shown", manage); return nil }
		err := a.SwitchMode(context.Background(), manage, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "does not carry the label") || !strings.Contains(err.Error(), "Nothing was changed") {
			t.Errorf("manage %v: %v", manage, err)
		}
	}
}

// A manage on whose Deployment is not applied takes back the rights it
// created: no account holds the manage mode's rights for an agent that
// observes. What was there before the run stays.
func TestAManageOnWhoseDeploymentFailsTakesItsRightsBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	t.Run("created by this run", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		a.Confirm = func(*ChangePlan) error { return nil }
		a.Runner = &failApply{fakeCluster: f, holding: "\nkind: Deployment\n"}
		err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "applying the agent's Deployment for the manage mode") || !strings.Contains(err.Error(), "asked to be deleted again") {
			t.Fatalf("on with the Deployment refused: %v", err)
		}
		saysTheAgent(t, err, "The agent's Deployment, read back, runs the image "+testImage+" in the observe mode, and its pod tolerates a control plane's taint")
		if k := f.clusterKinds(); k != "" {
			t.Errorf("outside the namespace after the refusal: %q", k)
		}
		if f.has("Role", ManageRBAC) || f.has("RoleBinding", ManageRBAC) {
			t.Error("the run's Role or RoleBinding stays")
		}
		if agent, rerr := a.readRunningAgent(context.Background()); rerr != nil || agent.manage {
			t.Errorf("the agent: %+v %v", agent, rerr)
		}
	})
	t.Run("there before the run", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		a.Confirm = func(*ChangePlan) error { return nil }
		if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		a.Runner = &failApply{fakeCluster: f, holding: "\nkind: Deployment\n"}
		err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "was there before this run") {
			t.Fatalf("on again with the Deployment refused: %v", err)
		}
		if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding Role RoleBinding" {
			t.Errorf("what was there before the run: %q", k)
		}
	})
}

// A manage on over a cluster already in the manage mode, whose ClusterRole
// holds fewer rules (an earlier minosctl's drain rules alone) and which has
// no Role in kube-system yet: when the Deployment fails, the ClusterRole is
// put back as it was, and the kube-system Role and RoleBinding this run
// created are deleted.
func TestAFailedManageOnPutsBackWhatItChanged(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	f, a, _, _ := attached(t, "v1.14.5")
	a.Confirm = func(*ChangePlan) error { return nil }
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	narrow := []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"nodes"}, "verbs": []any{"list", "patch"}}}
	var keep []obj
	for _, e := range f.clusterObjs {
		if e.InNamespace == OutsideNamespace {
			continue
		}
		if e.Kind == "ClusterRole" {
			e.Body = map[string]any{"rules": narrow}
		}
		keep = append(keep, e)
	}
	f.clusterObjs = keep
	a.Runner = &failApply{fakeCluster: f, holding: "\nkind: Deployment\n"}
	err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "put back as it was before: ClusterRole") {
		t.Fatalf("on again with the Deployment refused: %v", err)
	}
	// The earlier Deployment stays, in the manage mode, with the rights
	// put back: the error does not say the agent left that mode.
	saysTheAgent(t, err, "The agent's Deployment, read back, runs the image "+manageImage+" in the manage mode, and its pod tolerates a control plane's taint and a cordoned node")
	for _, e := range f.clusterObjs {
		if e.InNamespace == OutsideNamespace {
			t.Errorf("the run's %s in %s stays", e.Kind, OutsideNamespace)
		}
		if e.Kind == "ClusterRole" && !reflect.DeepEqual(e.Body["rules"], narrow) {
			t.Errorf("the ClusterRole holds %v, not the rules it held before", e.Body["rules"])
		}
	}
	if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding" {
		t.Errorf("outside the namespace: %q", k)
	}
}

// saysTheAgent holds a refused manage on to say what its Deployment holds,
// as read, and how the mode is settled; never that the agent is out of
// the manage mode when that was not read.
func saysTheAgent(t *testing.T, err error, deployment string) {
	t.Helper()
	msg := err.Error()
	if !strings.Contains(msg, deployment) {
		t.Errorf("the error does not say %q:\n%s", deployment, msg)
	}
	if !strings.Contains(msg, `"minosctl manage off", or "minosctl manage on" again, settles the mode`) {
		t.Errorf("the error does not say how the mode is settled:\n%s", msg)
	}
	for _, untrue := range []string{"does not run the manage mode as asked", "was not changed"} {
		if strings.Contains(msg, untrue) {
			t.Errorf("the error says %q:\n%s", untrue, msg)
		}
	}
}

// Each of the manage mode's objects that was there before a manage on and
// that the run changed is put back as it was when the Deployment fails:
// the Role and RoleBinding in attach's namespace and in kube-system, and
// the ClusterRoleBinding (the ClusterRole has a test of its own above).
func TestAFailedManageOnPutsBackEachObjectItChanged(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	narrowRules := []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"events"}, "verbs": []any{"create"}}}
	otherSubjects := []any{map[string]any{"kind": "ServiceAccount", "name": "someone-else", "namespace": Namespace}}
	for _, tc := range []struct {
		kind, ns string
		field    string
		was      []any
	}{
		{"Role", "", "rules", narrowRules},
		{"RoleBinding", "", "subjects", otherSubjects},
		{"Role", OutsideNamespace, "rules", narrowRules},
		{"RoleBinding", OutsideNamespace, "subjects", otherSubjects},
		{"ClusterRoleBinding", "", "subjects", otherSubjects},
	} {
		t.Run(tc.kind+" "+tc.ns, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			a.Confirm = func(*ChangePlan) error { return nil }
			if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			// The one object as an earlier minosctl left it.
			list := &f.clusterObjs
			if tc.ns == "" && tc.kind != "ClusterRoleBinding" {
				list = &f.entries
			}
			pick := func() *obj {
				for i := range *list {
					e := &(*list)[i]
					if e.Kind == tc.kind && e.Name == ManageRBAC && e.InNamespace == tc.ns {
						return e
					}
				}
				t.Fatalf("no %s %q in %q after manage on", tc.kind, ManageRBAC, tc.ns)
				return nil
			}
			e := pick()
			body := maps.Clone(e.Body)
			body[tc.field] = tc.was
			e.Body = body
			a.Runner = &failApply{fakeCluster: f, holding: "\nkind: Deployment\n"}
			err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "put back as it was before: ") {
				t.Fatalf("on again with the Deployment refused: %v", err)
			}
			if got := pick().Body[tc.field]; !reflect.DeepEqual(got, tc.was) {
				t.Errorf("the %s holds %s %v, not what it held before", tc.kind, tc.field, got)
			}
		})
	}
}

// readBack fails the read of the agent's Deployment, or changes its
// tolerations, once the Deployment was applied.
type readBack struct {
	*fakeCluster
	fail    bool
	applied bool
}

func (r *readBack) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if slices.Contains(args, "apply") && bytes.Contains(stdin, []byte("\nkind: Deployment\n")) {
		r.applied = true
	}
	if r.applied && slices.Contains(args, "get") && slices.Contains(args, "deployments.v1.apps") {
		if r.fail {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Unable to connect to the server"}
		}
		out, err := r.fakeCluster.Run(ctx, bin, args, stdin)
		return bytes.ReplaceAll(out, []byte(cordonTaint), []byte("example.com/other")), err
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// A manage on whose Deployment cannot be read back, or reads back with
// other tolerations, takes back the rights it created too.
func TestAManageOnThatCannotTellTheAgentRunsItTakesItsRightsBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for _, fail := range []bool{true, false} {
		t.Run(fmt.Sprintf("read fails %v", fail), func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			a.Confirm = func(*ChangePlan) error { return nil }
			a.Runner = &readBack{fakeCluster: f, fail: fail}
			err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "asked to be deleted again") {
				t.Fatalf("on: %v", err)
			}
			if fail {
				saysTheAgent(t, err, "What the agent's Deployment holds now is not known: it could not be read back")
			} else {
				// The asked image and mode were read back; only the
				// tolerations differ.
				saysTheAgent(t, err, "The agent's Deployment, read back, runs the image "+manageImage+" in the manage mode, and its pod tolerates more than a control plane's taint and a cordoned node")
			}
			if k := f.clusterKinds(); k != "" {
				t.Errorf("outside the namespace after the refusal: %q", k)
			}
			if f.has("Role", ManageRBAC) || f.has("RoleBinding", ManageRBAC) {
				t.Error("the run's Role or RoleBinding stays")
			}
		})
	}
}

// interrupted is a runner whose run ends, as on Ctrl-C, when a manifest
// that holds a text is applied; it answers no call of an ended context.
type interrupted struct {
	*fakeCluster
	holding string
	cancel  func()
}

func (r *interrupted) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if slices.Contains(args, "apply") && bytes.Contains(stdin, []byte(r.holding)) {
		r.cancel()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestAnInterruptedManageOnTakesItsRightsBack: a manage on that is
// interrupted after its rights were applied takes them back all the same.
func TestAnInterruptedManageOnTakesItsRightsBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	for name, holding := range map[string]string{"at the bindings": "\nkind: ClusterRoleBinding\n", "at the Deployment": "\nkind: Deployment\n"} {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			a.Confirm = func(*ChangePlan) error { return nil }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a.Runner = &interrupted{fakeCluster: f, holding: holding, cancel: cancel}
			var said bytes.Buffer
			err := a.SwitchMode(ctx, true, "c-7f3a9d2e", manageImage, &said)
			if err == nil || !strings.Contains(err.Error(), "asked to be deleted again") {
				t.Errorf("manage on, interrupted: %v", err)
			}
			if !strings.Contains(said.String(), "Interrupted: taking back the rights") {
				t.Errorf("the person who interrupted is not told what goes on:\n%s", said.String())
			}
			if k := f.clusterKinds(); k != "" || f.has("Role", ManageRBAC) || f.has("RoleBinding", ManageRBAC) {
				t.Errorf("the manage mode's rights are left: %q, Role %v, RoleBinding %v", k, f.has("Role", ManageRBAC), f.has("RoleBinding", ManageRBAC))
			}
		})
	}
}
