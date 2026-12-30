package apiserver

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// kubeView gives the fixture's cluster a current view in which Kubernetes
// k runs everywhere: the machine is a control plane on Talos v1.14.5 and
// the three static pods of the control plane are ready on k.
func (f *upFixture) kubeView(k string) { f.t.Helper(); f.kubeViewOf(k, "controlplane", true) }

// kubeViewOf is kubeView with the machine's role as the view says it, and
// the control plane's pods reported or not.
func (f *upFixture) kubeViewOf(k, role string, components bool) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		if err := q.UpsertClusterObserved(f.ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(f.clock), Valid: true},
			Observed: sql.NullString{String: `{"observedAt":"` + f.clock.Format("2006-01-02T15:04:05Z") + `"}`, Valid: true}}); err != nil {
			return err
		}
		id := MachineID("cl-1", "10.5.0.2")
		if err := q.UpsertMachine(f.ctx, store.Machine{ID: id, ClusterID: "cl-1",
			Doc: `{"id":"` + id + `","role":"` + role + `","addresses":["10.5.0.2"],"versions":{"talos":"v1.14.5","kubelet":"` + k + `"}}`}); err != nil {
			return err
		}
		if !components {
			return nil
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
			o, _, _, _, err = g.link.Offer(g.ctx, q, "cl-1", g.epoch, g.clock)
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
		known, stop, _, _, err := g.link.Progress(g.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(g.epoch), Stream: "s1", Request: made.Body.Id,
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

// Right after a Talos upgrade the view still shows the Talos of before it:
// a Kubernetes request the new Talos supports is not refused as not
// supported, but as not read since. The next report settles it.
func TestAKubernetesRequestRightAfterATalosUpgrade(t *testing.T) {
	f := newUpFixture(t)
	f.kubernetes = true
	f.hello(true)
	f.kubeView("v1.37.3")
	f.clock = f.clock.Add(20 * time.Second)
	f.write(func(q store.Queries) error {
		at := sql.NullInt64{Int64: store.Micros(f.clock), Valid: true}
		return q.InsertUpgradeRequest(f.ctx, store.UpgradeRequest{ID: "up-talos", ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", DrainTimeoutSeconds: 600, State: "done",
			RequestedByKind: "user", CreatedAt: at.Int64, UpdatedAt: at.Int64, StartedAt: at, EndedAt: at, AgentEnded: true, Machines: "[]"})
	})
	refused := func(want server.UpgradeCreateRule) {
		t.Helper()
		resp := f.createWith(kubeRequest("v1.38.0"))
		if r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse); !ok || r.Rule == nil || *r.Rule != want {
			t.Errorf("%+v, want the rule %s", resp, want)
		}
	}
	f.clock = f.clock.Add(9 * time.Second)
	refused(server.UpgradeRuleVersionsUnknown)
	f.clock = f.clock.Add(time.Minute)
	f.kubeView("v1.37.3")
	refused(server.UpgradeRuleTalosNotSupported)
}

// Two control planes are refused at the request, not after it was taken.
func TestTwoControlPlanesAreRefusedAtTheRequest(t *testing.T) {
	f := newUpFixture(t)
	f.kubeView("v1.36.7")
	f.write(func(q store.Queries) error {
		id := MachineID("cl-1", "10.5.0.3")
		if err := q.UpsertMachine(f.ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: `{"id":"` + id + `","role":"controlplane","addresses":["10.5.0.3"],"versions":{"talos":"v1.14.5"}}`}); err != nil {
			return err
		}
		return q.UpsertClusterHealth(f.ctx, store.ClusterDoc{ClusterID: "cl-1", Doc: `{"etcdMembers":[{"memberId":"a","healthy":true},{"memberId":"b","healthy":true}]}`})
	})
	resp := f.createWith(func(*server.UpgradeRequestCreate) {})
	if r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse); !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleTwoControlPlanes {
		t.Errorf("%+v, want the rule twoControlPlanes", resp)
	}
	if _, ok := f.createWith(func(b *server.UpgradeRequestCreate) { b.AllowTwoControlPlanes = ptr(true) }).(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Error("not made when it is allowed")
	}
}

// A view that names no control plane (the hub writes worker for a role it
// cannot tell) judges nothing: the targets say the path unknown and the
// create is refused versionsUnknown, so nothing is offered.
func TestAViewWithoutAControlPlaneJudgesNothing(t *testing.T) {
	f := newUpFixture(t)
	f.kubernetes = true
	f.hello(true)
	f.s.kubeVersions = upgradetargets.FixedKube{List: upgradetargets.List{Versions: []string{"v1.37.3", "v1.36.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
	kind := server.UpgradeKindKubernetes
	for _, components := range []bool{false, true} {
		f.kubeViewOf("v1.36.7", "worker", components)
		resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1", Params: server.GetUpgradeTargetsParams{Kind: &kind}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := resp.(server.GetUpgradeTargets200JSONResponse)
		if !ok || len(got.Versions) == 0 {
			t.Fatalf("components %v: the read: %+v", components, resp)
		}
		for _, v := range got.Versions {
			if p := v.Checks.Path; p.Result != server.UpgradeCheckUnknown || p.Reason != server.UpgradeCheckReasonKubernetesUnknown {
				t.Errorf("components %v, %s: path %s %s, want unknown kubernetesUnknown", components, v.Version, p.Result, p.Reason)
			}
		}
		r, ok := f.createWith(kubeRequest("v1.37.3")).(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse)
		if !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleVersionsUnknown {
			t.Errorf("components %v: the create: %+v, want the rule versionsUnknown", components, r)
		}
	}
	f.write(func(q store.Queries) error {
		offer, _, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if offer != nil {
			t.Errorf("offered: %v", offer)
		}
		return err
	})
}

// A cluster whose machines run a Talos newer than the hub's tables, as the
// agent reports them (no configuration read, the kubelet's image as it
// runs, the control plane's pods ready), is refused a Kubernetes upgrade
// because that Talos is not supported, not because versions are unknown:
// those are known. A machine of a supported line whose configuration was
// not read, with the same report otherwise, is refused as before: its
// version is not known. Neither refusal stores a request.
func TestAKubernetesRequestOnATalosBeyondTheTables(t *testing.T) {
	for talos, want := range map[string]server.UpgradeCreateRule{
		"v1.15.0": server.UpgradeRuleTalosNotSupported,
		"v1.14.5": server.UpgradeRuleVersionsUnknown,
	} {
		t.Run(talos, func(t *testing.T) { kubeRequestOnAnUnreadMachine(t, talos, want) })
	}
}

func kubeRequestOnAnUnreadMachine(t *testing.T, talos string, want server.UpgradeCreateRule) {
	f := newUpFixture(t)
	f.kubernetes = true
	f.hello(true)
	object := func(machine, kind, name string, fields ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
		if name != "" {
			o.Name = &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: name}}
		}
		for i := 0; i < len(fields); i += 2 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: fields[i+1]}}})
		}
		return o
	}
	const cp = "10.5.0.2"
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		object(cp, content.KindMember, "", "controlPlane", "true", "addresses[0]", cp),
		object(cp, content.KindVersion, "", "tag", talos),
		object(cp, content.KindKubeletStatus, "", "image", "ghcr.io/siderolabs/kubelet:v1.37.1"),
		object(cp, content.KindStaticPod, "kube-apiserver", "images[0]", "registry.k8s.io/kube-apiserver:v1.37.1", "ready", "true"),
		object(cp, content.KindStaticPod, "kube-controller-manager", "images[0]", "registry.k8s.io/kube-controller-manager:v1.37.1", "ready", "true"),
		object(cp, content.KindStaticPod, "kube-scheduler", "images[0]", "registry.k8s.io/kube-scheduler:v1.37.1", "ready", "true"),
	}}
	o, _, err := ObservationOf(f.ctx, "cl-1", v, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	f.write(func(q store.Queries) error {
		_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
		return err
	})
	requests := func() int {
		n := 0
		if err := f.db.Read(f.ctx, func(q store.Queries) error {
			rs, err := q.ListUpgradeRequests(f.ctx, "cl-1")
			n = len(rs)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	had := requests()
	resp := f.createWith(kubeRequest("v1.37.2"))
	if r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse); !ok || r.Rule == nil || *r.Rule != want {
		got := fmt.Sprintf("%T", resp)
		if ok && r.Rule != nil {
			got = "the rule " + string(*r.Rule)
		}
		t.Errorf("%s, want the rule %s", got, want)
	}
	if n := requests(); n != had {
		t.Errorf("the refusal left %d upgrade requests, there were %d", n, had)
	}
}
