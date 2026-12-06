package apiserver

import (
	"database/sql"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// kubeView gives the fixture's cluster a current view in which Kubernetes
// k runs everywhere: the machine is a control plane on Talos v1.14.5 and
// the three static pods of the control plane are ready on k.
func (f *upFixture) kubeView(k string) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		if err := q.UpsertClusterObserved(f.ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(f.clock), Valid: true},
			Observed: sql.NullString{String: `{"observedAt":"` + f.clock.Format("2006-01-02T15:04:05Z") + `"}`, Valid: true}}); err != nil {
			return err
		}
		id := MachineID("cl-1", "10.5.0.2")
		if err := q.UpsertMachine(f.ctx, store.Machine{ID: id, ClusterID: "cl-1",
			Doc: `{"id":"` + id + `","role":"controlplane","addresses":["10.5.0.2"],"versions":{"talos":"v1.14.5","kubelet":"` + k + `"}}`}); err != nil {
			return err
		}
		pod := func(name string) string {
			return `{"name":"` + name + `","kind":"staticPod","source":"talos","versions":["` + k + `"],"images":[],"ready":1,"desired":1,"state":"healthy"}`
		}
		return q.UpsertClusterComponents(f.ctx, store.ClusterDoc{ClusterID: "cl-1",
			Doc: `{"kubernetes":"read","talosNotRead":[],"components":[` + pod("kube-apiserver") + `,` + pod("kube-controller-manager") + `,` + pod("kube-scheduler") + `]}`})
	})
}

func kubeRequest(to string) func(b *server.UpgradeRequestCreate) {
	return func(b *server.UpgradeRequestCreate) { b.Kind, b.ToVersion = server.UpgradeKindKubernetes, to }
}

// A request of kind kubernetes goes only to an agent whose Hello said that
// it runs them: the create is refused with a word of its own while the
// session has not said it, and a request made while a session said it is
// never offered to one that does not, also as a takeover.
func TestKubernetesOnlyToAnAgentThatRunsIt(t *testing.T) {
	f := newUpFixture(t)
	f.kubeView("v1.36.7")
	resp := f.createWith(kubeRequest("v1.37.3"))
	if c, ok := resp.(server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotUpgradeKubernetes {
		t.Fatalf("a request of kind kubernetes to an agent that does not say it: %+v", resp)
	}
	// The same agent is still given a request of kind talos.
	if _, ok := f.createWith(func(*server.UpgradeRequestCreate) {}).(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Fatal("a request of kind talos was not made")
	}

	g := newUpFixture(t)
	g.kubeView("v1.36.7")
	g.kubernetes = true
	g.hello(true)
	made, ok := g.createWith(kubeRequest("v1.37.3")).(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("not created for an agent that says it")
	}
	if made.Body.Kind != server.UpgradeKindKubernetes || made.Body.AllowTwoControlPlanes || made.Body.Schematic != nil {
		t.Errorf("as made: %+v", made.Body)
	}
	offer := func() (o *linkv1alpha1.UpgradeOffer) {
		g.t.Helper()
		g.write(func(q store.Queries) (err error) {
			o, _, _, err = g.link.Offer(g.ctx, q, "cl-1", g.epoch, g.clock)
			return err
		})
		return o
	}
	g.kubernetes = false
	g.hello(true)
	if o := offer(); o != nil {
		t.Errorf("offered to a session that does not run it: %v", o)
	}
	g.kubernetes = true
	g.hello(true)
	o := offer()
	if o.GetRequest() != made.Body.Id || o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES || o.GetToVersion() != "v1.37.3" {
		t.Fatalf("not offered to a session that runs it: %v", o)
	}
	// Running, then a session that does not say it: not taken over.
	g.write(func(q store.Queries) error {
		known, stop, _, err := g.link.Progress(g.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(g.epoch), Stream: "s1", Request: made.Body.Id,
			Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING}, g.clock)
		if !known || stop {
			t.Fatalf("the running report: known %v, stop %v", known, stop)
		}
		return err
	})
	// A run is taken over once its reports have stopped for a while.
	g.clock = g.clock.Add(3 * time.Minute)
	g.kubernetes = false
	g.hello(true)
	if o := offer(); o != nil {
		t.Errorf("taken over by a session that does not run it: %v", o)
	}
	g.kubernetes = true
	g.hello(true)
	if o := offer(); o.GetRequest() != made.Body.Id || !o.GetTakeover() || o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES {
		t.Errorf("not taken over by a session that runs it: %v", o)
	}
}

// The hub's rules for kind kubernetes, through the create: the options of
// kind talos, then what the view says.
func TestTheKubernetesRulesOfTheCreate(t *testing.T) {
	f := newUpFixture(t)
	f.kubernetes = true
	f.hello(true)
	rule := func(what string, edit func(b *server.UpgradeRequestCreate), want server.UpgradeCreateRule) {
		t.Helper()
		resp := f.createWith(edit)
		r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse)
		if !ok || r.Rule == nil || *r.Rule != want {
			t.Errorf("%s: %+v, want the rule %s", what, resp, want)
		}
	}
	// No view yet: nothing can be judged.
	rule("no view", kubeRequest("v1.37.3"), server.UpgradeRuleVersionsUnknown)
	f.kubeView("v1.36.7")
	rule("a schematic", func(b *server.UpgradeRequestCreate) { kubeRequest("v1.37.3")(b); b.Schematic = ptr(namedSchematic) }, server.UpgradeRuleTalosOnly)
	rule("an override", func(b *server.UpgradeRequestCreate) { kubeRequest("v1.37.3")(b); b.SchematicOverride = ptr(true) }, server.UpgradeRuleTalosOnly)
	rule("two control planes", func(b *server.UpgradeRequestCreate) { kubeRequest("v1.37.3")(b); b.AllowTwoControlPlanes = ptr(true) }, server.UpgradeRuleTalosOnly)
	rule("older", kubeRequest("v1.36.6"), server.UpgradeRuleWouldDowngrade)
	rule("two minors on", kubeRequest("v1.38.0"), server.UpgradeRuleSkipsMinor)
	f.kubeView("v1.37.3")
	rule("past what Talos v1.14 supports, one minor on", kubeRequest("v1.38.0"), server.UpgradeRuleTalosNotSupported)
	// The silent agent: its view is no longer judged.
	f.clock = f.clock.Add(5 * time.Minute)
	rule("a view gone stale", kubeRequest("v1.37.4"), server.UpgradeRuleVersionsUnknown)
	// A request the rules take is made, with no option of kind talos.
	f.kubeView("v1.37.3")
	if _, ok := f.createWith(func(b *server.UpgradeRequestCreate) { kubeRequest("v1.37.4")(b); b.AllowTwoControlPlanes = ptr(false) }).(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Error("a patch of the running minor was not made")
	}
}
