package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A preview diffs the import's read of a machine against the intent's
// parts that reach it, with the label layers the machine's current report
// said reached it; it is refused where there is nothing to diff.
func TestAPreviewDiffsAMachineAgainstWhatReachesIt(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	worker := h.ids[1]
	text := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"2\"\n"
	read := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n"
	var set intentSet
	h.write(func(q store.Queries) (err error) {
		if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: core.Digest(text), Form: "whole", SavedByKind: "anonymous", Etag: "e2"}); err != nil {
			return err
		}
		if err := q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-l", ClusterID: "cl-1", Target: `{"kind":"labels","labels":{"pool":"a"}}`,
			Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    b: \"3\"\n", SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		reading, err := json.Marshal(intent.ImportReading{Machines: []intent.ImportMachine{{ID: worker, Role: "worker", Text: read}}})
		if err != nil {
			return err
		}
		if err := q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReady), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), ReadAt: sql.NullInt64{Int64: store.Micros(h.clock), Valid: true},
			ExpiresAt: sql.NullInt64{Int64: store.Micros(h.clock.Add(time.Hour)), Valid: true}, Reading: sql.NullString{String: string(reading), Valid: true}}); err != nil {
			return err
		}
		set, _, err = readIntentSet(h.ctx, q, "cl-1")
		return err
	})
	reached := func(machine, ids string, age time.Duration) {
		t.Helper()
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: set.digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock.Add(-age)), Paths: "[]", Reached: ids})
		})
	}
	as := func(role auth.Role) context.Context {
		return auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{"cl-1"}}}})
	}
	preview := func(ctx context.Context, machine string) server.GetConfigImportPreviewResponseObject {
		t.Helper()
		resp, err := h.s.GetConfigImportPreview(ctx, server.GetConfigImportPreviewRequestObject{ClusterId: "cl-1", Id: "ci-1", Params: server.GetConfigImportPreviewParams{MachineId: machine}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	refused := func(resp server.GetConfigImportPreviewResponseObject, want server.ConfigImportConflict) {
		t.Helper()
		got, ok := resp.(server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse)
		if !ok || got.Conflict != want {
			t.Errorf("want refused %s: %#v", want, resp)
		}
	}
	op := as(auth.Operator)

	// A report of the whole form from the link keeps the label layers it
	// says reached the machine.
	reports := &IntentReports{Store: h.db}
	req := &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: "10.5.0.3", IntentVersion: 1, IntentDigest: set.digest, TalosVersion: "v1.14.5",
		Whole: true, ReachedLayers: []string{"ly-l"}}
	write, err := reports.Prepare(h.ctx, "cl-1", req, h.clock)
	if err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		_, _, err := write(h.ctx, q)
		return err
	})
	h.write(func(q store.Queries) error {
		r, err := q.GetIntentReport(h.ctx, worker)
		if err != nil {
			return err
		}
		if r.Reached != `["ly-l"]` {
			t.Errorf("the layers the report said reached the machine: %q", r.Reached)
		}
		_, err = q.DeleteIntentReports(h.ctx, "cl-1")
		return err
	})

	// No comparison of the machine yet.
	refused(preview(op, worker), server.ConfigImportConflictNotCompared)
	// A comparison too old for a request.
	reached(worker, `["ly-l"]`, recordAge+time.Second)
	refused(preview(op, worker), server.ConfigImportConflictNotCompared)

	reached(worker, `["ly-l"]`, 0)
	resp := preview(op, worker)
	got, ok := resp.(server.GetConfigImportPreview200JSONResponse)
	if !ok {
		t.Fatalf("no preview: %#v", resp)
	}
	for _, want := range []string{"-    a: \"1\"", "+    a: \"2\"", "+    b: \"3\"", "-kind: TimeSyncConfig"} {
		if !strings.Contains(got.Diff, want) {
			t.Errorf("the diff does not show %q:\n%s", want, got.Diff)
		}
	}
	if got.MachineId != worker || got.ImportId != "ci-1" || got.IntentVersion != 1 || got.Removed == 0 || got.Added == 0 {
		t.Errorf("the preview: %+v", got)
	}
	// The label layer reaches the machine only as its report says.
	reached(worker, `[]`, 0)
	if got, ok := preview(op, worker).(server.GetConfigImportPreview200JSONResponse); !ok || strings.Contains(got.Diff, "b: \"3\"") {
		t.Errorf("a label layer the report did not name is in the preview: %#v", got)
	}
	// A machine the import did not read.
	reached(h.ids[0], `[]`, 0)
	refused(preview(op, h.ids[0]), server.ConfigImportConflictMachineNotRead)
	// Only those who read the text.
	if _, ok := preview(as(auth.Viewer), worker).(server.GetConfigImportPreview403ApplicationProblemPlusJSONResponse); !ok {
		t.Error("a viewer read a preview")
	}
	// An intent of the patches form has no preview.
	h.write(func(q store.Queries) error {
		return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: "machine: {}\n", Version: 2, Digest: core.Digest("machine: {}\n"), SavedByKind: "anonymous", Etag: "e3"})
	})
	refused(preview(op, worker), server.ConfigImportConflictNotWhole)
}
