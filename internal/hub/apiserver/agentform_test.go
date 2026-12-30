package apiserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// toForm replaces the cluster's binding with one of the form deployment (a
// new attach of an agent in a Deployment) or talosContainer (an agent Talos runs), and
// opens a session of it whose Hello runs upgrades and checks.
func (f *upFixture) toForm(container bool) {
	f.t.Helper()
	f.rebind(container)
	f.hello(true)
}

// rebind replaces the cluster's binding as toForm does, under the session
// that is open: what the hub reads of the form changes, the session's epoch
// does not.
func (f *upFixture) rebind(container bool) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		if _, err := q.RevokeLinkBindings(f.ctx, "cl-1", store.Micros(f.clock)); err != nil {
			return err
		}
		f.binding = string(pki.NewBinding())
		if container {
			if err := q.InsertAgentBinding(f.ctx, store.NewAgentBinding{Binding: f.binding, ClusterID: "cl-1", CreatedAt: store.Micros(f.clock), BoundBy: store.LinkBoundByOwner}); err != nil {
				return err
			}
			_, err := q.ActivateLinkBindingWithKey(f.ctx, f.binding, agentCertificate(f.t, f.clock))
			return err
		}
		if err := q.InsertLinkBinding(f.ctx, f.binding, "cl-1", store.Micros(f.clock)); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(f.ctx, f.binding)
		return err
	})
}

// agentCertificate is a certificate as the hub records one of an agent Talos
// runs: public only, of a key made for the test.
func agentCertificate(t *testing.T, at time.Time) store.IssuedCertificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	from, to := at.Truncate(time.Second), at.Truncate(time.Second).Add(7*24*time.Hour)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: from, NotAfter: to}, &x509.Certificate{SerialNumber: big.NewInt(1)}, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(spki)
	return store.IssuedCertificate{KeyFingerprint: hex.EncodeToString(sum[:]), PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		NotBefore: from.Unix(), NotAfter: to.Unix()}
}

// formState is what a refused create must leave as it was: the cluster's
// requests, checks and row.
type formState struct {
	Requests []store.UpgradeRequest
	Checks   []store.UpgradeCheck
	Cluster  store.Cluster
}

func (f *upFixture) formState() formState {
	f.t.Helper()
	var st formState
	if err := f.db.Read(f.ctx, func(q store.Queries) (err error) {
		if st.Requests, err = q.ListUpgradeRequests(f.ctx, "cl-1"); err != nil {
			return err
		}
		if st.Checks, err = q.ListUpgradeChecks(f.ctx, "cl-1"); err != nil {
			return err
		}
		st.Cluster, err = q.GetCluster(f.ctx, "cl-1")
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return st
}

// A Talos upgrade to 1.15 or later of a cluster whose agent runs in a
// Deployment is refused at its create, as is its check, with the way out in
// words; nothing is kept, not even the key, and the agent is not woken.
func TestATalosUpgradeOfADeploymentTo115IsRefused(t *testing.T) {
	f := newUpFixture(t)
	f.checks = true
	f.hello(true)
	before := f.formState()
	key := "k-1"
	for _, c := range []struct {
		to  string
		pre bool
	}{{"v1.15.0", false}, {"v1.15.0-beta.1", true}, {"v1.15.3", false}, {"v1.16.0", false}, {"v2.0.0", false}} {
		body := server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: c.to}
		if c.pre {
			body.AllowPreRelease = ptr(true)
		}
		resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1", Body: &body,
			Params: server.CreateUpgradeRequestParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse)
		if !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleAgentFormMove || r.Detail == nil || *r.Detail != upgradetargets.FormMoveDetail {
			t.Errorf("%s: %+v, want 422 agentFormMove with the way out", c.to, resp)
		}
		check, err := f.s.CreateUpgradeCheck(f.ctx, server.CreateUpgradeCheckRequestObject{ClusterId: "cl-1",
			Body: &server.UpgradeCheckRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: c.to, AllowPreRelease: body.AllowPreRelease}})
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := check.(server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse); !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleAgentFormMove {
			t.Errorf("%s: the check %+v, want 422 agentFormMove", c.to, check)
		}
	}
	if after := f.formState(); !reflect.DeepEqual(before, after) {
		t.Errorf("a refusal changed the state:\nbefore %+v\nafter  %+v", before, after)
	}
	if len(f.woken) != 0 {
		t.Errorf("a refusal woke the agent: %v", f.woken)
	}
	// The key was not kept: the same key with a 1.14 body makes a request.
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body:   &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"},
		Params: server.CreateUpgradeRequestParams{IdempotencyKey: &key}})
	if _, ok := resp.(server.CreateUpgradeRequest201JSONResponse); err != nil || !ok {
		t.Errorf("1.14.7 with the key of the refusals: %+v, %v", resp, err)
	}
}

// A cluster with no live binding has no agent whose form the hub can tell:
// its Talos upgrade to 1.15 is refused too, in words that say no form, and
// nothing is kept.
func TestACluster115WithNoAgentIsRefusedWithoutAForm(t *testing.T) {
	f := newUpFixture(t)
	f.write(func(q store.Queries) error {
		_, err := q.RevokeLinkBindings(f.ctx, "cl-1", store.Micros(f.clock))
		return err
	})
	before := f.formState()
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.15.0"}})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := resp.(server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse)
	if !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleAgentFormMove || r.Detail == nil || *r.Detail != upgradetargets.FormMoveNoAgentDetail {
		t.Errorf("no live binding: %+v, want 422 agentFormMove in the words without a form", resp)
	}
	check, err := f.s.CreateUpgradeCheck(f.ctx, server.CreateUpgradeCheckRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeCheckRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.15.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := check.(server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse); !ok || r.Rule == nil || *r.Rule != server.UpgradeRuleAgentFormMove ||
		r.Detail == nil || *r.Detail != upgradetargets.FormMoveNoAgentDetail {
		t.Errorf("no live binding, the check: %+v", check)
	}
	if after := f.formState(); !reflect.DeepEqual(before, after) {
		t.Errorf("a refusal changed the state:\nbefore %+v\nafter  %+v", before, after)
	}
}

// Kubernetes is not a Talos line: a request of kind kubernetes is not the
// form's to refuse, whatever its version.
func TestTheFormIsOfKindTalosOnly(t *testing.T) {
	if rule := upgradetargets.FormMoveRule(server.UpgradeKindKubernetes, "v1.36.0", false); rule != "" {
		t.Errorf("kind kubernetes: %s", rule)
	}
}

// The agent Talos runs is taken to 1.15: its create is made. A request made
// then, still waiting when the cluster's agent is of a Deployment again (as
// one made on an earlier hub, which took such a create), is given nothing
// and ends at once, refused for the form in the agent's word; it is not
// given to the agent Talos runs afterwards either. The targets follow the
// form.
func TestTheContainerFormIsNotRefused(t *testing.T) {
	f := newUpFixture(t)
	f.toForm(true)
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.15.0"}})
	if err != nil {
		t.Fatal(err)
	}
	made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("1.15.0 of the container form: %+v", resp)
	}
	f.write(func(q store.Queries) error {
		tc, _, err := f.s.targetsCluster(f.ctx, q, "cl-1", f.clock)
		if !tc.ContainerForm {
			t.Error("the targets do not see the container form")
		}
		return err
	})

	f.toForm(false)
	f.write(func(q store.Queries) error {
		offer, resume, picks, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if offer != nil || resume != nil || picks != nil {
			t.Errorf("a request to 1.15 was given to an agent in a Deployment: %v %v %v", offer, resume, picks)
		}
		tc, _, err2 := f.s.targetsCluster(f.ctx, q, "cl-1", f.clock)
		if tc.ContainerForm {
			t.Error("the targets see the container form of a Deployment")
		}
		if p := upgradetargets.PathCheck("v1.15.0", tc); p.Reason != server.UpgradeCheckReasonAgentFormMove {
			t.Errorf("the path of 1.15.0: %s %s", p.Result, p.Reason)
		}
		if err != nil {
			return err
		}
		return err2
	})
	var row store.UpgradeRequest
	if err := f.db.Read(f.ctx, func(q store.Queries) (err error) {
		row, err = q.GetUpgradeRequest(f.ctx, made.Body.Id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if row.SentEpoch.Valid || row.SentAt.Valid {
		t.Errorf("the request was given: sent in %v at %v", row.SentEpoch, row.SentAt)
	}
	if row.State != string(server.UpgradeFailed) || !row.EndedAt.Valid || row.EndedAt.Int64 != store.Micros(f.clock) {
		t.Errorf("the request did not end at once: state %s, ended %v", row.State, row.EndedAt)
	}
	// What the owner reads: refused on the path, for the form, nothing done.
	read, err := f.s.GetUpgradeRequest(f.ctx, server.GetUpgradeRequestRequestObject{ClusterId: "cl-1", Id: made.Body.Id})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := read.(server.GetUpgradeRequest200JSONResponse)
	if !ok || got.Reason == nil || *got.Reason != server.UpgradeReasonPathRefused || got.RefusedBecause == nil || *got.RefusedBecause != "agentFormMove" {
		t.Errorf("the owner reads %+v, want failed pathRefused for agentFormMove", read)
	}
	// Ended, it is not given to the agent Talos runs either; a new request
	// to 1.15 is.
	f.toForm(true)
	if o := f.offered(); o != nil {
		t.Errorf("an ended request was given: %v", o)
	}
	second := f.createTo115()
	if o := f.offered(); o.GetRequest() != second {
		t.Errorf("a request to 1.15 was not given to the agent Talos runs: %v", o)
	}
}

// createTo115 makes a request of kind talos to v1.15.0, which the hub takes
// only while the cluster's agent is one Talos runs.
func (f *upFixture) createTo115() string {
	f.t.Helper()
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.15.0"}})
	if err != nil {
		f.t.Fatal(err)
	}
	made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		f.t.Fatalf("1.15.0 of the container form: %+v", resp)
	}
	return made.Body.Id
}

// row is the request as the store holds it.
func (f *upFixture) row(id string) store.UpgradeRequest {
	f.t.Helper()
	var r store.UpgradeRequest
	f.write(func(q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(f.ctx, id)
		return err
	})
	return r
}

// offerAll is all an offer gives the fixture's session.
func (f *upFixture) offerAll() (*linkv1alpha1.UpgradeOffer, *linkv1alpha1.UpgradeResume, *linkv1alpha1.UpgradeHeldPicks) {
	f.t.Helper()
	var (
		offer  *linkv1alpha1.UpgradeOffer
		resume *linkv1alpha1.UpgradeResume
		picks  *linkv1alpha1.UpgradeHeldPicks
	)
	f.write(func(q store.Queries) (err error) {
		offer, resume, picks, _, err = f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	return offer, resume, picks
}

// A request to 1.15 given to the agent Talos runs, whose cluster's binding
// then becomes one of a Deployment under the same session. The API makes no
// such request for a Deployment, so the state is built by replacing the
// binding in the store (rebind), and a pause or a resume asked by writing
// the request's row.
//
// Sent and not reported, it ends at once, refused for the form; a report
// that comes after is answered with stop and changes neither its reason nor
// its word.
func TestASentRequestOfADeploymentTo115EndsAtOnce(t *testing.T) {
	f := newUpFixture(t)
	f.toForm(true)
	id := f.createTo115()
	if o := f.offered(); o.GetRequest() != id {
		t.Fatalf("the offer to the agent Talos runs: %v", o)
	}
	f.rebind(false)
	if o, resume, picks := f.offerAll(); o != nil || resume != nil || picks != nil {
		t.Errorf("given to an agent in a Deployment: %v %v %v", o, resume, picks)
	}
	ended := func(when string) {
		t.Helper()
		r := f.row(id)
		if r.State != string(server.UpgradeFailed) || r.Reason.String != string(server.UpgradeReasonPathRefused) ||
			r.RefusedBecause.String != "agentFormMove" || !r.EndedAt.Valid {
			t.Errorf("%s: state %s, reason %v, refused because %v, ended %v", when, r.State, r.Reason, r.RefusedBecause, r.EndedAt)
		}
	}
	ended("at the offer")
	known, stop, err := f.report(id, 1, upRun, "", "", "pending", "")
	if err != nil || !stop {
		t.Errorf("a report after the end: known %v, stop %v, %v", known, stop, err)
	}
	ended("after a late report")
}

// Running or paused, it is given nothing: no resume, no held pods' picks,
// no takeover by the next session; and it is not ended, since machines may
// have changed.
func TestARunningRequestOfADeploymentTo115IsGivenNothing(t *testing.T) {
	for _, state := range []server.UpgradeRequestState{server.UpgradeRunning, server.UpgradePaused} {
		t.Run(string(state), func(t *testing.T) {
			f := newUpFixture(t)
			// The session says that it pauses on held drains: a running
			// request is given the picks of its held pods.
			f.steps = true
			f.toForm(true)
			id := f.createTo115()
			if o := f.offered(); o.GetRequest() != id {
				t.Fatalf("the offer to the agent Talos runs: %v", o)
			}
			if known, _, err := f.report(id, 1, upRun, "", "", "pending", ""); err != nil || !known {
				t.Fatalf("the report: %v %v", known, err)
			}
			f.rebind(false)
			f.write(func(q store.Queries) error {
				r, err := q.GetUpgradeRequest(f.ctx, id)
				if err != nil {
					return err
				}
				r.State, r.ResumeAsked = string(state), true
				_, err = q.UpdateUpgradeRequest(f.ctx, r)
				return err
			})
			if o, resume, picks := f.offerAll(); o != nil || resume != nil || picks != nil {
				t.Errorf("the same session was given: %v %v %v", o, resume, picks)
			}
			// Handed over at a step's boundary: the next session would take
			// it at once.
			f.handedOver(id, f.epoch)
			f.hello(true)
			if o, resume, picks := f.offerAll(); o != nil || resume != nil || picks != nil {
				t.Errorf("the next session was given: %v %v %v", o, resume, picks)
			}
			if r := f.row(id); r.State != string(state) || r.EndedAt.Valid || r.Reason.Valid {
				t.Errorf("not left as it was: state %s, reason %v, ended %v", r.State, r.Reason, r.EndedAt)
			}
		})
	}
}

// observed.agentFormMove is said of a cluster of a Deployment one of whose
// machines runs 1.15 or later, and of no other: not of 1.14, not of the
// container form, not of a cluster without a live binding.
func TestAFormToMoveIsShown(t *testing.T) {
	f := newUpFixture(t)
	observe := func(versions ...string) {
		f.t.Helper()
		o := server.ClusterObserved{ObservedAt: f.clock, TalosVersions: versions, Health: server.HealthStatusHealthy}
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		f.write(func(q store.Queries) error {
			return q.UpsertClusterObserved(f.ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(f.clock), Valid: true},
				Observed: sql.NullString{String: string(b), Valid: true}})
		})
	}
	shown := func() bool {
		f.t.Helper()
		resp, err := f.s.GetCluster(f.ctx, server.GetClusterRequestObject{Id: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		c, ok := resp.(server.GetCluster200JSONResponse)
		if !ok || c.Body.Observed == nil {
			t.Fatalf("read: %+v", resp)
		}
		page, err := f.s.ListClusters(readsAs(auth.Grant{Role: auth.Admin, Fleet: true}), server.ListClustersRequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		items := page.(server.ListClusters200JSONResponse).Items
		if len(items) != 1 || items[0].Observed == nil || !reflect.DeepEqual(items[0].Observed.AgentFormMove, c.Body.Observed.AgentFormMove) {
			t.Errorf("the list says otherwise than the read: %+v", items)
		}
		if a := c.Body.Observed.AgentFormMove; a != nil && !*a {
			t.Error("said false: the field is true or absent")
		}
		return c.Body.Observed.AgentFormMove != nil
	}
	observe("v1.14.7")
	if shown() {
		t.Error("said of a cluster on 1.14")
	}
	observe("v1.14.7", "v1.15.0")
	if !shown() {
		t.Error("not said of a Deployment with a machine on 1.15")
	}
	observe("v1.16.1")
	if !shown() {
		t.Error("not said of a Deployment on 1.16")
	}
	f.toForm(true)
	if shown() {
		t.Error("said of the container form")
	}
	f.write(func(q store.Queries) error {
		_, err := q.RevokeLinkBindings(f.ctx, "cl-1", store.Micros(f.clock))
		return err
	})
	if shown() {
		t.Error("said of a cluster without a live binding")
	}
}
