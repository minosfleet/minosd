package attach

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// Attach never creates the manage mode's ClusterRole or ClusterRoleBinding:
// an attached cluster in the observe mode holds nothing of no namespace.
func TestAttachCreatesNothingOfNoNamespace(t *testing.T) {
	f, _, _, _ := attached(t, "v1.14.5")
	if k := f.clusterKinds(); k != "" {
		t.Errorf("after attach, of no namespace: %q", k)
	}
	for _, m := range f.mutations {
		if strings.Contains(m, "Cluster") {
			t.Errorf("attach changed %s", m)
		}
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
			if strings.Contains(m, "Cluster") {
				t.Errorf("detach changed %s", m)
			}
		}
		if !strings.Contains(out, "nothing: no ClusterRole or ClusterRoleBinding "+ManageRBAC+" of attach's is in the cluster") {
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
			if strings.Contains(m, "Cluster") {
				t.Errorf("detach changed %s although the namespace is not attach's", m)
			}
		}
		if k := f.clusterKinds(); k != "ClusterRole ClusterRoleBinding" {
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
		if !strings.Contains(by, "delete clusterroles.v1.rbac.authorization.k8s.io "+ManageRBAC) || strings.Contains(by, "--namespace") {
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
