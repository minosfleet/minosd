package apiserver

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
)

// What the comparisons say changes is what a request is judged by: a path
// that differs brings its warning, a machine whose comparison counted paths
// it did not name, or named one the hub cannot judge, is counted as not
// compared, a path the manage mode never changes refuses the request, and
// the layer that gives a value is in what the machine is bound to.
func TestAnApplyIsJudgedByWhatTheComparisonSaysChanges(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	digest := h.putSettings(settingsText, "1.14")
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
	h.made(create(*need.Warnings))
	want := map[string]string{
		"10.5.0.2": intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State), Layer: "workers"}}),
		"10.5.0.3": intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}}),
	}
	got := map[string]string{}
	for _, x := range h.offer().GetShown() {
		got[x.GetMachine()] = x.GetDigest()
	}
	if !maps.Equal(got, want) {
		t.Errorf("what the request was judged on: %v, want %v", got, want)
	}
}
