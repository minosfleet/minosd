package attach

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// What holds an object back from being deleted, and what detach does about
// it. The agent's account may update three objects of the inventory, and
// "update" reaches all of an object: its finalizers, its owner references,
// its labels. None of that may keep detach from putting the Talos
// configuration back.

// shortWait makes a wait that is expected to run out run out quickly.
func shortWait(t *testing.T) {
	t.Helper()
	old := waitFor
	waitFor = 20 * time.Millisecond
	t.Cleanup(func() { waitFor = old })
}

// theAgents are the three objects the agent's account may update.
var theAgents = []obj{
	{APIVersion: "v1", Kind: "Secret", Name: LinkSecret},
	{APIVersion: "v1", Kind: "Secret", Name: DigestKeySecret},
	{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Name: AgentName},
}

func detachOf(t *testing.T, a *Access) (listing, report string, err error) {
	t.Helper()
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var l, r bytes.Buffer
	plan.Print(&l, true)
	err = a.Detach(context.Background(), plan, &r)
	return l.String(), r.String(), err
}

// TestDetachRemovesAFinalizerFromItsOwnObject: a finalizer on an object the
// inventory names, as the agent's account can put one on each of its three
// objects, is named by the dry run, removed by detach, which says so, and
// detach ends clean: nothing left, the Talos configuration back.
func TestDetachRemovesAFinalizerFromItsOwnObject(t *testing.T) {
	held := append([]obj{}, theAgents...)
	// And on objects only the owner's own hand could reach: the same rule.
	held = append(held,
		obj{APIVersion: "apps/v1", Kind: "Deployment", Name: AgentName},
		obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: AgentName},
		obj{APIVersion: "v1", Kind: "ConfigMap", Name: RecordConfigMap})
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		for _, target := range held {
			t.Run(version+"/"+target.Kind+"/"+target.Name, func(t *testing.T) {
				f, a, _, _ := attached(t, version)
				e := f.find(target.APIVersion, target.Kind, target.Name)
				e.Finalizers = []string{"example.com/planted", "example.com/second"}
				f.mutations = nil

				listing, report, err := detachOf(t, a)
				ref := e.object().ref()
				if !strings.Contains(listing, ref+"\n      CARRIES THE FINALIZER example.com/planted, example.com/second: detach would remove it from this object when it deleted the object.") &&
					!strings.Contains(listing, "(ConfigMap minosd-system/minosd-attach-record), after the Talos configuration.\n      CARRIES THE FINALIZER example.com/planted, example.com/second: detach would remove it") {
					t.Errorf("the dry run does not name the finalizer on %s:\n%s", ref, listing)
				}
				if err != nil {
					t.Fatalf("detach: %v\n%s", err, report)
				}
				if !strings.Contains(report, "removed the finalizer example.com/planted, example.com/second from "+ref+": attach owns this object") {
					t.Errorf("detach does not say which finalizers it removed from %s:\n%s", ref, report)
				}
				// One object lost its finalizers, and no other was touched.
				var patched []string
				for _, mu := range f.mutations {
					if strings.HasPrefix(mu, "unfinalize ") {
						patched = append(patched, mu)
					}
				}
				if len(patched) != 1 || patched[0] != "unfinalize "+target.Kind+"/"+target.Name {
					t.Errorf("finalizers were removed from: %v", patched)
				}
				if f.nsExists || len(f.entries) != 0 || f.state("10.6.0.2").Enabled {
					t.Errorf("left behind: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.state("10.6.0.2"))
				}
			})
		}
	}
}

// TestDetachLeavesTheCollectorsFinalizers: the two finalizers of
// Kubernetes's garbage collector are not detach's to remove. Next to a
// finalizer that holds the object they stay in the list detach writes, and
// the delete itself deals with them.
func TestDetachLeavesTheCollectorsFinalizers(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.find("coordination.k8s.io/v1", "Lease", AgentName).Finalizers = []string{"foregroundDeletion", "example.com/planted", "orphan"}
	// Alone, they need no patch at all.
	f.find("v1", "Secret", DigestKeySecret).Finalizers = []string{"orphan"}
	f.mutations = nil
	listing, report, err := detachOf(t, a)
	if err != nil {
		t.Fatalf("detach: %v\n%s", err, report)
	}
	if !strings.Contains(listing, "carries foregroundDeletion, orphan, which Kubernetes's garbage collector sets and removes itself: left to it") {
		t.Errorf("the dry run does not say that the collector's finalizers are left:\n%s", listing)
	}
	if !strings.Contains(report, "removed the finalizer example.com/planted from Lease.coordination.k8s.io minosd-system/minosd-agent") {
		t.Errorf("detach does not say what it removed:\n%s", report)
	}
	for _, mu := range f.mutations {
		if mu == "unfinalize Secret/"+DigestKeySecret {
			t.Error("detach patched an object that carries only a finalizer of the garbage collector")
		}
	}
	if f.nsExists || len(f.entries) != 0 {
		t.Errorf("left behind: %v", f.entries)
	}

	// The Deployment is deleted in the foreground: the API server puts the
	// collector's finalizer on it, next to the one that holds it. The patch
	// that removes the one names the other, so that it stays.
	f, a, _, _ = attached(t, "v1.14.5")
	f.find("apps/v1", "Deployment", AgentName).Finalizers = []string{"example.com/planted"}
	f.podGrace = 5
	f.seen = nil
	if _, report, err := detachOf(t, a); err != nil || f.nsExists {
		t.Fatalf("detach: %v\n%s", err, report)
	}
	patches := 0
	for _, cmd := range f.seen {
		if bytes.Contains(cmd, []byte(" patch deployments.v1.apps "+AgentName+" ")) {
			patches++
			if !bytes.HasSuffix(cmd, []byte(` --type=merge -p {"metadata":{"finalizers":["foregroundDeletion"]}}`)) {
				t.Errorf("the patch does not keep the collector's finalizer: %s", cmd)
			}
		}
	}
	if patches != 1 {
		t.Errorf("the Deployment was patched %d times", patches)
	}
}

// TestDetachCopesWithWhatTheAgentMayWriteIntoItsObjects: an owner
// reference, with or without a finalizer, on an object the agent may
// update; labels that are not attach's; a Secret that holds much. Detach
// deletes these objects by their names, and ends clean.
func TestDetachCopesWithWhatTheAgentMayWriteIntoItsObjects(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster, *obj)
	}{
		// Owned by the Deployment: deleting the Deployment "in the
		// foreground" waits for this object, and the finalizer holds it.
		{"owned by the agent's Deployment, and held", func(f *fakeCluster, e *obj) {
			e.Owners, e.Finalizers = []string{"Deployment/" + AgentName}, []string{"example.com/planted"}
		}},
		{"owned by the agent's Deployment", func(f *fakeCluster, e *obj) { e.Owners = []string{"Deployment/" + AgentName} }},
		// Owned by an object that is deleted later in the order.
		{"owned by the agent's ServiceAccount, and held", func(f *fakeCluster, e *obj) {
			e.Owners, e.Finalizers = []string{"ServiceAccount/" + AgentName}, []string{"example.com/planted"}
		}},
		{"labelled as someone else's", func(f *fakeCluster, e *obj) { e.PartOf = "someone-else" }},
		{"without a label", func(f *fakeCluster, e *obj) { e.PartOf = "" }},
		{"holding much", func(f *fakeCluster, e *obj) { f.content[e.Kind+"/"+e.Name] = 4096 }},
	}
	for _, c := range cases {
		for _, target := range theAgents {
			t.Run(c.name+"/"+target.Kind+"/"+target.Name, func(t *testing.T) {
				f, a, _, _ := attached(t, "v1.14.5")
				c.prepare(f, f.find(target.APIVersion, target.Kind, target.Name))
				f.mutations = nil
				plan, err := a.BuildPlan(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				// It is attach's by its name, whatever it was made to say.
				found := false
				for _, e := range plan.Ours {
					found = found || e.is(target.object())
				}
				if !found || len(plan.Foreign) != 0 || !plan.NamespaceRemove {
					t.Fatalf("the plan: ours %v, foreign %v, the namespace goes: %v", plan.Ours, plan.Foreign, plan.NamespaceRemove)
				}
				var report bytes.Buffer
				if err := a.Detach(context.Background(), plan, &report); err != nil {
					t.Fatalf("detach: %v\n%s", err, report.String())
				}
				if f.nsExists || len(f.entries) != 0 || f.state("10.6.0.2").Enabled {
					t.Errorf("left behind: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.state("10.6.0.2"))
				}
				// Nothing fails on the way. Where the delete of the Deployment
				// waits for a held object that names it as its owner, detach
				// does not wait with it: the agent's pods are gone, and the
				// Deployment goes once detach has dealt with that object.
				if strings.Contains(report.String(), "COULD NOT") {
					t.Errorf("detach reports a failure:\n%s", report.String())
				}
				if strings.Contains(report.String(), "THE AGENT MAY STILL BE RUNNING") {
					t.Errorf("detach says the agent may still be running, and its pods were gone:\n%s", report.String())
				}
			})
		}
	}
}

// TestDetachGoesOnPastAnObjectItCannotRemove: an object whose delete does
// not end, or is refused, does not keep detach from the rest. The Talos
// configuration is put back, the record goes, the namespace stays with
// what is left, and detach ends with an error that names what is left and
// the commands to clear it. A second run finds the same and says the same.
func TestDetachGoesOnPastAnObjectItCannotRemove(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster)
		left    string
		says    string
	}{
		{"the delete of one object is refused", func(f *fakeCluster) { f.refuseDelete["Secret/"+LinkSecret] = true },
			"Secret minosd-system/minosd-agent-link", "COULD NOT remove Secret minosd-system/minosd-agent-link"},
		{"the finalizer cannot be removed", func(f *fakeCluster) {
			f.find("v1", "Secret", DigestKeySecret).Finalizers = []string{"example.com/planted"}
			f.failOn = "patch secrets.v1. "
		}, "Secret minosd-system/minosd-agent-digest-key (being deleted; finalizers: example.com/planted)",
			"COULD NOT remove Secret minosd-system/minosd-agent-digest-key: removing the finalizer example.com/planted from it"},
	}
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		for _, c := range cases {
			t.Run(version+"/"+c.name, func(t *testing.T) {
				shortWait(t)
				f, a, _, _ := attached(t, version)
				c.prepare(f)
				for run := 1; run <= 2; run++ {
					f.mutations = nil
					_, report, err := detachOf(t, a)
					var left *ObjectsLeftError
					if !errors.As(err, &left) {
						t.Fatalf("run %d: detach ended with %v, want what is left:\n%s", run, err, report)
					}
					var cfg *ConfigLeftError
					if errors.As(err, &cfg) {
						t.Errorf("run %d: detach says the Talos configuration was not put back: %v", run, err)
					}
					if left.AgentMayRun || len(left.Objects) != 1 || left.Error() != "still in the cluster: "+c.left {
						t.Errorf("run %d: what is left: %v", run, left)
					}
					o := left.Objects[0].object()
					named := fakeResource(t, o) + " " + o.Name + " --namespace minosd-system"
					for _, cmd := range []string{
						"    kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake get " + named + " -o 'jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}'\n",
						"    kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake patch " + named + ` --type=merge -p '{"metadata":{"finalizers":null}}'` + "\n",
						"    kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake delete " + named + "\n",
					} {
						if !strings.Contains(left.ByHand(), cmd) {
							t.Errorf("run %d: the commands by hand lack %q:\n%s", run, cmd, left.ByHand())
						}
					}
					if run == 1 && !strings.Contains(report, c.says) {
						t.Errorf("detach does not say what it could not do (%q):\n%s", c.says, report)
					}
					if !strings.Contains(report, "left the namespace minosd-system: objects of attach are still in it:\n  "+c.left+"\n") {
						t.Errorf("run %d: detach does not list what is left:\n%s", run, report)
					}
					// Everything else went the first time, the Talos side included.
					if f.state("10.6.0.2").Enabled || f.conf["10.6.0.2"].feature().on() {
						t.Errorf("run %d: the Talos feature is still on", run)
					}
					if f.has("ConfigMap", RecordConfigMap) || f.has("Deployment", AgentName) || f.has("Secret", TalosServiceAccount) || f.has("Role", AgentName) {
						t.Errorf("run %d: more than the one object is left: %v", run, f.entries)
					}
					if !f.nsExists {
						t.Errorf("run %d: the namespace was deleted with an object of attach in it", run)
					}
					if run == 2 && len(talosChanges(f)) != 0 {
						t.Errorf("the second run changed the Talos configuration: %v", f.mutations)
					}
				}
			})
		}
	}
}

// TestDetachWhenTheAgentCannotBeRemoved: if the agent's Deployment, or a pod
// of it, does not go, detach says in capitals that the agent may still be
// running, and takes away what the agent works with all the same: its
// Talos certificate, its Roles, and the Talos feature. Leaving those in
// place would leave an agent with os:admin for good.
func TestDetachWhenTheAgentCannotBeRemoved(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster)
		left    []string
	}{
		{"a pod of the agent is held by a finalizer", func(f *fakeCluster) {
			f.find("v1", "Pod", AgentName+"-5d4f8-x2x9z").Finalizers = []string{"example.com/node-drain"}
		}, []string{"Deployment.apps minosd-system/minosd-agent (being deleted; finalizers: foregroundDeletion)",
			"ReplicaSet.apps minosd-system/minosd-agent-5d4f8 (being deleted; finalizers: foregroundDeletion)",
			"Pod minosd-system/minosd-agent-5d4f8-x2x9z (being deleted; finalizers: example.com/node-drain)"}},
		{"the delete of the Deployment is refused", func(f *fakeCluster) { f.refuseDelete["Deployment/"+AgentName] = true },
			[]string{"Deployment.apps minosd-system/minosd-agent", "ReplicaSet.apps minosd-system/minosd-agent-5d4f8", "Pod minosd-system/minosd-agent-5d4f8-x2x9z"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			shortWait(t)
			f, a, _, _ := attached(t, "v1.14.5")
			c.prepare(f)
			f.mutations = nil
			// As "minosctl detach" without --verbose: the warning goes to
			// Notices, which is shown whatever the end.
			var notices bytes.Buffer
			a.Notices = &notices
			_, steps, err := detachOf(t, a)
			report := steps + notices.String()
			if strings.Count(notices.String(), "THE AGENT MAY STILL BE RUNNING") != 1 || !strings.Contains(notices.String(), "at most six hours") {
				t.Errorf("the warning at the step is not in Notices:\n%s", notices.String())
			}
			var left *ObjectsLeftError
			if !errors.As(err, &left) || !left.AgentMayRun {
				t.Fatalf("detach ended with %v:\n%s", err, report)
			}
			if !strings.HasSuffix(err.Error(), "THE AGENT MAY STILL BE RUNNING") {
				t.Errorf("the error does not end with the warning: %v", err)
			}
			var got []string
			for _, e := range left.Objects {
				got = append(got, e.object().ref()+held(e))
			}
			if strings.Join(got, "\n") != strings.Join(c.left, "\n") {
				t.Errorf("left:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.left, "\n"))
			}
			if strings.Count(report, "THE AGENT MAY STILL BE RUNNING") != 2 {
				t.Errorf("detach does not say it at the step and at the end:\n%s", report)
			}
			// The Talos side is off, the certificate and the rights are gone.
			if f.state("10.6.0.2").Enabled {
				t.Error("the Talos feature is still on while the agent may be running")
			}
			for _, o := range Objects[1:] {
				if f.find(o.APIVersion, o.Kind, o.Name) != nil {
					t.Errorf("%s is still there", o.ref())
				}
			}
			if !f.nsExists {
				t.Error("the namespace was deleted with the agent in it")
			}
			// The agent was tried first, before anything it works with went.
			if len(f.mutations) == 0 || f.mutations[0] != "delete Deployment/"+AgentName {
				t.Errorf("the first change was not the delete of the agent: %v", f.mutations)
			}
		})
	}
}

// TestDetachFinishesANamespaceDeleteThatHangs: "kubectl delete namespace",
// the detach by hand, does not end while an object in the namespace
// carries a finalizer. Detach then finds the namespace being deleted, says
// so, removes the finalizer from the object of the inventory, and the
// namespace goes.
func TestDetachFinishesANamespaceDeleteThatHangs(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	// What the hanging delete left: the namespace and one held object.
	held := *f.find("v1", "Secret", LinkSecret)
	held.Terminating, held.Finalizers = true, []string{"example.com/planted"}
	f.entries = []obj{{APIVersion: "v1", Kind: "ConfigMap", Name: "kube-root-ca.crt"}, held}
	f.record, f.nsTerminating = "", true
	a.OwnersRecord = nil // as after an attach by hand: no record, no file
	f.mutations = nil
	listing, report, err := detachOf(t, a)
	for _, want := range []string{
		"The namespace minosd-system is already being deleted, and is still there: something in it does not go.",
		"Secret minosd-system/minosd-agent-link\n      is already being deleted, and is still there\n      CARRIES THE FINALIZER example.com/planted",
	} {
		if !strings.Contains(listing, want) {
			t.Errorf("the dry run does not say %q:\n%s", want, listing)
		}
	}
	// Without a record the Talos configuration is not detach's to change.
	var cfg *ConfigLeftError
	if !errors.As(err, &cfg) {
		t.Fatalf("detach: %v\n%s", err, report)
	}
	var left *ObjectsLeftError
	if errors.As(err, &left) {
		t.Errorf("detach left objects: %v", left)
	}
	if f.nsExists || len(f.entries) != 0 {
		t.Errorf("left behind: namespace %v, objects %v\n%s", f.nsExists, f.entries, report)
	}
}

// TestEntriesAreReadWithWhatHoldsThem pins the listing: the deletion
// timestamp and the finalizers of every object are read, and a line of
// another shape is refused, not guessed at.
func TestEntriesAreReadWithWhatHoldsThem(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	e := f.find("v1", "Secret", LinkSecret)
	e.Terminating, e.Finalizers = true, []string{"example.com/a", "orphan"}
	ns, err := a.readNamespace(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range ns.Entries {
		want := got.is(e.object())
		if got.Terminating != want || (len(got.Finalizers) == 2) != want {
			t.Errorf("%s was read as being deleted: %v, finalizers %v", got.object().ref(), got.Terminating, got.Finalizers)
		}
		if want {
			holding, collector := got.heldBy()
			if strings.Join(holding, ",") != "example.com/a" || strings.Join(collector, ",") != "orphan" {
				t.Errorf("held by %v, and by the collector's %v", holding, collector)
			}
		}
	}
	// One object read on its own says the same.
	now, err := a.readObject(context.Background(), e.entry())
	if err != nil || now == nil || !now.Terminating || strings.Join(now.Finalizers, ",") != "example.com/a,orphan" {
		t.Errorf("the object read on its own: %+v, %v", now, err)
	}
}

// TestDetachKeepsEveryFindingWhenItsEndFails: when the last step fails, the
// delete of the namespace, what detach found before is not lost with it:
// the error still names the machines whose configuration was not put back.
func TestDetachKeepsEveryFindingWhenItsEndFails(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	// The record is gone: the machine holds attach's form, and nothing
	// proves it.
	f.remove("v1", "ConfigMap", RecordConfigMap)
	f.record = ""
	a.OwnersRecord = nil // as after an attach by hand: no record, no file
	f.failOn = "delete namespaces.v1. "
	_, report, err := detachOf(t, a)
	var cfg *ConfigLeftError
	if !errors.As(err, &cfg) || len(cfg.Machines) != 1 {
		t.Errorf("the error does not name the machine that was not put back: %v", err)
	}
	if err == nil || !strings.Contains(err.Error(), "deleting the namespace minosd-system, which holds nothing of attach any more") {
		t.Errorf("the error does not say that the namespace could not be deleted: %v", err)
	}
	if !f.nsExists || !strings.Contains(report, "COULD NOT remove the namespace minosd-system") {
		t.Errorf("the report:\n%s", report)
	}
}

// TestDetachDoesNotWaitForADeploymentThatIsAlreadyGoing: a run of detach
// that gave up on the Deployment leaves it being deleted, waiting for an
// object that names it as its owner. The next run does not ask for the
// delete again and wait with it: it deals with that object, and both go.
func TestDetachDoesNotWaitForADeploymentThatIsAlreadyGoing(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	secret := f.find("v1", "Secret", DigestKeySecret)
	secret.Owners, secret.Finalizers = []string{"Deployment/" + AgentName}, []string{"example.com/planted"}
	// The delete "in the foreground" that an earlier run asked for.
	if _, err := f.delete("deployments.v1.apps", AgentName, true); err != nil {
		t.Fatal(err)
	}
	f.pass(3) // the node stops the pod
	if d := f.find("apps/v1", "Deployment", AgentName); d == nil || !d.Terminating || f.has("Pod", AgentName+"-5d4f8-x2x9z") {
		t.Fatalf("the model is not in the state the test needs: %v", f.entries)
	}
	f.mutations = nil
	listing, report, err := detachOf(t, a)
	if err != nil {
		t.Fatalf("detach: %v\n%s", err, report)
	}
	if !strings.Contains(listing, "Deployment.apps minosd-system/minosd-agent\n      is already being deleted, and is still there\n      carries foregroundDeletion") {
		t.Errorf("the dry run does not say that the Deployment is being deleted:\n%s", listing)
	}
	if contains(f.mutations, "delete Deployment/"+AgentName) || strings.Contains(report, "COULD NOT") ||
		!strings.Contains(report, "Deployment.apps minosd-system/minosd-agent is already being deleted") {
		t.Errorf("detach asked again for the delete of the Deployment, or does not say why not:\n%s\n%s", strings.Join(f.mutations, "\n"), report)
	}
	if f.nsExists || len(f.entries) != 0 {
		t.Errorf("left behind: %v", f.entries)
	}
}

// TestDetachDealsWithADeploymentThatIsGoingAndHeld: the agent's Deployment
// is already being deleted, and a finalizer of someone's holds it (a
// "kubectl delete deployment" by hand, or a run of detach that was stopped
// between the delete and the patch). That is not a Deployment to leave to
// itself: detach removes the finalizer, as from any object the inventory
// names, and ends clean.
func TestDetachDealsWithADeploymentThatIsGoingAndHeld(t *testing.T) {
	for _, cascade := range []string{"in the background", "in the foreground"} {
		t.Run(cascade, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			d := f.find("apps/v1", "Deployment", AgentName)
			d.Finalizers = []string{"example.com/planted"}
			if _, err := f.delete("deployments.v1.apps", AgentName, cascade == "in the foreground"); err != nil {
				t.Fatal(err)
			}
			f.pass(3)
			if d := f.find("apps/v1", "Deployment", AgentName); d == nil || !d.Terminating || !contains(d.Finalizers, "example.com/planted") {
				t.Fatalf("the model is not in the state the test needs: %+v", d)
			}
			f.mutations = nil
			listing, report, err := detachOf(t, a)
			if err != nil || f.nsExists || len(f.entries) != 0 {
				t.Fatalf("detach: %v, left %v\n%s", err, f.entries, report)
			}
			if !strings.Contains(listing, "Deployment.apps minosd-system/minosd-agent\n      is already being deleted, and is still there\n      CARRIES THE FINALIZER example.com/planted: detach would remove it") ||
				!strings.Contains(report, "removed the finalizer example.com/planted from Deployment.apps minosd-system/minosd-agent") ||
				strings.Contains(report, "COULD NOT") {
				t.Errorf("the dry run or the report:\n%s\n%s", listing, report)
			}
		})
	}
}
