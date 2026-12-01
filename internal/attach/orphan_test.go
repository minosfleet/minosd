package attach

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// The agent's pod, when nothing owns it any more. A ReplicaSet or a pod
// that Kubernetes made for the agent's Deployment is attach's whoever it
// says owns it: while one is in the cluster the agent may be running, and
// detach does not say "Detached". It is known by the shape of its name and
// by the labels of the agent's pods, which it keeps when its owner goes.

const (
	agentRS  = AgentName + "-5d4f8"
	agentPod = AgentName + "-5d4f8-x2x9z"
)

// orphaned are the ways a pod of the agent comes to be without an owner.
var orphaned = []struct {
	name string
	make func(f *fakeCluster)
}{
	// The owner pasted the commands an earlier detach printed for the
	// Deployment and the ReplicaSet, or deleted them with --cascade=orphan.
	{"the Deployment and the ReplicaSet are gone", func(f *fakeCluster) {
		f.noGC = true
		f.remove("apps/v1", "Deployment", AgentName)
		f.remove("apps/v1", "ReplicaSet", agentRS)
	}},
	{"the ReplicaSet is gone", func(f *fakeCluster) {
		f.noGC = true
		f.remove("apps/v1", "ReplicaSet", agentRS)
	}},
	// "kubectl delete deployment", moments ago: the garbage collector has
	// not come by yet.
	{"the Deployment was deleted a moment ago", func(f *fakeCluster) {
		f.gcDelay = 1000
		f.remove("apps/v1", "Deployment", AgentName)
	}},
	// Its owner reference was taken away, by someone who may update pods.
	// (A pod its ReplicaSet released for want of a label is another matter:
	// marks_test.go.)
	{"the pod names no owner any more", func(f *fakeCluster) {
		f.find("v1", "Pod", agentPod).Owners = nil
	}},
	{"the pod names an owner that never was", func(f *fakeCluster) {
		f.noGC = true
		f.find("v1", "Pod", agentPod).Owners = []string{"ReplicaSet/gone-long-ago"}
	}},
}

// TestAnOrphanedAgentPodIsAttachs: the plan lists such a pod as the
// agent's, says that nothing owns it, and never calls it foreign. Detach
// deletes it itself, waits until its node has stopped it, and ends clean.
func TestAnOrphanedAgentPodIsAttachs(t *testing.T) {
	for _, c := range orphaned {
		t.Run(c.name, func(t *testing.T) {
			f, a, m, _ := attached(t, "v1.14.5")
			c.make(f)
			f.podGrace = 3 // the node takes its time
			f.mutations = nil
			if !f.has("Pod", agentPod) {
				t.Fatal("the model has no pod: the test tests nothing")
			}
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			listed := false
			for _, e := range plan.Followers {
				listed = listed || (e.Kind == "Pod" && e.Name == agentPod)
			}
			if !listed || len(plan.Foreign) != 0 || !plan.NamespaceRemove {
				t.Fatalf("the pod is not the agent's in the plan: followers %v, foreign %v", plan.Followers, plan.Foreign)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			if c.name != "the Deployment was deleted a moment ago" &&
				!strings.Contains(listing.String(), "  Pod minosd-system/"+agentPod+"\n      NOTHING IN THE NAMESPACE OWNS IT") {
				t.Errorf("the dry run does not say that nothing owns the pod:\n%s", listing.String())
			}
			// Attach does not take it for someone else's either.
			if _, err := applyAgain(t, f, a, m); err != nil && strings.Contains(err.Error(), "attach did not create") {
				t.Errorf("attach calls the agent's own pod foreign: %v", err)
			}
			c.make(f) // attach again made a Deployment anew, where it could
			if plan, err = a.BuildPlan(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.mutations = nil

			var report bytes.Buffer
			if err := a.Detach(context.Background(), plan, &report); err != nil {
				t.Fatalf("detach: %v\n%s", err, report.String())
			}
			if !contains(f.mutations, "delete Pod/"+agentPod) {
				t.Errorf("detach did not ask for the delete of the pod itself: %v", f.mutations)
			}
			if f.nsExists || len(f.entries) != 0 || f.state("10.6.0.2").Enabled {
				t.Errorf("left behind: namespace %v, objects %v, the feature on: %v", f.nsExists, f.entries, f.state("10.6.0.2").Enabled)
			}
			if strings.Contains(report.String(), "THE AGENT MAY STILL BE RUNNING") {
				t.Errorf("detach says the agent may be running, and its pod went:\n%s", report.String())
			}
			// The agent went before what it works with.
			for i, mu := range f.mutations {
				if mu == "delete Pod/"+agentPod {
					break
				}
				if strings.HasPrefix(mu, "delete Secret/") || strings.HasPrefix(mu, "delete Role") || strings.HasPrefix(mu, "talos ") {
					t.Errorf("change %d (%s) came before the delete of the agent's pod", i, mu)
				}
			}
		})
	}
}

// TestAnAgentPodThatDoesNotGo: on a node that does not answer, the pod
// stays, being deleted. And a pod that a finalizer holds stays too: detach
// removes no finalizer from a pod. Either way detach takes away what the
// agent works with, says in capitals that the agent may be running, says
// what holds the pod and what can be done, and ends with an error, run
// after run, until the pod is gone. Then it ends clean.
func TestAnAgentPodThatDoesNotGo(t *testing.T) {
	stuck := []struct {
		name    string
		hold    func(f *fakeCluster)
		release func(f *fakeCluster)
		says    string
	}{
		{"its node does not answer", func(f *fakeCluster) { f.nodeDown = true }, func(f *fakeCluster) { f.nodeDown = false },
			"Pod minosd-system/" + agentPod + ": it is being deleted and no finalizer holds it: its node has not said that its containers have stopped. A node that does not answer never says so"},
		{"a finalizer holds it", func(f *fakeCluster) { f.find("v1", "Pod", agentPod).Finalizers = []string{"example.com/hold"} },
			func(f *fakeCluster) { f.find("v1", "Pod", agentPod).Finalizers = nil; f.settle() },
			"Pod minosd-system/" + agentPod + ": it is being deleted, and the finalizer example.com/hold holds it: detach removes no finalizer from a ReplicaSet or a pod"},
	}
	for _, c := range orphaned {
		for _, s := range stuck {
			t.Run(c.name+"/"+s.name, func(t *testing.T) {
				shortWait(t)
				f, a, _, _ := attached(t, "v1.14.5")
				c.make(f)
				s.hold(f)
				for run := 1; run <= 2; run++ {
					f.mutations = nil
					listing, report, err := detachOf(t, a)
					var left *ObjectsLeftError
					if !errors.As(err, &left) || !left.AgentMayRun || !strings.HasSuffix(left.Error(), "THE AGENT MAY STILL BE RUNNING") {
						t.Fatalf("run %d: detach ended with %v, and the agent's pod is there:\n%s", run, err, report)
					}
					if strings.Contains(listing, "Not created by attach") || strings.Contains(report, "objects that attach did not create") {
						t.Errorf("run %d: the agent's pod is called someone else's:\n%s\n%s", run, listing, report)
					}
					if !strings.Contains(report, "  "+s.says+"\n") || !strings.Contains(report, "  "+agentMayRunNote+"\n") {
						t.Errorf("run %d: detach does not say what holds the pod (%q), or that the agent may run:\n%s", run, s.says, report)
					}
					if !f.has("Pod", agentPod) || !f.nsExists {
						t.Fatalf("run %d: the pod or the namespace went: the test tests nothing", run)
					}
					if p := f.find("v1", "Pod", agentPod); !p.Terminating || (s.name == "a finalizer holds it" && len(p.Finalizers) != 1) {
						t.Errorf("run %d: the pod's delete was not asked for, or its finalizer was touched: %+v", run, p)
					}
					// What the agent works with is gone all the same.
					if f.state("10.6.0.2").Enabled || f.has("Secret", TalosServiceAccount) || f.has("Role", AgentName) || f.has("ServiceAccount", AgentName) || f.has("ConfigMap", RecordConfigMap) {
						t.Errorf("run %d: the agent may run, and still has its certificate, its Roles or the Talos feature: %v", run, f.entries)
					}
					byHand := left.ByHand()
					for _, want := range []string{
						" delete pods.v1. " + agentPod + " --namespace minosd-system --grace-period=0 --force\n",
						"That removes the entry, not the container",
						"at most six hours",
					} {
						if !strings.Contains(byHand, want) {
							t.Errorf("run %d: the commands by hand lack %q:\n%s", run, want, byHand)
						}
					}
				}
				s.release(f)
				f.pass(3)
				if _, report, err := detachOf(t, a); err != nil || f.nsExists || strings.Contains(report, "MAY STILL BE RUNNING") {
					t.Errorf("after the pod went: %v, namespace %v\n%s", err, f.nsExists, report)
				}
			})
		}
	}
}

// TestDetachDoesWhatItListed: an object that carries the label attach uses
// and appeared after detach listed what it would remove is not attach's
// then either: it is never asked to go, keeps the namespace, and keeps
// detach from ending clean. An object the inventory names, with attach's
// mark, is attach's whenever it appears.
func TestDetachDoesWhatItListed(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// While the agent is being removed, both appear.
	f.remove("v1", "ConfigMap", HubConfigMap)
	a.Runner = &during{fakeCluster: f, before: "delete deployments.v1.apps ", do: func() {
		f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "appeared-since", PartOf: PartOf})
		f.add(marked(obj{APIVersion: "v1", Kind: "ConfigMap", Name: HubConfigMap}))
	}}
	f.mutations = nil
	var report bytes.Buffer
	err = a.Detach(context.Background(), plan, &report)
	var left *ObjectsLeftError
	var kept *NamespaceLeftError
	if errors.As(err, &left) || !errors.As(err, &kept) || len(kept.Foreign) != 1 || kept.Foreign[0].Name != "appeared-since" {
		t.Fatalf("detach: %v\n%s", err, report.String())
	}
	if contains(f.mutations, "delete ConfigMap/appeared-since") || !f.has("ConfigMap", "appeared-since") || f.has("ConfigMap", HubConfigMap) || !f.nsExists {
		t.Errorf("changes: %v", f.mutations)
	}
	if !strings.Contains(report.String(), "left the namespace minosd-system: it holds objects that attach did not create:\n  ConfigMap minosd-system/appeared-since (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)\n") {
		t.Errorf("detach does not say why it left the namespace:\n%s", report.String())
	}
	// The next run lists it as not attach's, and leaves it again.
	a.Runner = f
	f.mutations = nil
	listing, report2, err := detachOf(t, a)
	if !errors.As(err, &kept) || len(f.mutations) != 0 || !f.has("ConfigMap", "appeared-since") ||
		!strings.Contains(listing, "ConfigMap minosd-system/appeared-since (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)") {
		t.Errorf("the second run: %v, changes %v\n%s\n%s", err, f.mutations, listing, report2)
	}
}

// TestAFinalizerPutOnWhileDetachRuns: detach asks for the delete first and
// reads the object after that. A finalizer that was put on an object of the
// inventory after the plan was built is removed all the same, and one that
// is put back whenever the object is not being deleted never makes detach
// wait: the API server lets nobody add a finalizer to an object that is
// being deleted.
func TestAFinalizerPutOnWhileDetachRuns(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A writer with the agent's rights, as fast as it likes: before every
	// command it puts its finalizer on what it may update, where the API
	// server would let it.
	puts := 0
	a.Runner = &writer{fakeCluster: f, write: func() {
		for _, o := range theAgents {
			if e := f.find(o.APIVersion, o.Kind, o.Name); e != nil && !e.Terminating && !contains(e.Finalizers, "example.com/again") {
				e.Finalizers = append(e.Finalizers, "example.com/again")
				puts++
			}
		}
	}}
	f.mutations = nil
	var report bytes.Buffer
	if err := a.Detach(context.Background(), plan, &report); err != nil {
		t.Fatalf("detach: %v\n%s", err, report.String())
	}
	if puts == 0 {
		t.Fatal("the writer never wrote: the test tests nothing")
	}
	if f.nsExists || len(f.entries) != 0 {
		t.Errorf("left behind: %v", f.entries)
	}
	// One patch for each object, and each only after its delete was asked.
	for _, o := range theAgents {
		asked, patches := -1, 0
		for i, mu := range f.mutations {
			if mu == "delete "+o.Kind+"/"+o.Name && asked < 0 {
				asked = i
			}
			if mu == "unfinalize "+o.Kind+"/"+o.Name {
				patches++
				if asked < 0 {
					t.Errorf("the finalizer of %s/%s was removed before its delete was asked for", o.Kind, o.Name)
				}
			}
		}
		if patches != 1 {
			t.Errorf("%s/%s was patched %d times: %v", o.Kind, o.Name, patches, f.mutations)
		}
	}
}

// writer runs a function before every command.
type writer struct {
	*fakeCluster
	write func()
}

func (w *writer) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	w.write()
	return w.fakeCluster.Run(ctx, bin, args, stdin)
}

// failAfter fails every command that contains a text once another command
// was seen.
type failAfter struct {
	*fakeCluster
	after, fail string
	seen        bool
}

func (r *failAfter) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	cmd := strings.Join(args, " ")
	if r.seen && strings.Contains(cmd, r.fail) {
		return nil, &ToolError{Bin: bin, Args: []string{"..."}, Err: errors.New("exit status 1"), Stderr: "the connection was refused"}
	}
	r.seen = r.seen || strings.Contains(cmd, r.after)
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestDetachDoesNotEndCleanOnWhatItCouldNotRead: when the namespace cannot
// be read at the end, or the record cannot be read before the Talos
// configuration, detach does not say "Detached".
func TestDetachDoesNotEndCleanOnWhatItCouldNotRead(t *testing.T) {
	t.Run("the namespace at the end", func(t *testing.T) {
		shortWait(t)
		f, a, _, _ := attached(t, "v1.14.5")
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		a.Runner = &failAfter{fakeCluster: f, after: "delete configmaps.v1. " + RecordConfigMap, fail: "get namespaces.v1. "}
		var report bytes.Buffer
		err = a.Detach(context.Background(), plan, &report)
		if err == nil || !strings.Contains(err.Error(), "could not be read at the end") {
			t.Errorf("detach ended with %v, and could not look at the namespace at its end:\n%s", err, report.String())
		}
		if !f.nsExists {
			t.Error("the namespace was deleted unseen")
		}
	})
	t.Run("the record before the Talos configuration", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		a.Runner = &failAfter{fakeCluster: f, after: "delete serviceaccounts.v1. " + AgentName, fail: "get configmaps.v1. " + RecordConfigMap + " --namespace " + Namespace + " --ignore-not-found -o json"}
		f.mutations = nil
		var report bytes.Buffer
		err = a.Detach(context.Background(), plan, &report)
		if err == nil || !strings.Contains(err.Error(), "the record of attach could not be read, and no Talos configuration was changed") {
			t.Errorf("detach ended with %v:\n%s", err, report.String())
		}
		if len(talosChanges(f)) != 0 || !f.state("10.6.0.2").Enabled || !f.has("ConfigMap", RecordConfigMap) || !f.nsExists {
			t.Errorf("the record could not be read, and: Talos changes %v, the record there: %v", talosChanges(f), f.has("ConfigMap", RecordConfigMap))
		}
	})
}

// TestDetachWaitsAtItsEndForWhatIsGoing: what is still being deleted when
// detach has done its steps is waited for before detach says what is left.
func TestDetachWaitsAtItsEndForWhatIsGoing(t *testing.T) {
	shortWait(t)
	f, a, _, _ := attached(t, "v1.14.5")
	// The node stops the pod only after the Roles are gone, and then not at
	// the first look.
	f.nodeDown = true
	looks := 0
	f.onListing = func() {
		if !f.has("Role", AgentName) && !f.has("ConfigMap", RecordConfigMap) {
			if looks++; looks > 1 {
				f.nodeDown = false
			}
		}
	}
	_, report, err := detachOf(t, a)
	if err != nil || f.nsExists {
		t.Errorf("detach: %v\n%s", err, report)
	}
	if looks < 2 || !strings.Contains(report, "THE AGENT MAY STILL BE RUNNING: gave up after") {
		t.Errorf("the pod went too early (%d looks at the end): the test tests nothing\n%s", looks, report)
	}
}

// TestDetachReadsTheNamespaceAgainForItsSecondStep: what the namespace
// holds after the agent went decides what is deleted, not what the plan
// saw: an object of the inventory that was not there then is removed.
func TestDetachReadsTheNamespaceAgainForItsSecondStep(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.remove("rbac.authorization.k8s.io/v1", "Role", AgentName)
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a.Runner = &during{fakeCluster: f, before: "delete deployments.v1.apps ", do: func() {
		f.add(marked(obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: AgentName}))
	}}
	var report bytes.Buffer
	if err := a.Detach(context.Background(), plan, &report); err != nil || f.nsExists {
		t.Errorf("detach: %v\n%s", err, report.String())
	}
	if !strings.Contains(report.String(), "removed Role.rbac.authorization.k8s.io minosd-system/minosd-agent\n") {
		t.Errorf("the Role that came back was not removed by name:\n%s", report.String())
	}
}

// TestDetachLooksAtTheNamespaceAsItIsNow: whether there is a namespace to
// deal with is read when detach runs, not taken from the plan. A cluster
// that was attached after the plan was built is not left with its agent
// running, its Talos feature taken away and the word "Detached".
func TestDetachLooksAtTheNamespaceAsItIsNow(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	a := f.access1()
	plan, err := a.BuildPlan(context.Background())
	if err != nil || plan.NamespaceExists {
		t.Fatalf("the plan of a cluster that is not attached: %v", err)
	}
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := applyAgain(t, f, a, m); err != nil {
		t.Fatalf("attach: %v\n%s", err, out)
	}
	// The plan knows the control plane machine, as every plan does.
	plan, err2 := a.BuildPlan(context.Background())
	if err2 != nil {
		t.Fatal(err2)
	}
	plan.NamespaceExists, plan.Ours, plan.Followers = false, nil, nil
	var report bytes.Buffer
	err = a.Detach(context.Background(), plan, &report)
	if f.has("Pod", agentPod) || f.has("Deployment", AgentName) {
		if err == nil {
			t.Errorf("detach ended clean with the agent in the cluster:\n%s", report.String())
		}
		if !f.state("10.6.0.2").Enabled {
			t.Errorf("detach took the Talos feature away and left the agent:\n%s", report.String())
		}
	}
	if err != nil || f.nsExists {
		t.Errorf("detach: %v, the namespace is there: %v\n%s", err, f.nsExists, report.String())
	}
}

// failWhen fails, once, the first command that contains a text after a
// condition has become true.
type failWhen struct {
	*fakeCluster
	when   func() bool
	fail   string
	failed bool
}

func (r *failWhen) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if !r.failed && r.when() && strings.Contains(strings.Join(args, " "), r.fail) {
		r.failed = true
		return nil, &ToolError{Bin: bin, Args: []string{"..."}, Err: errors.New("exit status 1"), Stderr: "the connection was refused"}
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestDetachGoesOnWhenItCannotListTheNamespaceAgain: when the namespace
// cannot be read after the agent went, detach says so and goes on with what
// it listed at its start, so that the agent's certificate, its Roles and
// the Talos feature are taken away all the same. Every object is still read
// on its own before a finalizer is taken off it.
func TestDetachGoesOnWhenItCannotListTheNamespaceAgain(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.find("v1", "Secret", LinkSecret).Finalizers = []string{"example.com/planted"}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The read that fails is the one after detach has said that the agent
	// is gone.
	var report bytes.Buffer
	r := &failWhen{fakeCluster: f, fail: "get namespaces.v1. ", when: func() bool { return strings.Contains(report.String(), "removed Deployment.apps") }}
	a.Runner = r
	err = a.Detach(context.Background(), plan, &report)
	if !r.failed || !strings.Contains(report.String(), "COULD NOT read what is in the namespace minosd-system now") || strings.Contains(report.String(), "MAY STILL BE RUNNING") {
		t.Fatalf("the read did not fail where the test needs it: the test tests nothing\n%s", report.String())
	}
	if err != nil || f.nsExists || f.state("10.6.0.2").Enabled {
		t.Errorf("detach: %v; the namespace is there: %v; the feature is on: %v\n%s", err, f.nsExists, f.state("10.6.0.2").Enabled, report.String())
	}
	if !strings.Contains(report.String(), "removed the finalizer example.com/planted from Secret minosd-system/minosd-agent-link") {
		t.Errorf("the finalizer was not removed:\n%s", report.String())
	}
}
