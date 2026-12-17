package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// attached returns a fake cluster with the material applied to it, the way
// "minosctl attach --apply" does it. Nothing is added for the agent: it
// creates no object.
func attached(t *testing.T, version string) (*fakeCluster, *Access, *Material, string) {
	t.Helper()
	return attachedWith(t, version, nil)
}

// attachedWith is attached on a cluster that prepare changed first.
func attachedWith(t *testing.T, version string, prepare func(*fakeCluster)) (*fakeCluster, *Access, *Material, string) {
	t.Helper()
	f := newFakeCluster(t, version)
	if prepare != nil {
		prepare(f)
	}
	a := f.access1()
	line, err := LineOf(version)
	if err != nil {
		t.Fatal(err)
	}
	m, err := render(testParams(t, line), testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &out); err != nil {
		t.Fatalf("apply: %v\n%s", err, out.String())
	}
	ownersCopy(t, a, dir)
	return f, a, m, out.String()
}

// ownerSwitchesToManage puts into the cluster what the owner's apply of
// manage.yaml adds to agent.yaml's objects: the Role, RoleBinding,
// ClusterRole and ClusterRoleBinding of the manage mode, with attach's
// labels. The tests of detach that walk every
// object of the inventory put them in first.
func ownerSwitchesToManage(f *fakeCluster) {
	labels := map[string]string{"app.kubernetes.io/name": AgentName, LabelManagedBy: ManagedBy}
	f.applied(obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: ManageRBAC, PartOf: PartOf, Labels: labels,
		Body: map[string]any{"rules": []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"events"}, "verbs": []any{"create"}}}}})
	f.applied(obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding", Name: ManageRBAC, PartOf: PartOf, Labels: labels,
		Body: map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": ManageRBAC},
			"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace}}}})
	f.clusterObjs = append(f.clusterObjs,
		obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding", Name: ManageRBAC, PartOf: PartOf, Labels: labels, ClusterScoped: true,
			Body: map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": ManageRBAC},
				"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace}}}},
		obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: ManageRBAC, PartOf: PartOf, Labels: labels, ClusterScoped: true,
			Body: map[string]any{"rules": []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"nodes"}, "verbs": []any{"list", "patch"}}}}},
		obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "RoleBinding", Name: ManageRBAC, PartOf: PartOf, Labels: labels, InNamespace: OutsideNamespace,
			Body: map[string]any{"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "Role", "name": ManageRBAC},
				"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace}}}},
		obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: ManageRBAC, PartOf: PartOf, Labels: labels, InNamespace: OutsideNamespace,
			Body: map[string]any{"rules": []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"secrets"}, "verbs": []any{"get"}}}}})
}

// ownersCopy gives an Access the record file "attach --apply" wrote into
// dir, together with those it was given before, the way "minosctl detach"
// takes every --record-file. A run of attach that decided nothing itself
// writes no file, and nothing is added.
func ownersCopy(t *testing.T, a *Access, dir string) {
	t.Helper()
	path := filepath.Join(dir, FileRecord)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return
	}
	own, err := LoadRecordFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if a.OwnersRecord == nil {
		a.OwnersRecord = own
		return
	}
	all := &Record{Version: recordVersion, Machines: append([]MachineRecord(nil), a.OwnersRecord.Machines...)}
	if err := all.add(own, map[string]string{}, path); err != nil {
		t.Fatal(err)
	}
	a.OwnersRecord = all
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// TestApply: on a cluster that has nothing of attach, apply creates exactly
// the objects of the inventory, and the join token goes from its file to
// the cluster only as the value attach read and checked.
func TestApply(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f, _, m, out := attached(t, version)

			// The record, and what bounds the agent, are in the cluster
			// before a machine is changed.
			want := []string{
				"apply Namespace/minosd-system",
				"apply ConfigMap/minosd-attach-record",
				"apply ServiceAccount/minosd-agent",
				"apply Role/minosd-agent",
				"apply RoleBinding/minosd-agent",
				"apply Role/minosd-agent-components",
				"apply RoleBinding/minosd-agent-components",
				"apply ClusterRole/minosd-agent-nodes",
				"apply ClusterRoleBinding/minosd-agent-nodes",
				"apply Role/minosd-agent-digest-key",
				"apply RoleBinding/minosd-agent-digest-key",
				"apply NetworkPolicy/minosd-agent",
				"talos " + map[Line]string{Line113: "field", Line114: "document"}[m.Line] + " 10.6.0.2",
				"feed secret minosd-agent-join-token",
				"label secret minosd-agent-join-token",
				// Then the rest, the agent itself last.
				"apply ServiceAccount/minosd-agent-talos-secrets",
				"apply Secret/minosd-agent-link",
				"apply Lease/minosd-agent",
				"apply Secret/minosd-agent-digest-key",
				"apply ConfigMap/minosd-agent-hub",
				"apply Deployment/minosd-agent",
			}
			if strings.Join(f.mutations, "\n") != strings.Join(want, "\n") {
				t.Errorf("changes made:\n%s\nwant:\n%s", strings.Join(f.mutations, "\n"), strings.Join(want, "\n"))
			}
			// The cluster was asked what the agent may do before the machine
			// was changed, and after what bounds the agent was applied:
			// Secrets and Leases in its namespace, the manage mode's three
			// rights of no namespace and its create of Secrets in
			// kube-system.
			if len(f.reviewsAt) != 6 || f.reviewsAt[0] != 12 || f.reviewsAt[5] != 12 {
				t.Errorf("the cluster was asked after %v changes; want six times, after the twelve that come before the machine", f.reviewsAt)
			}
			for _, line := range []string{
				"read them back: each holds what the file says and nothing else\n",
				"applied the agent's Deployment from agent.yaml\n",
			} {
				if !strings.Contains(out, line) {
					t.Errorf("the report does not say %q:\n%s", line, out)
				}
			}
			// The token file was read once by attach, its form checked, and
			// only that value reached the cluster, on kubectl's standard
			// input: no command line names the file.
			if len(f.pipes) != 0 || len(f.feeds) != 1 {
				t.Fatalf("%d pipes, %d feeds; want the Secret fed once", len(f.pipes), len(f.feeds))
			}
			if to := strings.Join(f.feeds[0].args, " "); !strings.HasSuffix(to, "apply --server-side --field-manager=minosctl -f -") {
				t.Errorf("the Secret does not go straight to the cluster: %s", to)
			}
			if want := kubectlJoinTokenSecret([]byte(tokenMarker)); !bytes.Equal(f.feeds[0].stdin, want) {
				t.Errorf("the Secret fed is not the checked token's:\n%s", f.feeds[0].stdin)
			}
			for _, cmd := range f.seen {
				if bytes.Contains(cmd, []byte(m.JoinTokenFile)) {
					t.Errorf("a command names the token file: %s", cmd)
				}
			}
			f.neverSaw(tokenMarker)
			if strings.Contains(out, tokenMarker) {
				t.Error("the report carries the join token")
			}
			if got := f.conf["10.6.0.2"].feature(); !got.equal(ours(m.Line)) {
				t.Errorf("the feature is %s", got)
			}
			rec, err := parseRecord([]byte(f.record))
			if err != nil || len(rec.Machines) != 1 {
				t.Fatalf("the record in the cluster: %v", err)
			}
			if got := rec.Machines[0]; got.Name != "cp-1" || got.Address != "10.6.0.2" || got.Talos != version || !got.Prior.equal(absent()) || got.Wrote != ours(m.Line).Form {
				t.Errorf("the record says %+v", got)
			}
			// Nothing of the machine configuration but the feature was kept.
			f.neverSaw(configMarker)
			if strings.Contains(out+f.record, configMarker) {
				t.Error("the report or the record carries something of the machine configuration")
			}
		})
	}
}

// TestApplyRefusesBeforeItChangesAnything: where attach cannot tell that
// the result will be what the inventory says, it stops with nothing done.
func TestApplyRefusesBeforeItChangesAnything(t *testing.T) {
	cases := []struct {
		name    string
		version string
		prepare func(*fakeCluster)
		says    string
	}{
		{"the namespace is someone else's", "v1.14.5", func(f *fakeCluster) { f.nsExists = true }, "attach did not create it"},
		{"the namespace holds foreign objects", "v1.14.5", func(f *fakeCluster) {
			f.nsExists, f.nsLabeled = true, true
			f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "theirs"})
		}, "attach will not share it"},
		{"the feature is on for someone else only", "v1.14.5", func(f *fakeCluster) {
			f.setOn("10.6.0.2", []string{"os:reader"}, []string{"backup"})
		}, "attach does not edit it"},
		{"the feature lets the namespace in with a lesser role", "v1.13.12", func(f *fakeCluster) {
			f.setOn("10.6.0.2", []string{"os:reader"}, []string{Namespace})
		}, "attach does not edit it"},
		{"Talos's kind was deleted by hand", "v1.14.5", func(f *fakeCluster) { f.invKey = true }, "Talos does not create again"},
		{"Talos's kind was deleted by hand while the feature is on", "v1.13.12", func(f *fakeCluster) {
			f.invKey = true
			f.setOn("10.6.0.2", []string{TalosRole}, []string{Namespace})
		}, "Talos does not create again"},
		{"a node below the safe patch release", "v1.13.12", func(f *fakeCluster) { f.nodes[1].Talos = "v1.13.9" }, "GHSA-rjwj-368c-f82r"},
		{"a node on a line that is not supported", "v1.14.5", func(f *fakeCluster) { f.nodes[1].Talos = "v1.15.0" }, "not supported"},
		{"a node that does not answer", "v1.14.5", func(f *fakeCluster) { f.nodes[1].Talos = "" }, "did not report its Talos version"},
		{"control plane machines on two lines", "v1.14.5", func(f *fakeCluster) {
			f.nodes = append(f.nodes, Node{Name: "cp-2", Address: "10.6.0.4", ControlPlane: true, Talos: "v1.13.12"})
			f.conf["10.6.0.4"] = &nodeConf{}
		}, "two Talos lines"},
		{"a control plane machine that does not report the feature", "v1.14.5", func(f *fakeCluster) {
			f.nodes = append(f.nodes, Node{Name: "cp-2", Address: "10.6.0.4", ControlPlane: true, Talos: "v1.14.5"})
		}, "did not report whether"},
		{"no control plane label", "v1.14.5", func(f *fakeCluster) { f.nodes[0].ControlPlane = false }, "cannot be told"},
		{"a Talos client of an older line", "v1.14.5", func(f *fakeCluster) { f.clientVersion = "v1.13.12" }, "of that line or newer"},
		{"the material is for another line", "v1.13.12", func(f *fakeCluster) {
			f.clientVersion = "v1.14.5"
			for i := range f.nodes {
				f.nodes[i].Talos = "v1.14.5"
			}
		}, "the material is for Talos 1.13"},
		{"the feature cannot be read", "v1.14.5", func(f *fakeCluster) { f.failOn = "get kubernetesaccessconfig" }, "the fake was told to fail"},
		{"the machine configuration cannot be read", "v1.14.5", func(f *fakeCluster) { f.noConfig["10.6.0.2"] = true }, "its message is not shown"},
		{"the machine configuration is not YAML", "v1.14.5", func(f *fakeCluster) { f.rawConfig["10.6.0.2"] = "machine: [" + configMarker }, "its shape is not one this version knows"},
		{"the field holds a key this version does not know", "v1.13.12", func(f *fakeCluster) {
			f.rawConfig["10.6.0.2"] = "version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n      newKey: " + configMarker + "\n"
		}, "its shape is not one this version knows"},
		{"the configuration and Talos's report do not agree", "v1.14.5", func(f *fakeCluster) {
			f.setDoc("10.6.0.2", []string{TalosRole}, []string{Namespace})
			f.crd, f.invKey, f.svc = true, true, true
			f.rawConfig["10.6.0.2"] = "version: v1alpha1\nmachine:\n  type: controlplane\n"
		}, "the two do not agree"},
		{"a switched-off field with a value that is not a plain name", "v1.13.12", func(f *fakeCluster) {
			f.setField("10.6.0.2", false, nil, []string{"not a name"})
		}, "could not write that into its record"},
		{"a record of an earlier attach that cannot be used", "v1.14.5", func(f *fakeCluster) {
			f.nsExists, f.nsLabeled = true, true
			f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: RecordConfigMap, PartOf: PartOf})
			f.record = `{"version":7}`
		}, "attach does not write over it"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCluster(t, c.version)
			line, _ := LineOf(c.version)
			c.prepare(f)
			m, err := render(testParams(t, line), testNow)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "out")
			if err := m.Write(dir); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = f.access1().Apply(context.Background(), m, dir, &out)
			if err == nil {
				t.Fatal("applied")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("refused with %q, want it to say %q", err, c.says)
			}
			if len(f.mutations) != 0 {
				t.Errorf("changed the cluster before refusing: %v", f.mutations)
			}
			if strings.Contains(err.Error()+out.String(), configMarker) {
				t.Errorf("the refusal carries something of the machine configuration: %v", err)
			}
		})
	}
}

// A join token file that changed after the material was written into
// something that is not a join token, or that others may read, or that is
// no longer a regular file, is refused before anything in the cluster
// changes, and nothing of it is shown or sent.
func TestATokenFileOfAnotherFormChangesNothing(t *testing.T) {
	const secret = "hunter2-not-a-join-token"
	for name, spoil := range map[string]func(t *testing.T, path string){
		"a password": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"another hub secret": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("minosd_link_"+strings.Repeat("A", 43)), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"readable by others": func(t *testing.T, path string) {
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"a link": func(t *testing.T, path string) {
			other := path + ".real"
			if err := os.WriteFile(other, []byte(tokenMarker), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(other, path); err != nil {
				t.Fatal(err)
			}
		},
		"emptied": func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "out")
			if err := m.Write(dir); err != nil {
				t.Fatal(err)
			}
			spoil(t, m.JoinTokenFile)
			var out bytes.Buffer
			err = f.access1().Apply(context.Background(), m, dir, &out)
			if err == nil || !strings.Contains(err.Error(), "Nothing in the cluster was changed") {
				t.Fatalf("applied, or refused without saying nothing changed: %v", err)
			}
			if len(f.mutations) != 0 || len(f.feeds) != 0 || len(f.pipes) != 0 {
				t.Errorf("changed the cluster: %v", f.mutations)
			}
			if strings.Contains(err.Error()+out.String(), secret) || strings.Contains(err.Error()+out.String(), "minosd_link_") {
				t.Errorf("the refusal quotes the file: %v", err)
			}
			f.neverSaw(secret)
		})
	}
}

// TestApplyLeavesAFeatureSomeoneElseSwitchedOn: when the feature is on
// already and lets the agent in, attach does not touch the Talos
// configuration, and detach leaves it on.
func TestApplyLeavesAFeatureSomeoneElseSwitchedOn(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	theirs := AccessState{Node: "10.6.0.2", Enabled: true, Roles: []string{"os:reader", TalosRole}, Namespaces: []string{"backup", Namespace}}
	f.setOn("10.6.0.2", theirs.Roles, theirs.Namespaces)
	f.crd, f.invKey, f.svc = true, true, true
	a := f.access1()
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "switched on by someone else") || !strings.Contains(out.String(), "detach will leave it as it is") {
		t.Errorf("attach does not say that the feature is someone else's:\n%s", out.String())
	}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.Detach(context.Background(), plan, &out); err != nil {
		t.Fatal(err)
	}
	for _, m := range f.mutations {
		if strings.HasPrefix(m, "talos ") {
			t.Errorf("the Talos configuration was changed: %s", m)
		}
	}
	if got := f.state("10.6.0.2"); got.String() != theirs.String() {
		t.Errorf("the feature is now %s", got)
	}
	if !strings.Contains(out.String(), "left the Talos configuration of 10.6.0.2 (cp-1, Talos v1.14.5): the record says that attach changed nothing on this machine") || !strings.Contains(out.String(), "It is as it was") {
		t.Errorf("detach does not say that it left the feature on:\n%s", out.String())
	}
	if f.nsExists {
		t.Error("the namespace is still there")
	}
}

// TestDetachRemovesExactlyWhatAttachCreated: after attach and detach the
// cluster holds nothing of the inventory, the feature is off, and what
// Talos made for the feature is still there and was said to stay.
func TestDetachRemovesExactlyWhatAttachCreated(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f, a, m, _ := attached(t, version)
			ownerSwitchesToManage(f)
			f.mutations = nil

			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			if len(f.mutations) != 0 {
				t.Fatalf("the dry run changed the cluster: %v", f.mutations)
			}
			// The dry run names every object of the inventory...
			for _, o := range Objects {
				if !strings.Contains(listing.String(), "  "+o.ref()+"\n") {
					t.Errorf("the dry run does not list %s", o.ref())
				}
			}
			for _, o := range Outside {
				if !strings.Contains(listing.String(), "  "+o.ref()+"\n") {
					t.Errorf("the dry run does not list %s", o.ref())
				}
			}
			for _, o := range ClusterWide {
				if !strings.Contains(listing.String(), "  "+o.ref()+"\n") {
					t.Errorf("the dry run does not list %s", o.ref())
				}
			}
			// ...the namespace, the Talos change, and each thing that stays.
			for _, s := range []string{
				"Would remove the namespace minosd-system.",
				"Would remove the record of attach (ConfigMap minosd-system/minosd-attach-record), after the Talos configuration.",
				"10.6.0.2 (cp-1, Talos " + version + "): would put it back to what it was before attach, without a reboot",
				"    before attach: not in the configuration",
				"CustomResourceDefinition serviceaccounts.talos.dev: in the cluster, stays",
				"APIService v1alpha1.talos.dev: in the cluster, stays",
				"Service default/talos: in the cluster, stays",
				"EndpointSlices of the Service default/talos (talos-ipv4): in the cluster, stays",
				"IPAddress of the Service default/talos: in the cluster, stays",
				"key " + RemainInventoryKey + " in ConfigMap kube-system/talos-bootstrap-manifests-inventory: in the cluster, stays",
			} {
				if !strings.Contains(listing.String(), s) {
					t.Errorf("the dry run does not say %q:\n%s", s, listing.String())
				}
			}

			var out bytes.Buffer
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			// The agent's Deployment first, then the manage mode's rights
			// outside the namespace, the bindings first, before the
			// ServiceAccount they name.
			want := []string{"delete " + Objects[0].Kind + "/" + Objects[0].Name}
			for _, o := range ClusterWide {
				if o.Namespace != "" {
					want = append(want, "delete "+o.Namespace+"/"+o.Kind+"/"+o.Name)
				} else {
					want = append(want, "delete "+o.Kind+"/"+o.Name)
				}
			}
			for _, o := range Objects[1:] {
				want = append(want, "delete "+o.Kind+"/"+o.Name)
			}
			// Then the Role and RoleBinding in kube-system and the
			// ClusterRole and ClusterRoleBinding, by their names.
			for _, o := range Outside {
				want = append(want, "delete "+o.Namespace+"/"+o.Kind+"/"+o.Name)
			}
			// The form attach wrote is removed, and that one only; the record
			// goes after the Talos configuration, the namespace last.
			want = append(want, "talos "+map[Line]string{Line113: "field-delete", Line114: "document-delete"}[m.Line]+" 10.6.0.2",
				"delete ConfigMap/minosd-attach-record", "delete Namespace/minosd-system")
			if strings.Join(f.mutations, "\n") != strings.Join(want, "\n") {
				t.Errorf("changes made:\n%s\nwant:\n%s", strings.Join(f.mutations, "\n"), strings.Join(want, "\n"))
			}
			if f.nsExists || len(f.entries) != 0 || len(f.outside) != 0 || len(f.clusterObjs) != 0 || f.state("10.6.0.2").Enabled {
				t.Errorf("left behind: namespace %v, objects %v, in kube-system %v, of no namespace %v, feature %s", f.nsExists, f.entries, f.outside, f.clusterObjs, f.state("10.6.0.2"))
			}
			if !f.crd || !f.svc || !f.invKey {
				t.Error("what Talos created was removed")
			}

			// A second detach finds nothing to do and changes nothing.
			f.mutations = nil
			plan, err = a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatal(err)
			}
			if len(f.mutations) != 0 {
				t.Errorf("the second detach changed the cluster: %v", f.mutations)
			}
		})
	}
}

// TestDetachTouchesNothingForeign: an object in the namespace that attach
// did not create is listed, left alone, and keeps the namespace. With the
// namespace kept, detach is not done: it ends with an error that says so.
func TestDetachTouchesNothingForeign(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "theirs"})
	f.add(obj{APIVersion: "v1", Kind: "Secret", Name: "theirs-too"})
	// Labelled as attach labels, but made by something else for a foreign
	// object: not ours.
	f.add(obj{APIVersion: "batch/v1", Kind: "Job", Name: "theirs"})
	f.add(obj{APIVersion: "v1", Kind: "Pod", Name: "their-pod", PartOf: PartOf, Owners: []string{"Job/theirs"}})
	f.mutations = nil

	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plan.NamespaceRemove || len(plan.Foreign) != 4 {
		t.Fatalf("namespace to be removed: %v; foreign: %v", plan.NamespaceRemove, plan.Foreign)
	}
	var out bytes.Buffer
	plan.Print(&out, true)
	if !strings.Contains(out.String(), "Not created by attach, left alone:\n  ConfigMap minosd-system/theirs\n") ||
		!strings.Contains(out.String(), "The namespace minosd-system stays: it holds objects that attach did not create.") {
		t.Errorf("the dry run does not name the foreign objects:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "While it stays, detach is not done: it removes what is attach's, ends with an error") {
		t.Errorf("the dry run does not say how detach will end:\n%s", out.String())
	}
	out.Reset()
	err = a.Detach(context.Background(), plan, &out)
	var kept *NamespaceLeftError
	if !errors.As(err, &kept) || kept.LabelLost || len(kept.Foreign) != 4 || len(kept.Dependents) != 0 || kept.RecordStays {
		t.Fatalf("detach with foreign objects in the namespace ended with: %v\n%s", err, out.String())
	}
	for _, mu := range f.mutations {
		if strings.Contains(mu, "their") || strings.Contains(mu, "Namespace") {
			t.Errorf("detach touched what is not attach's: %s", mu)
		}
	}
	var left []string
	for _, e := range f.entries {
		left = append(left, e.Kind+"/"+e.Name)
	}
	want := []string{"ConfigMap/kube-root-ca.crt", "ConfigMap/theirs", "Job/theirs", "Pod/their-pod", "Secret/theirs-too", "ServiceAccount/default"}
	if strings.Join(sorted(left), " ") != strings.Join(want, " ") {
		t.Errorf("left in the namespace: %v, want %v", sorted(left), want)
	}
	if !f.nsExists {
		t.Error("the namespace was deleted with foreign objects in it")
	}
	if !strings.Contains(out.String(), "left the namespace minosd-system: it holds objects that attach did not create") {
		t.Errorf("detach does not say that the namespace stays:\n%s", out.String())
	}
	// The Talos change was attach's alone, and goes.
	if f.state("10.6.0.2").Enabled {
		t.Error("the feature is still on")
	}
}

// hubChartLabels is what the helpers of the hub's own chart put on every
// object of a release, besides the label attach uses.
var hubChartLabels = map[string]string{
	"app.kubernetes.io/name": "minosd", "app.kubernetes.io/instance": "hub", "app.kubernetes.io/managed-by": "Helm",
}

// hubInTheNamespace is a hub installed into the agent's namespace: the
// objects of its chart (deploy/helm/minosd, release "hub"), and a Secret, a
// ConfigMap and a Role its operator keeps next to it under the same labels.
// One of them is held by a finalizer. Each carries the label attach uses.
func hubInTheNamespace() []obj {
	hub := []obj{
		{APIVersion: "apps/v1", Kind: "Deployment", Name: "hub-minosd"},
		{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Name: "hub-minosd"},
		{APIVersion: "v1", Kind: "ServiceAccount", Name: "hub-minosd"},
		{APIVersion: "v1", Kind: "Service", Name: "hub-minosd"},
		{APIVersion: "v1", Kind: "Service", Name: "hub-minosd-ops"},
		{APIVersion: "v1", Kind: "PersistentVolumeClaim", Name: "hub-minosd-data"},
		{APIVersion: "v1", Kind: "Secret", Name: "hub-minosd-oidc"},
		{APIVersion: "v1", Kind: "ConfigMap", Name: "hub-minosd-ca", Finalizers: []string{"example.com/theirs"}},
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: "hub-minosd"},
	}
	for i := range hub {
		hub[i].PartOf, hub[i].Labels = PartOf, hubChartLabels
	}
	return hub
}

// TestTheHubChartCarriesTheLabelAttachUses: the premise of the test below.
// If the chart stops labelling its objects so, that test still has to
// hold, and this one says that its story changed.
func TestTheHubChartCarriesTheLabelAttachUses(t *testing.T) {
	helpers, err := os.ReadFile("../../deploy/helm/minosd/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(helpers), LabelPartOf+": "+PartOf+"\n") {
		t.Errorf("the hub chart's helpers no longer write %s: %s", LabelPartOf, PartOf)
	}
}

// TestDetachLeavesWhatOnlyCarriesTheLabel: a label makes no object
// attach's. With a hub installed into the agent's namespace, whose chart
// labels its objects as attach labels its own, detach removes exactly what
// it removes without the hub, asks nothing of any object of the hub, keeps
// the namespace, and ends with an error that says why and prints the
// command that takes attach's labels off the namespace. With the hub gone,
// a second run removes the namespace and ends clean.
func TestDetachLeavesWhatOnlyCarriesTheLabel(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			// What detach does on the same cluster without the hub.
			clean, ca, _, _ := attached(t, version)
			clean.mutations = nil
			if _, report, err := detachOf(t, ca); err != nil {
				t.Fatalf("the clean detach: %v\n%s", err, report)
			}
			want := without(clean.mutations, "delete Namespace/"+Namespace)

			f, a, _, _ := attached(t, version)
			hub := hubInTheNamespace()
			for _, o := range hub {
				f.add(o)
			}
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range append(append([]Entry{}, plan.Ours...), plan.Followers...) {
				if strings.HasPrefix(e.Name, "hub-") {
					t.Errorf("the plan takes an object of the hub for attach's: %s", e.ref())
				}
			}
			if len(plan.Foreign) != len(hub) || plan.NamespaceRemove {
				t.Errorf("the plan: foreign %v, the namespace goes: %v", plan.Foreign, plan.NamespaceRemove)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			for _, s := range []string{
				"  Deployment.apps minosd-system/hub-minosd (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)\n",
				"  Secret minosd-system/hub-minosd-oidc (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)\n",
				"The namespace minosd-system stays: it holds objects that attach did not create.\n",
			} {
				if !strings.Contains(listing.String(), s) {
					t.Errorf("the dry run does not say %q:\n%s", s, listing.String())
				}
			}
			if strings.Contains(listing.String(), "example.com/theirs") && strings.Contains(listing.String(), "would remove it from this object") {
				t.Errorf("the dry run would take a finalizer off an object of the hub:\n%s", listing.String())
			}

			var report bytes.Buffer
			err = a.Detach(context.Background(), plan, &report)
			if strings.Join(f.mutations, "\n") != strings.Join(want, "\n") {
				t.Errorf("with a hub in the namespace detach changed:\n  %s\nwithout it, the namespace aside:\n  %s", strings.Join(f.mutations, "\n  "), strings.Join(want, "\n  "))
			}
			for _, o := range hub {
				now := f.find(o.APIVersion, o.Kind, o.Name)
				if now == nil || now.Terminating || len(now.Finalizers) != len(o.Finalizers) {
					t.Errorf("detach deleted, or took a finalizer off, %s/%s of the hub: %+v", o.Kind, o.Name, now)
				}
			}
			if !f.nsExists || !f.nsLabeled {
				t.Errorf("the namespace with the hub in it: there %v, labelled %v", f.nsExists, f.nsLabeled)
			}
			var kept *NamespaceLeftError
			if !errors.As(err, &kept) {
				t.Fatalf("detach left the namespace attach created and ended with: %v\n%s", err, report.String())
			}
			var objects *ObjectsLeftError
			var cfg *ConfigLeftError
			if errors.As(err, &objects) || errors.As(err, &cfg) || kept.LabelLost || kept.RecordStays || len(kept.Foreign) != len(hub) || len(kept.Dependents) != 0 {
				t.Errorf("the error: %v", err)
			}
			for _, s := range []string{
				"the namespace minosd-system, which attach created, is kept: it holds objects that are not attach's (",
				"It is still in the cluster, with attach's labels and the Pod Security label attach set: the cluster is not as it was before attach",
				"Attach's own objects in it are removed",
			} {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("the error does not say %q: %v", s, err)
				}
			}
			for _, s := range []string{
				"run \"minosctl detach\" again: it then removes the namespace",
				"\n  kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake label namespaces.v1. minosd-system app.kubernetes.io/part-of- app.kubernetes.io/managed-by-\n",
				"\n  kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake label namespaces.v1. minosd-system pod-security.kubernetes.io/enforce-\n",
			} {
				if !strings.Contains(kept.WayOut(), s) {
					t.Errorf("the way out does not say %q:\n%s", s, kept.WayOut())
				}
			}
			if !strings.Contains(report.String(), "left the namespace minosd-system: it holds objects that attach did not create:\n") {
				t.Errorf("the report:\n%s", report.String())
			}
			// What is attach's is gone, the Talos side included.
			if f.state("10.6.0.2").Enabled || f.has("ConfigMap", RecordConfigMap) || f.has("Deployment", AgentName) || f.has("ServiceAccount", AgentName) {
				t.Errorf("attach's own is left: feature %s, objects %v", f.state("10.6.0.2"), f.entries)
			}

			// A second run with the hub still there says the same and
			// changes nothing.
			f.mutations = nil
			if _, _, err := detachOf(t, a); !errors.As(err, &kept) || len(f.mutations) != 0 {
				t.Errorf("the second run: %v, changes %v", err, f.mutations)
			}
			// The hub goes: detach ends clean.
			for _, o := range hub {
				f.remove(o.APIVersion, o.Kind, o.Name)
			}
			if _, report, err := detachOf(t, a); err != nil || f.nsExists {
				t.Errorf("after the hub is gone: %v, the namespace is there: %v\n%s", err, f.nsExists, report)
			}
		})
	}
}

// TestDetachLeavesTheNamespaceItDidNotCreate: in a namespace without the
// label of attach, detach changes nothing at all: no object, no finalizer,
// no Talos configuration, whatever a record in it says. It ends with an
// error that names the way out. With the label back, it detaches.
func TestDetachLeavesTheNamespaceItDidNotCreate(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.nsLabeled = false
	// The owner's own objects under the names attach uses, one of them held.
	f.find("v1", "Secret", LinkSecret).Finalizers = []string{"example.com/the-owners"}
	f.mutations = nil
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NotAttachs || len(plan.Ours) != 0 || len(plan.Followers) != 0 || plan.NamespaceRemove {
		t.Errorf("the plan takes something in a namespace that is not attach's: ours %v, followers %v, the namespace goes: %v", plan.Ours, plan.Followers, plan.NamespaceRemove)
	}
	for _, c := range plan.Config {
		if c.Remove || !c.Blocked {
			t.Errorf("the plan would change the Talos configuration of %s on the word of a record in a namespace that is not attach's", c.Node)
		}
	}
	var listing bytes.Buffer
	plan.Print(&listing, true)
	if !strings.Contains(listing.String(), "THE NAMESPACE minosd-system IS NOT ATTACH'S") ||
		!strings.Contains(listing.String(), "Not created by attach, left alone:\n") || strings.Contains(listing.String(), "would remove it from this object") {
		t.Errorf("the dry run:\n%s", listing.String())
	}
	var out bytes.Buffer
	err = a.Detach(context.Background(), plan, &out)
	var foreign *ForeignNamespaceError
	if !errors.As(err, &foreign) {
		t.Fatalf("detach in a namespace that is not attach's ended with: %v\n%s", err, out.String())
	}
	if len(f.mutations) != 0 || len(f.patched) != 1 || !f.state("10.6.0.2").Enabled {
		t.Errorf("detach changed the cluster: %v; the feature: %s", f.mutations, f.state("10.6.0.2"))
	}
	if !f.has("Secret", LinkSecret) || !f.has("ServiceAccount", AgentName) || !f.has("ConfigMap", RecordConfigMap) {
		t.Errorf("objects are gone: %v", f.entries)
	}
	way := foreign.WayOut()
	if !strings.Contains(way, "kubectl --kubeconfig "+a.Kubeconfig+" --context admin@fake label namespaces.v1. minosd-system app.kubernetes.io/part-of=minosd\n") ||
		!strings.Contains(err.Error(), "Nothing was changed") {
		t.Errorf("the way out is not named:\n%v\n%s", err, way)
	}
	// A plan built while the label was there does not carry detach past the
	// label being gone: the namespace is read again.
	f.nsLabeled = true
	plan, err = a.BuildPlan(context.Background())
	if err != nil || plan.NotAttachs {
		t.Fatalf("the plan with the label: %v", err)
	}
	f.nsLabeled = false
	if err := a.Detach(context.Background(), plan, &out); !errors.As(err, &foreign) || len(f.mutations) != 0 {
		t.Errorf("a plan from before the label went: %v, changes %v", err, f.mutations)
	}
	// And when the label goes while detach is at work, the namespace is not
	// deleted at the end, and detach does not end as if it were done. The
	// label goes here as the last object is asked to go: that delete was
	// checked before, and nothing is changed after it.
	f.nsLabeled = true
	plan, err = a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Runner = &during{fakeCluster: f, before: "delete serviceaccounts.v1. " + AgentName + " ", do: func() { f.nsLabeled = false }}
	out.Reset()
	err = a.Detach(context.Background(), plan, &out)
	var kept *NamespaceLeftError
	if !errors.As(err, &kept) || !kept.LabelLost {
		t.Fatalf("detach, the label taken off on its way, ended with: %v\n%s", err, out.String())
	}
	if !f.nsExists || contains(f.mutations, "delete Namespace/"+Namespace) ||
		!strings.Contains(out.String(), "left the namespace minosd-system: it does not carry the label app.kubernetes.io/part-of=minosd\n") {
		t.Errorf("the namespace lost its label while detach ran, and: there %v, changes %v\n%s", f.nsExists, f.mutations, out.String())
	}
	if last := f.mutations[len(f.mutations)-1]; last != "delete ServiceAccount/"+AgentName || len(talosChanges(f)) != 0 || !f.has("ConfigMap", RecordConfigMap) || !f.state("10.6.0.2").Enabled {
		t.Errorf("detach went on after the label was gone: changes %v, the feature: %s", f.mutations, f.state("10.6.0.2"))
	}
	if !strings.Contains(kept.WayOut(), "\n  kubectl --kubeconfig "+a.Kubeconfig+" --context admin@fake label namespaces.v1. minosd-system app.kubernetes.io/part-of=minosd\n") ||
		!strings.Contains(err.Error(), "changed nothing after it saw that") {
		t.Errorf("the way out is not named:\n%v\n%s", err, kept.WayOut())
	}
	a.Runner = f
	// The way out: the label back.
	f.nsLabeled = true
	if _, report, err := detachOf(t, a); err != nil || f.nsExists || f.state("10.6.0.2").Enabled {
		t.Errorf("with the label back: %v\n%s", err, report)
	}
}

// TestDetachLeavesWhatWasChangedSinceAttach: a machine that no longer holds
// exactly what attach wrote was changed by someone since. Detach does not
// write over that, and says so.
func TestDetachLeavesWhatWasChangedSinceAttach(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster)
		says    string
		on      bool
	}{
		{"another namespace was added", func(f *fakeCluster) {
			f.conf["10.6.0.2"].field.namespaces = []string{Namespace, "backup"}
		}, `the feature is not as attach left it (it is the field, switched on, roles ["os:admin"], namespaces ["minosd-system" "backup"])`, true},
		{"another role was added", func(f *fakeCluster) {
			f.conf["10.6.0.2"].field.roles = []string{TalosRole, "os:reader"}
		}, "the feature is not as attach left it", true},
		{"it was switched off by hand", func(f *fakeCluster) {
			f.conf["10.6.0.2"].field.enabled = boolp(false)
		}, "the feature is off, though not as the record says it was before attach", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.13.12")
			c.prepare(f)
			before := f.conf["10.6.0.2"].feature()
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			plan.Print(&out, true)
			if !strings.Contains(out.String(), "10.6.0.2 (cp-1, Talos v1.13.12): not changed: "+c.says) {
				t.Errorf("the dry run does not say why:\n%s", out.String())
			}
			out.Reset()
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatal(err)
			}
			for _, mu := range f.mutations {
				if strings.HasPrefix(mu, "talos ") {
					t.Errorf("the Talos configuration was changed: %s", mu)
				}
			}
			if got := f.conf["10.6.0.2"].feature(); !got.equal(before) {
				t.Errorf("the feature is now %s", got)
			}
			if !strings.Contains(out.String(), "left the Talos configuration of 10.6.0.2 (cp-1, Talos v1.13.12): "+c.says) {
				t.Errorf("detach does not say why:\n%s", out.String())
			}
			if c.on != strings.Contains(out.String(), stillLetsIn) {
				t.Errorf("detach says, or does not say, what the feature still grants:\n%s", out.String())
			}
			// The agent, the record and the namespace go all the same.
			if f.nsExists {
				t.Error("the namespace is still there")
			}
		})
	}
}

// TestDetachWithTalosServiceAccountsOfOthers: what attach writes lets in
// its own namespace alone, so a Talos ServiceAccount elsewhere was never
// served by it. With the record proving that attach switched the feature
// on, detach puts the machine back, and names the others.
func TestDetachWithTalosServiceAccountsOfOthers(t *testing.T) {
	f, a, _, _ := attached(t, "v1.13.12")
	f.otherSAs = []string{"backup/etcd-backup-talos-secrets"}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	plan.Print(&out, true)
	if !strings.Contains(out.String(), "Talos ServiceAccounts that are not attach's: backup/etcd-backup-talos-secrets.") {
		t.Errorf("the dry run does not name them:\n%s", out.String())
	}
	if err := a.Detach(context.Background(), plan, &out); err != nil {
		t.Fatal(err)
	}
	if got := f.conf["10.6.0.2"].feature(); !got.equal(absent()) {
		t.Errorf("the feature is now %s", got)
	}
}

// TestDetachDecidesNothingItCannotRead: when a read fails there is no plan,
// and so nothing is removed.
func TestDetachDecidesNothingItCannotRead(t *testing.T) {
	for _, failOn := range []string{"get nodes", "api-resources", "get namespaces.v1. ",
		"--namespace " + Namespace + " -o json", "get secrets.v1. --namespace " + Namespace + " -o jsonpath", "get serviceaccounts.v1alpha1.talos.dev",
		"get customresourcedefinitions", "get apiservices", "get services.v1. ", "get endpointslices", "get ipaddresses",
		"get configmaps.v1. " + RemainInventory, "get configmaps.v1. " + RecordConfigMap} {
		f, a, _, _ := attached(t, "v1.14.5")
		f.mutations = nil
		f.failOn = failOn
		if plan, err := a.BuildPlan(context.Background()); err == nil {
			t.Errorf("a plan was built although %q failed: %+v", failOn, plan)
		}
		if len(f.mutations) != 0 {
			t.Errorf("%q failed and the cluster was changed: %v", failOn, f.mutations)
		}
	}
}

// TestNoDefaultCluster: without the named files nothing is run at all.
func TestNoDefaultCluster(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	good := f.access1()
	for name, a := range map[string]Access{
		"no kubeconfig":  {KubeContext: good.KubeContext, Talosconfig: good.Talosconfig, Runner: f},
		"no context":     {Kubeconfig: good.Kubeconfig, Talosconfig: good.Talosconfig, Runner: f},
		"no talosconfig": {Kubeconfig: good.Kubeconfig, KubeContext: good.KubeContext, Runner: f},
		"a kubeconfig that is not there": {Kubeconfig: good.Kubeconfig + ".none", KubeContext: good.KubeContext,
			Talosconfig: good.Talosconfig, Runner: f},
	} {
		if _, err := a.BuildPlan(context.Background()); err == nil {
			t.Errorf("%s: a plan was built", name)
		}
		if _, err := a.DetectLine(context.Background()); err == nil {
			t.Errorf("%s: the line was read", name)
		}
	}
	if len(f.seen) != 0 {
		t.Errorf("tools were run: %s", f.seen)
	}
}

// TestToolEnvironment: a tool never inherits a variable that names another
// cluster than the one given on the command line.
func TestToolEnvironment(t *testing.T) {
	t.Setenv("KUBECONFIG", "/somewhere/else")
	t.Setenv("TALOSCONFIG", "/somewhere/else")
	t.Setenv("MINOSD_TEST_KEPT", "yes")
	env := strings.Join(toolEnv(), "\n")
	if strings.Contains(env, "KUBECONFIG=") || strings.Contains(env, "TALOSCONFIG=") {
		t.Error("KUBECONFIG or TALOSCONFIG reaches the tools")
	}
	if !strings.Contains(env, "MINOSD_TEST_KEPT=yes") {
		t.Error("the rest of the environment is lost")
	}
}

// TestPipeKeepsNothing runs a real pipe: what the first command prints
// reaches the second and no one else, and a failure says nothing of it.
func TestPipeKeepsNothing(t *testing.T) {
	dir := t.TempDir()
	got := filepath.Join(dir, "got")
	r := ExecRunner{}
	err := r.Pipe(context.Background(), "/bin/sh", []string{"-c", "printf %s " + tokenMarker}, []string{"-c", "cat > " + got})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(got); string(b) != tokenMarker {
		t.Fatalf("the second command received %q", b)
	}
	err = r.Pipe(context.Background(), "/bin/sh", []string{"-c", "printf %s " + tokenMarker + "; echo " + tokenMarker + " >&2; exit 3"}, []string{"-c", "cat >/dev/null; echo " + tokenMarker + " >&2"})
	if err == nil {
		t.Fatal("a failed first command passed")
	}
	// The arguments of this test carry the marker; a real call carries the
	// path. What the commands printed must not be in the error.
	var te *ToolError
	if !asToolError(err, &te) || strings.Contains(te.Stderr, tokenMarker) {
		t.Errorf("the error repeats what the commands printed: %v", err)
	}
	if err := r.Pipe(context.Background(), "/bin/sh", []string{"-c", "true"}, []string{"-c", "cat >/dev/null; exit 4"}); err == nil {
		t.Fatal("a failed second command passed")
	}
}

func asToolError(err error, target **ToolError) bool {
	te, ok := err.(*ToolError)
	if ok {
		*target = te
	}
	return ok
}

// olderAgentManifest is agent.yaml as minosctl wrote it before attach
// created the agent's Secret for the hub and its Lease: the Role minosd-agent
// allowed "create" for Secrets and Leases, and neither object was there. The
// file is the same for both Talos lines, then and now
// (TestAgentManifestIsTheSameOnBothLines).
const olderAgentManifest = "testdata/older/agent-1.14.yaml"

// TestAgentManifestIsTheSameOnBothLines: agent.yaml does not depend on the
// Talos line, so one copy of the earlier manifest stands for both.
func TestAgentManifestIsTheSameOnBothLines(t *testing.T) {
	var files [][]byte
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m.file(FileAgent))
	}
	if !bytes.Equal(files[0], files[1]) {
		t.Error("agent.yaml differs between the Talos lines: testdata/older needs a copy for each")
	}
}

// earlierAttached returns a cluster as "attach --apply" of the earlier
// version left it: attached, with the record, with the earlier agent.yaml
// applied under attach's own field manager, so that the Role minosd-agent
// allows "create", and without the Secret for the hub and the Lease, which
// that version did not create.
func earlierAttached(t *testing.T, version string) (*fakeCluster, *Access, *Material) {
	t.Helper()
	f, a, m, _ := attached(t, version)
	if _, err := f.apply(olderAgentManifest, nil, false); err != nil {
		t.Fatal(err)
	}
	f.remove("v1", "Secret", LinkSecret)
	f.remove("coordination.k8s.io/v1", "Lease", AgentName)
	// The cluster is in the old shape, or the tests on it prove nothing.
	if rules := strings.Join(f.roleVerbs[AgentName], "; "); !strings.Contains(rules, "create") {
		t.Fatalf("the earlier manifest does not allow create: %s", rules)
	}
	if !f.agentMay("create", "secrets") || !f.agentMay("create", "leases") {
		t.Fatal("under the earlier Role the model does not let the agent create")
	}
	if f.has("Secret", LinkSecret) || f.has("Lease", AgentName) {
		t.Fatal("the earlier shape already holds the agent's objects")
	}
	f.mutations = nil
	return f, a, m
}

// agentCreated puts into the cluster what an agent could create under the
// earlier Role: its Secret and its Lease, without the labels of attach.
func agentCreated(f *fakeCluster, filled bool) {
	f.add(obj{APIVersion: "v1", Kind: "Secret", Name: LinkSecret})
	f.add(obj{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Name: AgentName})
	if filled {
		f.content["Secret/"+LinkSecret], f.content["Lease/"+AgentName] = 2, 1
	}
}

func applyAgain(t *testing.T, f *fakeCluster, a *Access, m *Material) (string, error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "again")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := a.Apply(context.Background(), m, dir, &out)
	if err == nil {
		ownersCopy(t, a, dir)
	}
	return out.String(), err
}

// TestAttachAgainBringsAnEarlierAttachToTheNewShape: a cluster attached
// with an earlier minosctl has the Role that allowed "create". Attach run
// again, with material written by this version, replaces the Role, creates
// the two objects or keeps them with what they hold, changes no machine
// and keeps the record; detach then leaves nothing.
func TestAttachAgainBringsAnEarlierAttachToTheNewShape(t *testing.T) {
	cases := []struct {
		name string
		// between is what happened in the cluster between the two runs.
		between func(*fakeCluster)
		kept    bool
	}{
		{"nothing was created under the old Role", func(*fakeCluster) {}, false},
		{"both objects were created under the old Role, empty", func(f *fakeCluster) { agentCreated(f, false) }, false},
		{"both objects were created under the old Role, and filled", func(f *fakeCluster) { agentCreated(f, true) }, true},
		// The earlier agent.yaml was applied with plain "kubectl apply", or
		// the Role was edited by hand: another field manager owns its rules.
		{"another field manager owns the rules of the Role", func(f *fakeCluster) {
			f.otherManager["Role/"+AgentName] = "kubectl-client-side-apply"
			f.otherManager["RoleBinding/"+AgentName] = "kubectl-edit"
			f.otherManager["ServiceAccount/"+AgentName] = "kubectl-edit"
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, m := earlierAttached(t, "v1.14.5")
			c.between(f)
			record := f.record

			out, err := applyAgain(t, f, a, m)
			if err != nil {
				t.Fatalf("attach again: %v\n%s", err, out)
			}
			for name, rules := range f.roleVerbs {
				for _, r := range rules {
					// Get and update of what the agent keeps; get alone of its
					// own Deployment.
					if !strings.HasSuffix(r, ": [get update]") && r != "[deployments]["+AgentName+"]: [get]" {
						t.Errorf("after attach again the Role %s still holds the rule %s", name, r)
					}
				}
			}
			if f.agentMay("create", "secrets") || f.agentMay("create", "leases") {
				t.Error("after attach again the agent's account may still create")
			}
			for _, want := range []obj{
				{APIVersion: "v1", Kind: "Secret", Name: LinkSecret, PartOf: PartOf},
				{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Name: AgentName, PartOf: PartOf},
			} {
				found := false
				for _, e := range f.entries {
					found = found || (e.is(want.object()) && e.PartOf == want.PartOf)
				}
				if !found {
					t.Errorf("after attach again %s is not in the cluster with the label of attach", want.object().ref())
				}
			}
			// One line for each object that was kept with what it holds, and
			// none where nothing was there to keep.
			for _, line := range []string{
				"kept Secret minosd-system/minosd-agent-link as it is: it holds 2 keys, the record says that this cluster was attached before",
				"kept Lease.coordination.k8s.io minosd-system/minosd-agent as it is: it has a holder, the record says that this cluster was attached before",
			} {
				if strings.Contains(out, line) != c.kept {
					t.Errorf("attach again says, or does not say, %q:\n%s", line, out)
				}
			}
			if c.kept && (f.content["Secret/"+LinkSecret] != 2 || f.content["Lease/"+AgentName] != 1) {
				t.Errorf("attach again changed what the agent's objects hold: %v", f.content)
			}
			if f.record != record {
				t.Errorf("attach again rewrote the record:\n%s\nwas:\n%s", f.record, record)
			}
			// The record did not change, and attach says that, not "recorded".
			if !strings.Contains(out, "the record of an earlier attach is kept as it was (ConfigMap minosd-system/minosd-attach-record") || strings.Contains(out, "recorded what") {
				t.Errorf("attach again does not say that the record is kept as it was:\n%s", out)
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("attach again changed the Talos configuration: %v", got)
			}
			for _, mu := range f.mutations {
				if strings.HasPrefix(mu, "delete ") {
					t.Errorf("attach again deleted something: %s", mu)
				}
			}

			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Foreign) != 0 {
				t.Errorf("detach takes for foreign: %v", plan.Foreign)
			}
			var report bytes.Buffer
			if err := a.Detach(context.Background(), plan, &report); err != nil {
				t.Fatalf("detach: %v\n%s", err, report.String())
			}
			if f.nsExists || len(f.entries) != 0 || f.state("10.6.0.2").Enabled {
				t.Errorf("left behind: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.state("10.6.0.2"))
			}
		})
	}
}

// TestDetachOfAnEarlierAttach: detach of this version, on a cluster that an
// earlier minosctl attached and that was never brought to the new shape,
// removes what is there and misses nothing: also a Secret and a Lease the
// agent created itself under the earlier Role, which carry no label of
// attach and are attach's by their names alone.
func TestDetachOfAnEarlierAttach(t *testing.T) {
	cases := []struct {
		name    string
		between func(*fakeCluster)
		deletes []string
	}{
		{"neither object is there", func(*fakeCluster) {}, nil},
		{"the agent created both under the earlier Role", func(f *fakeCluster) { agentCreated(f, true) },
			[]string{"delete Secret/" + LinkSecret, "delete Lease/" + AgentName}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _ := earlierAttached(t, "v1.14.5")
			c.between(f)
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Foreign) != 0 {
				t.Errorf("detach takes for foreign: %v", plan.Foreign)
			}
			var out bytes.Buffer
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("detach: %v\n%s", err, out.String())
			}
			// Deleted by detach, by name: the model fails the test if the
			// namespace is deleted while it still holds one of them.
			for _, want := range c.deletes {
				if !contains(f.mutations, want) {
					t.Errorf("detach did not %s:\n%s", want, strings.Join(f.mutations, "\n"))
				}
			}
			if !contains(f.mutations, "delete Namespace/"+Namespace) {
				t.Errorf("detach did not delete the namespace:\n%s", out.String())
			}
			if f.nsExists || len(f.entries) != 0 || f.state("10.6.0.2").Enabled {
				t.Errorf("left behind: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.state("10.6.0.2"))
			}
		})
	}
}

// TestAnObjectCreatedUnderTheEarlierRoleKeepsTheNamespace: under the Role
// of the earlier version the agent's account could create a Secret or a
// Lease of any name. One that is not a name of the inventory and carries no
// label of attach is not attach's: detach names it, leaves it, leaves the
// namespace and ends with an error that says so; attach run again refuses
// to share the namespace with it.
func TestAnObjectCreatedUnderTheEarlierRoleKeepsTheNamespace(t *testing.T) {
	f, a, m := earlierAttached(t, "v1.14.5")
	f.add(obj{APIVersion: "v1", Kind: "Secret", Name: "made-by-the-agent"})

	out, err := applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "attach did not create (Secret minosd-system/made-by-the-agent): attach will not share it") {
		t.Errorf("attach again over an object the inventory does not name: %v\n%s", err, out)
	}
	if len(f.mutations) != 0 {
		t.Errorf("attach again changed the cluster before it refused: %v", f.mutations)
	}

	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var listing bytes.Buffer
	plan.Print(&listing, true)
	if !strings.Contains(listing.String(), "Not created by attach, left alone:\n  Secret minosd-system/made-by-the-agent\n") {
		t.Errorf("the dry run does not name it:\n%s", listing.String())
	}
	var report bytes.Buffer
	var kept *NamespaceLeftError
	if err := a.Detach(context.Background(), plan, &report); !errors.As(err, &kept) || len(kept.Foreign) != 1 || kept.Foreign[0].Name != "made-by-the-agent" {
		t.Fatalf("detach: %v\n%s", err, report.String())
	}
	if !f.nsExists || !f.has("Secret", "made-by-the-agent") {
		t.Error("detach removed an object the inventory does not name, or the namespace that holds it")
	}
	if !strings.Contains(report.String(), "left the namespace minosd-system: it holds objects that attach did not create:\n  Secret minosd-system/made-by-the-agent\n") {
		t.Errorf("detach does not name it:\n%s", report.String())
	}
	if f.state("10.6.0.2").Enabled {
		t.Error("the feature is still on")
	}
}

// TestAttachAsksTheClusterWhatTheAgentMayDo: after its Roles are applied,
// attach asks the cluster itself whether the agent's account may create,
// and stops before it starts the agent when it may.
func TestAttachAsksTheClusterWhatTheAgentMayDo(t *testing.T) {
	for _, resource := range []string{"secrets", "leases"} {
		t.Run(resource, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			f.alsoMayCreate[resource] = true // a binding that is not attach's
			a := f.access1()
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAgain(t, f, a, m)
			if err == nil || !strings.Contains(err.Error(), "may still create "+resource+" in minosd-system after its Roles were applied") ||
				!strings.Contains(err.Error(), "The agent was not started by this run") {
				t.Fatalf("attach: %v\n%s", err, out)
			}
			if f.has("Deployment", AgentName) || contains(f.mutations, "apply Deployment/"+AgentName) {
				t.Error("the agent was started although its account may create")
			}
			if strings.Contains(out, "may not create") {
				t.Errorf("attach reports the opposite:\n%s", out)
			}
		})
	}
	// And when the cluster does not answer with a clean yes or no, attach
	// does not take that for a no: not when the question fails, not when
	// the owner's account may not ask it, not when an authorizer could not
	// decide, and not for an answer that says both, or nothing.
	unclear := []struct {
		name    string
		prepare func(*fakeCluster)
		says    string
	}{
		{"the question fails", func(f *fakeCluster) { f.failOn = "create -f - -o json" }, "the fake was told to fail"},
		{"the owner may not ask", func(f *fakeCluster) { f.reviewForbidden = true }, `cannot create resource "subjectaccessreviews"`},
		{"an evaluation error next to a no", func(f *fakeCluster) {
			f.reviewStatus = map[string]any{"allowed": false, "evaluationError": "webhook authorizer: context deadline exceeded"}
		}, "its answer carries an evaluation error"},
		{"an evaluation error next to a yes", func(f *fakeCluster) {
			f.reviewStatus = map[string]any{"allowed": true, "evaluationError": "x"}
		}, "its answer carries an evaluation error"},
		{"allowed and denied", func(f *fakeCluster) { f.reviewStatus = map[string]any{"allowed": true, "denied": true} }, "a clean yes or no"},
		{"no status", func(f *fakeCluster) { f.reviewStatus = map[string]any{} }, "a clean yes or no"},
		{"a status that does not say", func(f *fakeCluster) { f.reviewStatus = map[string]any{"reason": "no opinion"} }, "a clean yes or no"},
		{"a status of another shape", func(f *fakeCluster) { f.reviewStatus = map[string]any{"allowed": "false"} }, "a clean yes or no"},
	}
	for _, c := range unclear {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			c.prepare(f)
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAgain(t, f, f.access1(), m)
			if err == nil || !strings.Contains(err.Error(), "asking the cluster whether the agent's account may create secrets") || !strings.Contains(err.Error(), c.says) ||
				!strings.Contains(err.Error(), "No machine was changed by this run. The agent was not started by this run") {
				t.Errorf("attach: %v\n%s", err, out)
			}
			if strings.Contains(err.Error(), "context deadline exceeded") {
				t.Errorf("the cluster's own words are repeated: %v", err)
			}
			// Nothing of a machine was touched, and no agent was started.
			if len(f.patched) != 0 || f.state("10.6.0.2").Enabled || f.has("Deployment", AgentName) || f.has("Secret", JoinTokenSecret) {
				t.Errorf("the cluster did not answer, and attach went on: %v", f.mutations)
			}
		})
	}
	// A clean no next to "denied" is a no.
	f := newFakeCluster(t, "v1.14.5")
	f.reviewStatus = map[string]any{"allowed": false, "denied": true, "reason": "RBAC: not allowed"}
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := applyAgain(t, f, f.access1(), m); err != nil {
		t.Errorf("attach with a clean no: %v\n%s", err, out)
	}

	// Attach again, over an agent that runs: when it stops, it says that
	// the earlier agent is still there.
	f, a, m, _ := attached(t, "v1.14.5")
	f.reviewForbidden = true
	out, err := applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "THE AGENT OF AN EARLIER ATTACH IS IN THE CLUSTER AND KEEPS RUNNING (Deployment.apps minosd-system/minosd-agent): \"minosctl detach\" removes it") {
		t.Errorf("attach again, stopped at the question: %v\n%s", err, out)
	}
}

// TestAttachDoesNotForceWhatIsNotItsOwn: a field someone else wrote in an
// object that holds the agent's content, or what the owner gave, stops
// attach. By then the Roles are already what this version writes: no
// failure leaves an earlier Role with "create" in place.
func TestAttachDoesNotForceWhatIsNotItsOwn(t *testing.T) {
	for _, key := range []string{"Secret/" + LinkSecret, "Secret/" + DigestKeySecret, "Lease/" + AgentName,
		"Deployment/" + AgentName, "ConfigMap/" + HubConfigMap, "ServiceAccount/" + TalosServiceAccount} {
		t.Run(key, func(t *testing.T) {
			f, a, m := earlierAttached(t, "v1.14.5")
			agentCreated(f, true)
			f.otherManager[key] = "someone-else"
			out, err := applyAgain(t, f, a, m)
			if err == nil || !strings.Contains(err.Error(), `conflict with "someone-else": `+key) || !strings.Contains(err.Error(), "attach does not take it over") {
				t.Fatalf("attach again: %v\n%s", err, out)
			}
			if contains(f.mutations, "apply "+key) {
				t.Errorf("attach wrote over %s", key)
			}
			if f.agentMay("create", "secrets") || f.agentMay("create", "leases") {
				t.Error("attach failed and left the earlier Role, with create, in place")
			}
		})
	}
}

// TestSplitAgentManifest pins which objects attach takes by force: those
// that bound the agent, and never one that holds the agent's content or
// what the owner gave.
func TestSplitAgentManifest(t *testing.T) {
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	bounds, rest, deployment, err := splitAgentManifest(m.file(FileAgent))
	if err != nil {
		t.Fatal(err)
	}
	names := func(content []byte) string {
		var out []string
		for _, d := range documents(t, content) {
			out = append(out, fmt.Sprintf("%v %v/%v", d["apiVersion"], d["kind"], at(t, d, "metadata", "name")))
		}
		return strings.Join(out, "\n")
	}
	wantBounds := strings.Join([]string{
		"v1 ServiceAccount/minosd-agent",
		"rbac.authorization.k8s.io/v1 Role/minosd-agent",
		"rbac.authorization.k8s.io/v1 RoleBinding/minosd-agent",
		"rbac.authorization.k8s.io/v1 Role/minosd-agent-components",
		"rbac.authorization.k8s.io/v1 RoleBinding/minosd-agent-components",
		"rbac.authorization.k8s.io/v1 ClusterRole/minosd-agent-nodes",
		"rbac.authorization.k8s.io/v1 ClusterRoleBinding/minosd-agent-nodes",
		"rbac.authorization.k8s.io/v1 Role/minosd-agent-digest-key",
		"rbac.authorization.k8s.io/v1 RoleBinding/minosd-agent-digest-key",
		"networking.k8s.io/v1 NetworkPolicy/minosd-agent",
	}, "\n")
	wantRest := strings.Join([]string{
		"talos.dev/v1alpha1 ServiceAccount/minosd-agent-talos-secrets",
		"v1 Secret/minosd-agent-link",
		"coordination.k8s.io/v1 Lease/minosd-agent",
		"v1 Secret/minosd-agent-digest-key",
		"v1 ConfigMap/minosd-agent-hub",
	}, "\n")
	if got := names(bounds); got != wantBounds {
		t.Errorf("applied with force:\n%s\nwant:\n%s", got, wantBounds)
	}
	if got := names(rest); got != wantRest {
		t.Errorf("applied without force:\n%s\nwant:\n%s", got, wantRest)
	}
	// The agent itself is a part of its own: it is applied last.
	if got := names(deployment); got != "apps/v1 Deployment/minosd-agent" {
		t.Errorf("applied last:\n%s", got)
	}
	// Nothing is lost or doubled on the way.
	if len(documents(t, bounds))+len(documents(t, rest))+len(documents(t, deployment)) != len(documents(t, m.file(FileAgent))) {
		t.Error("the three parts do not add up to agent.yaml")
	}
	if _, _, _, err := splitAgentManifest([]byte("---\n# nothing\n---\nkind: Role\n")); err == nil {
		t.Error("a manifest with a document that is not an object was split")
	}
}

// TestFirstAttachRefusesAnObjectThatHoldsSomething: without a record of an
// earlier attach, an object the agent writes into that is already there
// with content is not taken over: nothing says whose key or whose hold on
// the Lease it is. Attach names it and changes nothing.
func TestFirstAttachRefusesAnObjectThatHoldsSomething(t *testing.T) {
	cases := []struct {
		entry   obj
		content string
		says    string
	}{
		{obj{APIVersion: "v1", Kind: "Secret", Name: LinkSecret, PartOf: PartOf}, "Secret/" + LinkSecret,
			"Secret minosd-system/minosd-agent-link is already in the cluster and it holds 1 key, and no record"},
		{marked(obj{APIVersion: "v1", Kind: "Secret", Name: DigestKeySecret}), "Secret/" + DigestKeySecret,
			"Secret minosd-system/minosd-agent-digest-key is already in the cluster and it holds 1 key, and no record"},
		{obj{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Name: AgentName, PartOf: PartOf}, "Lease/" + AgentName,
			"Lease.coordination.k8s.io minosd-system/minosd-agent is already in the cluster and it has a holder, and no record"},
	}
	for _, c := range cases {
		t.Run(c.content, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			f.nsExists, f.nsLabeled = true, true
			f.add(c.entry)
			f.content[c.content] = 1
			a := f.access1()
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAgain(t, f, a, m)
			if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "Nothing was changed") ||
				!strings.Contains(err.Error(), "(kubectl --kubeconfig "+a.Kubeconfig+" --context admin@fake delete "+fakeResource(t, c.entry.object())+" "+c.entry.Name+" --namespace minosd-system)") {
				t.Fatalf("attach: %v\n%s", err, out)
			}
			if len(f.mutations) != 0 {
				t.Errorf("attach changed the cluster before it refused: %v", f.mutations)
			}

			// The same object, empty, is what an attach by hand of this
			// version leaves: it is taken, and nothing is said of keeping.
			f.content[c.content] = 0
			out, err = applyAgain(t, f, a, m)
			if err != nil {
				t.Fatalf("attach over an empty object: %v\n%s", err, out)
			}
			if strings.Contains(out, "kept ") {
				t.Errorf("attach says it kept something of an empty object:\n%s", out)
			}
		})
	}
}

// TestApplyOverAnAttachByHand: a cluster attached by hand has no record and
// holds the feature exactly as attach writes it. "attach --apply" cannot
// know who switched it on: its record says that attach changed nothing, it
// says so where it cannot be missed, and detach then leaves the feature on
// and says how to switch it off.
func TestApplyOverAnAttachByHand(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f := newFakeCluster(t, version)
			line, _ := LineOf(version)
			// By hand, as STEPS.md says: the patch, the namespace, the agent.
			f.setOn("10.6.0.2", []string{TalosRole}, []string{Namespace})
			f.crd, f.invKey, f.svc = true, true, true
			a := f.access1()
			m, err := render(testParams(t, line), testNow)
			if err != nil {
				t.Fatal(err)
			}
			byHand := filepath.Join(t.TempDir(), "by-hand")
			if err := m.Write(byHand); err != nil {
				t.Fatal(err)
			}
			// The agent.yaml is the one of the earlier version, whose Role
			// allowed "create".
			for _, file := range []string{filepath.Join(byHand, FileNamespace), olderAgentManifest} {
				if _, err := f.apply(file, nil, false); err != nil {
					t.Fatal(err)
				}
			}
			if f.has("ConfigMap", RecordConfigMap) || !f.agentMay("create", "secrets") {
				t.Fatal("the cluster is not as an attach by hand of the earlier version left it")
			}
			f.mutations = nil

			// On 1.14 the steps are not shown, as "minosctl attach" without
			// --verbose does it: what must be read goes to Notices all the
			// same.
			var notices bytes.Buffer
			if line == Line114 {
				a.Notices = &notices
			}
			steps, err := applyAgain(t, f, a, m)
			out := steps + notices.String()
			if err != nil {
				t.Fatalf("attach --apply over an attach by hand: %v\n%s", err, out)
			}
			notice := `NOTE, 10.6.0.2 (cp-1): "minosctl detach" WILL LEAVE Talos API access from Kubernetes ON on this machine.`
			if strings.Count(out, notice) != 2 || !strings.HasSuffix(strings.TrimSpace(out), stillLetsIn+".") {
				t.Errorf("attach does not say twice, and last, that detach will leave the feature on:\n%s", out)
			}
			if a.Notices != nil && (strings.Count(notices.String(), notice) != 1 || !strings.Contains(notices.String(), "NOT IN THE "+FileRecord+" OF THIS RUN") ||
				!strings.HasSuffix(strings.TrimSpace(notices.String()), stillLetsIn+".")) {
				t.Errorf("what must be read is not all in Notices:\n%s", notices.String())
			}
			rec, err := parseRecord([]byte(f.record))
			if err != nil || len(rec.Machines) != 1 || rec.Machines[0].Wrote != WroteNothing || !rec.Machines[0].Prior.equal(ours(line)) {
				t.Fatalf("the record: %v, %s", err, f.record)
			}
			if f.agentMay("create", "secrets") || f.agentMay("create", "leases") {
				t.Error("after attach --apply the agent's account may still create")
			}

			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			// Attach wrote nothing about this machine into a file of the
			// owner's, so detach leaves it and does not end clean.
			if a.OwnersRecord != nil || !strings.Contains(out, "NOT IN THE "+FileRecord+" OF THIS RUN: 10.6.0.2 (cp-1)") {
				t.Errorf("attach wrote a record file about a machine it did not switch on, or does not say that it wrote none:\n%s", out)
			}
			if !strings.Contains(listing.String(), "NOT CHANGED BACK by this command") || !strings.Contains(listing.String(), ByHandPatches) {
				t.Errorf("the dry run does not say how to switch the feature off by hand:\n%s", listing.String())
			}
			var report bytes.Buffer
			var left *ConfigLeftError
			if err := a.Detach(context.Background(), plan, &report); !errors.As(err, &left) {
				t.Fatalf("detach: %v\n%s", err, report.String())
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("detach changed the Talos configuration: %v", got)
			}
			if !f.state("10.6.0.2").Enabled {
				t.Error("detach switched the feature off without a record that attach switched it on")
			}
			if !strings.Contains(report.String(), "DID NOT change back the Talos configuration of 10.6.0.2") || !strings.Contains(report.String(), stillLetsIn) {
				t.Errorf("detach does not say that the feature stays on:\n%s", report.String())
			}
			if !f.nsExists || f.record == "" {
				t.Error("the namespace or the record is gone while the machine holds attach's form")
			}
		})
	}
}

// TestAttachRefusesWhatIsBeingDeleted: nothing is applied into a namespace
// that is on its way out, or onto an object of the inventory that is.
func TestAttachRefusesWhatIsBeingDeleted(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	f.mutations = nil
	f.find("v1", "Secret", LinkSecret).Terminating = true
	f.find("v1", "Secret", LinkSecret).Finalizers = []string{"example.com/held"}
	out, err := applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "Secret minosd-system/minosd-agent-link is being deleted and is not gone yet") {
		t.Errorf("attach onto an object that is being deleted: %v\n%s", err, out)
	}
	f.nsTerminating = true
	out, err = applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "the namespace minosd-system is being deleted and is not gone yet") {
		t.Errorf("attach into a namespace that is being deleted: %v\n%s", err, out)
	}
	if len(f.mutations) != 0 {
		t.Errorf("attach changed the cluster before it refused: %v", f.mutations)
	}
}

// Attach again over a cluster in the manage mode changes nothing and says
// how to choose: leave the manage mode, or apply manage.yaml again after.
func TestAttachAgainOverTheManageModeRefuses(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	f.mutations = nil
	dir := filepath.Join(t.TempDir(), "again")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := a.Apply(context.Background(), m, dir, &out)
	if err == nil {
		t.Fatal("attach again over the manage mode went ahead")
	}
	for _, want := range []string{
		"the agent is in the manage mode",
		"To attach again, run \"minosctl manage off\" first, or delete them yourself (",
		"--field-selector=metadata.name=" + ManageRBAC + ": only what carries attach's mark) and attach again: that leaves the agent in the observe mode.",
		"To stay in the manage mode, apply manage.yaml again after it (\"kubectl apply --server-side --field-manager=minosctl -f manage.yaml\").",
		"Nothing was changed",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	for _, mu := range f.mutations {
		if !strings.HasPrefix(mu, "get ") {
			t.Errorf("attach again over the manage mode changed the cluster: %s", mu)
		}
	}
	// Without the Role, the manage mode's ClusterRole still refuses it.
	f.remove("rbac.authorization.k8s.io/v1", "RoleBinding", ManageRBAC)
	f.remove("rbac.authorization.k8s.io/v1", "Role", ManageRBAC)
	f.mutations = nil
	dirC := filepath.Join(t.TempDir(), "againC")
	if err := m.Write(dirC); err != nil {
		t.Fatal(err)
	}
	err = a.Apply(context.Background(), m, dirC, &out)
	if err == nil || !strings.Contains(err.Error(), "ClusterRoleBinding.rbac.authorization.k8s.io "+ManageRBAC+" is in the cluster") || !strings.Contains(err.Error(), "minosctl manage off") {
		t.Fatalf("attach again over the manage mode's ClusterRole: %v", err)
	}
	for _, mu := range f.mutations {
		if !strings.HasPrefix(mu, "get ") {
			t.Errorf("attach again over the manage mode's ClusterRole changed the cluster: %s", mu)
		}
	}
	// Back in the observe mode, attach again goes ahead.
	f.clusterObjs = nil
	dir2 := filepath.Join(t.TempDir(), "again2")
	if err := m.Write(dir2); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.Apply(context.Background(), m, dir2, &out); err != nil {
		t.Fatalf("attach again in the observe mode: %v\n%s", err, out.String())
	}
}

// TestAttachRefusesAKeptIdentityWithNoAgent: a cluster attached before
// whose agent Deployment is gone while the agent's identity for a hub is
// still kept (a detach cut after its first step) is refused before any
// change: nothing says whose identity it is. With the agent there, the
// same identity is kept, as an attach again repairs it.
func TestAttachRefusesAKeptIdentityWithNoAgent(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	f.content["Secret/"+LinkSecret] = 2
	f.remove("apps/v1", "Deployment", AgentName)
	f.mutations = nil
	out, err := applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "Secret minosd-system/minosd-agent-link is kept by an earlier attach (it holds 2 keys) and no agent Deployment") ||
		!strings.Contains(err.Error(), "put the agent back") || !strings.Contains(err.Error(), "delete secrets.v1. minosd-agent-link") ||
		!strings.Contains(err.Error(), "a join token or link that was not used") || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("attach: %v\n%s", err, out)
	}
	if len(f.mutations) != 0 {
		t.Errorf("attach changed the cluster before it refused: %v", f.mutations)
	}

	f, a, m, _ = attached(t, "v1.14.5")
	f.content["Secret/"+LinkSecret] = 2
	out, err = applyAgain(t, f, a, m)
	if err != nil || !strings.Contains(out, "kept Secret minosd-system/minosd-agent-link as it is") {
		t.Fatalf("attach again with the agent there: %v\n%s", err, out)
	}
}
