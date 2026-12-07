package attach

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
)

// TestTheAttachPlanIsSaidBeforeAnyChange: attach reads everything, gives
// the plan to Confirm, and changes nothing (and takes no material, so a
// one-time link is not fetched) when Confirm says no. The plan names each
// control plane machine's change and every object attach applies, by kind,
// namespace and name, and holds no secret.
func TestTheAttachPlanIsSaidBeforeAnyChange(t *testing.T) {
	for _, line := range Lines {
		t.Run(string(line), func(t *testing.T) {
			f := newFakeCluster(t, map[Line]string{Line113: "v1.13.12", Line114: "v1.14.5"}[line])
			m, dir := writtenMaterial(t, line)
			a := f.access1()
			var plan *ChangePlan
			a.Confirm = func(p *ChangePlan) error {
				if len(f.mutations) != 0 {
					t.Errorf("the cluster was changed before the plan was confirmed: %v", f.mutations)
				}
				plan = p
				return ErrDeclined
			}
			taken := false
			err := a.ApplyWhenConfirmed(context.Background(), line, func() (*Material, string, error) { taken = true; return m, dir, nil }, &bytes.Buffer{})
			if !errors.Is(err, ErrDeclined) || taken || len(f.mutations) != 0 {
				t.Fatalf("declined: err %v, material taken %v, mutations %v", err, taken, f.mutations)
			}
			if len(plan.Machines) != 1 || plan.Machines[0].Address != cp1 {
				t.Fatalf("machines: %+v", plan.Machines)
			}
			want := "add the document KubeTalosAPIAccessConfig"
			if line == Line113 {
				want = "set the field machine.features.kubernetesTalosAPIAccess"
			}
			if !strings.HasPrefix(plan.Machines[0].Change, want) {
				t.Errorf("the change of the machine: %q", plan.Machines[0].Change)
			}
			var out bytes.Buffer
			plan.Print(&out)
			for _, o := range plan.Objects {
				if o.Verb != "create" {
					t.Errorf("%s/%s is %s on a fresh cluster", o.Kind, o.Name, o.Verb)
				}
			}
			for _, s := range []string{"create Namespace cluster-wide/minosd-system", "create Deployment.apps minosd-system/minosd-agent",
				"create Secret minosd-system/minosd-agent-join-token", "create Role.rbac.authorization.k8s.io kube-system/minosd-agent-components",
				"create ConfigMap minosd-system/minosd-attach-record"} {
				if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), s) {
					t.Errorf("the plan does not say %q:\n%s", s, out.String())
				}
			}
			if strings.Contains(out.String(), configMarker) || strings.Contains(out.String(), "minosd_join_") {
				t.Errorf("the plan carries a secret:\n%s", out.String())
			}

			// Confirmed: the same run applies, and the second plan says
			// update for what is there.
			a.Confirm = func(p *ChangePlan) error { return nil }
			if err := a.ApplyWhenConfirmed(context.Background(), line, func() (*Material, string, error) { return m, dir, nil }, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			a.Confirm = func(p *ChangePlan) error { plan = p; return ErrDeclined }
			_ = a.ApplyWhenConfirmed(context.Background(), line, func() (*Material, string, error) { return m, dir, nil }, &bytes.Buffer{})
			if plan.Machines[0].Change != "" || plan.Objects[0].Verb != "update" || plan.Objects[len(plan.Objects)-1].Verb != "update" {
				t.Errorf("after attach: %+v %+v", plan.Machines, plan.Objects)
			}
		})
	}
}

// TestThePlanNamesWhatAttachApplies: the objects of the plan are exactly
// those of the material attach applies, and in that order: the plan is
// made from the inventory before the material is there (a link is fetched
// only after the yes).
func TestThePlanNamesWhatAttachApplies(t *testing.T) {
	m, _ := writtenMaterial(t, Line114)
	var docs []string
	for _, f := range m.Files {
		if f.Name != FileNamespace && f.Name != FileAgent {
			continue
		}
		for _, d := range strings.Split("\n"+string(f.Content), "\n---\n") {
			kind, name := "", ""
			for _, l := range strings.Split(d, "\n") {
				if v, ok := strings.CutPrefix(l, "kind: "); ok && kind == "" {
					kind = v
				}
				if v, ok := strings.CutPrefix(l, "  name: "); ok && name == "" {
					name = v
				}
			}
			if kind != "" {
				docs = append(docs, kind+"/"+name)
			}
		}
	}
	docs = append(docs, "ConfigMap/"+RecordConfigMap, "Secret/"+JoinTokenSecret)
	var planned []string
	for _, o := range attachObjects() {
		planned = append(planned, o.Kind+"/"+o.Name)
	}
	sort.Strings(docs)
	got := append([]string{}, planned...)
	sort.Strings(got)
	if strings.Join(docs, " ") != strings.Join(got, " ") {
		t.Errorf("the plan names\n  %v\nand attach applies\n  %v", got, docs)
	}
	if planned[0] != "Namespace/"+Namespace || planned[len(planned)-1] != "Deployment/"+AgentName {
		t.Errorf("the order: %v", planned)
	}
}

// TestTheModeSwitch: on applies the manage mode's Role, RoleBinding,
// ClusterRole, ClusterRoleBinding and Deployment, off deletes the four by
// name and applies the observe Deployment; the observe mode never holds
// the ClusterRole; each says its plan first and changes nothing when it is not
// confirmed, and refuses another cluster's id.
func TestTheModeSwitch(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	var plan *ChangePlan
	a.Confirm = func(p *ChangePlan) error { plan = p; return ErrDeclined }
	f.mutations = nil
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); !errors.Is(err, ErrDeclined) || len(f.mutations) != 0 {
		t.Fatalf("declined: %v %v", err, f.mutations)
	}
	var verbs []string
	for _, o := range plan.Objects {
		verbs = append(verbs, o.Verb+" "+o.Kind+" "+o.Namespace+"/"+o.Name)
	}
	if strings.Join(verbs, ", ") != "create Role minosd-system/minosd-agent-manage, create Role kube-system/minosd-agent-manage, create RoleBinding minosd-system/minosd-agent-manage, create RoleBinding kube-system/minosd-agent-manage, create ClusterRole /minosd-agent-manage, create ClusterRoleBinding /minosd-agent-manage, update Deployment minosd-system/minosd-agent" {
		t.Errorf("the plan of on: %v", verbs)
	}
	// The owner is told what the rights grant before saying yes.
	if notes := strings.Join(plan.Notes, "\n"); !strings.Contains(notes, "CLOSE TO CLUSTER-ADMIN") || !strings.Contains(notes, "escalate and bind") || !strings.Contains(notes, "Secrets") {
		t.Errorf("the plan of on does not say what the rights grant:\n%s", notes)
	}
	if err := a.SwitchMode(context.Background(), true, "c-other", manageImage, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "started for the cluster c-7f3a9d2e") {
		t.Errorf("another cluster's id: %v", err)
	}

	a.Confirm = func(*ChangePlan) error { return nil }
	var out bytes.Buffer
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &out); err != nil {
		t.Fatalf("on: %v\n%s", err, out.String())
	}
	if !f.has("Role", ManageRBAC) || !f.has("RoleBinding", ManageRBAC) {
		t.Error("on: the manage mode's Role or RoleBinding is not there")
	}
	if got := f.clusterKinds(); got != "ClusterRole ClusterRoleBinding Role RoleBinding" {
		t.Errorf("on: the manage mode's objects outside its namespace are %q", got)
	}
	for _, e := range f.clusterObjs {
		if e.Labels[LabelManagedBy] != ManagedBy || e.PartOf != PartOf {
			t.Errorf("on: %s %s does not carry attach's mark", e.Kind, e.Name)
		}
	}
	if !strings.Contains(out.String(), "and the ClusterRole "+ManageRBAC+", then their bindings, and read each back") {
		t.Errorf("on: the output does not say the ClusterRole was read back:\n%s", out.String())
	}
	agent, err := a.readRunningAgent(context.Background())
	if err != nil || !agent.manage || agent.image != manageImage {
		t.Fatalf("on: the agent %+v %v", agent, err)
	}

	a.Confirm = func(p *ChangePlan) error { plan = p; return nil }
	out.Reset()
	if err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &out); err != nil {
		t.Fatalf("off: %v\n%s", err, out.String())
	}
	verbs = nil
	for _, o := range plan.Objects {
		verbs = append(verbs, o.Verb+" "+o.Kind+" "+o.Namespace+"/"+o.Name)
	}
	if strings.Join(verbs, ", ") != "delete RoleBinding minosd-system/minosd-agent-manage, delete Role minosd-system/minosd-agent-manage, delete ClusterRoleBinding /minosd-agent-manage, delete RoleBinding kube-system/minosd-agent-manage, delete ClusterRole /minosd-agent-manage, delete Role kube-system/minosd-agent-manage, update Deployment minosd-system/minosd-agent" {
		t.Errorf("the plan of off: %v", verbs)
	}
	if f.has("Role", ManageRBAC) || f.has("RoleBinding", ManageRBAC) {
		t.Error("off: the manage mode's Role or RoleBinding is still there")
	}
	if got := f.clusterKinds(); got != "" {
		t.Errorf("off: still there, of no namespace: %q", got)
	}
	// Off again, on an observe cluster: nothing of no namespace to delete,
	// and nothing is applied there.
	f.mutations = nil
	if err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &out); err != nil {
		t.Fatalf("off again: %v", err)
	}
	for _, m := range f.mutations {
		if strings.Contains(m, "Cluster") {
			t.Errorf("off on an observe cluster: %s", m)
		}
	}
	agent, err = a.readRunningAgent(context.Background())
	if err != nil || agent.manage || agent.image != testImage {
		t.Errorf("off: the agent %+v %v", agent, err)
	}
}

// TestTheModeSwitchRefuses: the switch stops, with nothing of the agent's
// Deployment changed, on a Role or RoleBinding of the manage mode's name
// without attach's mark, on a Deployment without attach's mark, when the
// agent's account may create Secrets or Leases after the Role was applied,
// and when a Role read back holds more than manage.yaml says.
func TestTheModeSwitchRefuses(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	marked := map[string]string{LabelManagedBy: ManagedBy}
	cases := []struct {
		name    string
		prepare func(f *fakeCluster)
		says    string
	}{
		{"a Role of the name without attach's mark", func(f *fakeCluster) {
			f.entries = append(f.entries, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: ManageRBAC, PartOf: PartOf})
		}, "without attach's mark"},
		{"a RoleBinding of the name without attach's mark", func(f *fakeCluster) {
			f.entries = append(f.entries, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding", Name: ManageRBAC})
		}, "without attach's mark"},
		{"a ClusterRole of the name without attach's mark", func(f *fakeCluster) {
			f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: ManageRBAC, ClusterScoped: true})
		}, "without attach's mark"},
		{"a ClusterRoleBinding of the name being deleted", func(f *fakeCluster) {
			f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: ManageRBAC, PartOf: PartOf, Labels: marked, ClusterScoped: true, Terminating: true, Finalizers: []string{"example.com/hold"}})
		}, "is being deleted"},
		{"a ClusterRole that holds more after the apply", func(f *fakeCluster) {
			f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: ManageRBAC, PartOf: PartOf, Labels: marked, ClusterScoped: true,
				Body: map[string]any{"rules": []any{}, "aggregationRule": map[string]any{"clusterRoleSelectors": []any{map[string]any{"matchLabels": map[string]any{"rbac.example.com/aggregate-to-admin": "true"}}}}}})
		}, "differs at"},
		{"a Deployment without attach's mark", func(f *fakeCluster) {
			for i := range f.entries {
				if f.entries[i].Kind == "Deployment" {
					delete(f.entries[i].Labels, LabelManagedBy)
				}
			}
		}, "does not carry attach's mark"},
		{"the agent's account may create Leases", func(f *fakeCluster) { f.alsoMayCreate["leases"] = true }, "may create leases"},
		{"the agent's account may create Secrets in its namespace", func(f *fakeCluster) { f.alsoMayCreate["secrets"] = true }, "may create secrets"},
		{"a Role in kube-system that holds more after the apply", func(f *fakeCluster) {
			f.clusterObjs = append(f.clusterObjs, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: ManageRBAC, PartOf: PartOf, Labels: marked, InNamespace: OutsideNamespace,
				Body: map[string]any{"rules": []any{}, "extra": "left by someone"}})
		}, "differs at"},
		{"a Role that holds more after the apply", func(f *fakeCluster) {
			f.entries = append(f.entries, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: ManageRBAC, PartOf: PartOf, Labels: marked,
				Body: map[string]any{"rules": []any{}, "extra": "left by someone"}})
		}, "differs at"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			c.prepare(f)
			a.Confirm = func(*ChangePlan) error { return nil }
			err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("%v", err)
			}
			if agent, rerr := a.readRunningAgent(context.Background()); rerr == nil && agent.manage {
				t.Error("the Deployment was switched to the manage mode all the same")
			}
			if !strings.Contains(err.Error(), "Nothing was changed") && !strings.Contains(err.Error(), "stays in the mode") && !strings.Contains(err.Error(), "remain") && !strings.Contains(err.Error(), "stays in the observe mode") {
				t.Errorf("the refusal does not say what stays: %v", err)
			}
		})
	}
}
