package apiserver

import (
	"database/sql"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// An apply request on an intent of the whole form is taken only from an
// agent that said in its session that it takes the form, only for
// machines whose comparison of the version named all it found, and with
// the warnings of what those comparisons say changes: a path that
// differs, one the machine lacks, one only the machine holds. A path the
// manage mode never changes refuses the request. The offer goes to the
// session that said it takes the form, and to no other.
func TestAWholeApplyIsJudgedByWhatTheComparisonSaysChanges(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	text := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"
	digest := intent.Digest(text)
	h.write(func(q store.Queries) error {
		return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: digest, Form: "whole", SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers()})
	})
	create := func(ack []server.ApplyWarning, ids ...string) server.CreateApplyRequestResponseObject {
		t.Helper()
		body := &server.ApplyRequestCreate{IntentVersion: 1}
		if ack != nil {
			body.AcknowledgedWarnings = &ack
		}
		if ids != nil {
			body.MachineIds = &ids
		}
		key := "k-" + time.Now().Format("150405.000000000")
		resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
			Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	conflict := func(resp server.CreateApplyRequestResponseObject, want server.ApplyConflict) server.CreateApplyRequest409ApplicationProblemPlusJSONResponse {
		t.Helper()
		p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != want {
			t.Fatalf("want 409 %s, got %#v", want, resp)
		}
		return p
	}
	report := func(machine string, unnamed int64, paths ...server.IntentPathResult) {
		t.Helper()
		b, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(b), UnnamedExtra: unnamed})
		})
	}
	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.kubelet.extraArgs.max-pods", State: server.IntentDiffers}

	conflict(create(nil), server.ApplyConflictAgentCannotApplyWhole)
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", epoch); return err })
	conflict(create(nil), server.ApplyConflictIntentNotCompared)

	// The control plane compared, the worker not yet: a request of the
	// control plane alone is judged; one of both is not.
	report(h.ids[0], 0, sysctl)
	conflict(create(nil), server.ApplyConflictIntentNotCompared)
	// The intent's read says that its warnings leave a machine out.
	notCompared := func() int32 {
		t.Helper()
		operator := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
		read, err := h.s.GetClusterIntent(operator, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := read.(server.GetClusterIntent200JSONResponse)
		if !ok || r.Body.ApplyWarnings == nil {
			t.Fatalf("the intent's read: %#v", read)
		}
		var n int32
		for _, l := range *r.Body.ApplyWarnings {
			if l.NotCompared != nil {
				n += *l.NotCompared
			}
		}
		return n
	}
	if n := notCompared(); n != 1 {
		t.Errorf("machines not compared, as the read says: %d, want 1", n)
	}
	need := conflict(create(nil, h.ids[0]), server.ApplyConflictWarningsNotAcknowledged)
	if need.Warnings == nil || len(*need.Warnings) == 0 {
		t.Fatalf("a kubelet argument that differs carries no warning: %#v", need)
	}
	// A comparison that counted paths it did not name cannot be judged.
	report(h.ids[1], 2)
	conflict(create(*need.Warnings), server.ApplyConflictIntentNotCompared)
	report(h.ids[1], 0, sysctl)
	if n := notCompared(); n != 0 {
		t.Errorf("machines not compared once both are: %d", n)
	}
	// A machine whose report names a path the hub cannot judge is not
	// bound to anything: it is counted as not compared.
	report(h.ids[1], 0, sysctl, server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls", State: server.IntentInvalid})
	if n := notCompared(); n != 1 {
		t.Errorf("machines not compared with one judged in part: %d, want 1", n)
	}
	report(h.ids[1], 0, sysctl)
	// A path only the machine holds, which the manage mode never changes,
	// would be taken away: refused.
	report(h.ids[0], 0, sysctl, server.IntentPathResult{Document: "v1alpha1", Path: "machine.token", State: server.IntentExtra})
	refused := conflict(create(*need.Warnings), server.ApplyConflictIntentNotApplied)
	if refused.NotApplied == nil || !slices.ContainsFunc(*refused.NotApplied, func(p server.ApplyWarningPath) bool { return p.Path != nil && *p.Path == "machine.token" }) {
		t.Errorf("the path never applied is not named: %#v", refused.NotApplied)
	}
	// The first machine is held to a layer's value at the path: the layer
	// is in what it is bound to.
	layered := sysctl
	layered.LayerId = ptr("workers")
	report(h.ids[0], 0, layered)
	r := h.made(create(*need.Warnings))
	offerAt := func(epoch int64) *linkv1alpha1.ApplyOffer {
		t.Helper()
		var o *linkv1alpha1.ApplyOffer
		h.write(func(q store.Queries) (err error) {
			o, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
			return err
		})
		return o
	}
	// A later session that does not say it takes the form is offered
	// nothing, and the request ends.
	later := h.agentSays(true)
	if o := offerAt(later); o != nil {
		t.Fatalf("offered to a session that did not say it takes the form: %v", o)
	}
	var row store.ApplyRequest
	if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
		row, err = q.GetApplyRequest(h.ctx, r.Id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if row.State != string(server.ApplyFailed) || row.Reason.String != string(server.ApplyReasonIntentRefused) {
		t.Errorf("the request after the offer: %s %s, want failed %s", row.State, row.Reason.String, server.ApplyReasonIntentRefused)
	}
	// The session that says it is offered the request.
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", later); return err })
	h.made(create(*need.Warnings))
	o := offerAt(later)
	if o == nil || o.GetIntentDigest() != digest {
		t.Fatalf("the request was not offered to the session that takes the form: %v", o)
	}
	// The offer says what the request was judged on, per machine: the
	// digest of the differences each report named.
	want := intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}})
	wantLayered := intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State), Layer: "workers"}})
	got := map[string]string{}
	for _, x := range o.GetShown() {
		got[x.GetMachine()] = x.GetDigest()
	}
	if len(got) != 2 || got["10.5.0.2"] != wantLayered || got["10.5.0.3"] != want {
		t.Errorf("what the request was judged on: %v, want %s (under the layer) and %s", got, wantLayered, want)
	}
	// A request of the whole form the store holds without what it was
	// judged on is given to no agent.
	h.write(func(q store.Queries) error {
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		r, err := q.GetApplyRequest(h.ctx, o.GetRequest())
		if err != nil {
			return err
		}
		r.Shown = sql.NullString{}
		unbound, why, err := h.link.offerOf(h.ctx, q, c, r, later)
		if err != nil {
			return err
		}
		if unbound != nil || why != string(server.ApplyReasonIntentRefused) {
			t.Errorf("a request stored without what it was judged on: %v %q, want refused %s", unbound, why, server.ApplyReasonIntentRefused)
		}
		return nil
	})
}
