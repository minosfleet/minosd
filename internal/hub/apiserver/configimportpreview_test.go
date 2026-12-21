package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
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
		if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: core.Digest(text), Form: "whole", SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers()}); err != nil {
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
		if err := q.InsertCluster(h.ctx, store.Cluster{ID: "cl-2", Name: "two", Etag: "e", CreatedAt: store.Micros(h.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		set, _, err = readIntentSet(h.ctx, q, "cl-1")
		return err
	})
	// A report as an honest agent makes it from the same read: the
	// differences of the read against what reaches the machine.
	honest := func(ids string) string {
		t.Helper()
		var layers []string
		if err := json.Unmarshal([]byte(ids), &layers); err != nil {
			t.Fatal(err)
		}
		parts, err := set.wholeParts()
		if err != nil {
			t.Fatal(err)
		}
		reach, err := intent.ReachedLayers(parts, worker, layers)
		if err != nil {
			t.Fatal(err)
		}
		r, err := wholeimport.Render(reach)
		if err != nil {
			t.Fatal(err)
		}
		diffs, err := wholeimport.Compare(r, read)
		if err != nil {
			t.Fatal(err)
		}
		entries := []server.IntentPathResult{}
		for _, d := range diffs {
			e := server.IntentPathResult{Document: d.Path.Document, Path: d.Path.Path, State: server.IntentPathState(d.State)}
			if d.Layer != "" {
				e.LayerId = ptr(d.Layer)
			}
			entries = append(entries, e)
		}
		b, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	put := func(r store.IntentReport) {
		t.Helper()
		h.write(func(q store.Queries) error { return q.PutIntentReport(h.ctx, r) })
	}
	reportOf := func(machine, ids string, age time.Duration) store.IntentReport {
		return store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: set.digest,
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock.Add(-age)), Paths: honest(ids), Reached: ids}
	}
	reached := func(machine, ids string, age time.Duration) { t.Helper(); put(reportOf(machine, ids, age)) }
	as := func(role auth.Role) context.Context {
		return auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{"cl-1"}}}})
	}
	preview := func(ctx context.Context, machine string) server.GetConfigImportPreviewResponseObject {
		t.Helper()
		resp, err := h.s.GetConfigImportPreview(ctx, server.GetConfigImportPreviewRequestObject{ClusterId: "cl-1", Id: "ci-1", MachineId: machine})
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

	// A report that is not of the intent's current version and digest, of
	// the whole form, of this cluster, or that is from the future.
	for name, change := range map[string]func(*store.IntentReport){
		"another version":     func(r *store.IntentReport) { r.IntentVersion = 2 },
		"another digest":      func(r *store.IntentReport) { r.IntentDigest = "sha256:0" },
		"of the patches form": func(r *store.IntentReport) { r.Reached = "" },
		"of another cluster":  func(r *store.IntentReport) { r.ClusterID = "cl-2" },
		"from a clock ahead":  func(r *store.IntentReport) { r.ReportedAt = store.Micros(h.clock.Add(time.Minute)) },
		"with unnamed extras": func(r *store.IntentReport) { r.UnnamedExtra = 1 },
	} {
		r := reportOf(worker, `["ly-l"]`, 0)
		change(&r)
		put(r)
		resp := preview(op, worker)
		want := server.ConfigImportConflictNotCompared
		if got, ok := resp.(server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse); !ok || got.Conflict != want {
			t.Errorf("%s: %#v, want refused %s", name, resp, want)
		}
	}
	// A comparison that names other differences than the read: the
	// machine changed since the import, as when a path was added by hand.
	r := reportOf(worker, `["ly-l"]`, 0)
	r.Paths = `[]`
	put(r)
	refused(preview(op, worker), server.ConfigImportConflictMachineChanged)
	// The same paths in another state: the digest holds the state.
	r = reportOf(worker, `["ly-l"]`, 0)
	r.Paths = strings.Replace(r.Paths, `"state":"differs"`, `"state":"absent"`, 1)
	if !strings.Contains(r.Paths, `"absent"`) {
		t.Fatalf("no path differs in the report: %s", r.Paths)
	}
	put(r)
	refused(preview(op, worker), server.ConfigImportConflictMachineChanged)
	// A machine on a line the manage mode does not change.
	r = reportOf(worker, `["ly-l"]`, 0)
	r.TalosVersion = "v1.99.0"
	put(r)
	refused(preview(op, worker), server.ConfigImportConflictLineNotManaged)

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
	// What a request is judged on gives the preview's digest back: a
	// request that echoes it holds while the machine is compared so.
	requestDigest := func() string {
		t.Helper()
		var d string
		h.write(func(q store.Queries) error {
			machines, err := clusterMachines(h.ctx, q, "cl-1")
			if err != nil {
				return err
			}
			_, shown, _, _, compared, err := wholeChanging(h.ctx, q, set, machines, []string{worker}, h.clock)
			if err != nil || !compared {
				t.Fatalf("not compared: %v", err)
			}
			d = previewDigest("ci-1", set.Version, set.digest, shown["10.5.0.3"])
			return nil
		})
		return d
	}
	if !previewDigestForm.MatchString(got.PreviewDigest) || requestDigest() != got.PreviewDigest {
		t.Errorf("the preview's digest %q is not what a request is judged on", got.PreviewDigest)
	}
	// The label layer reaches the machine only as its report says.
	reached(worker, `[]`, 0)
	again, ok := preview(op, worker).(server.GetConfigImportPreview200JSONResponse)
	if !ok || strings.Contains(again.Diff, "b: \"3\"") {
		t.Errorf("a label layer the report did not name is in the preview: %#v", again)
	}
	// The node's labels moved after the preview: a request that echoes
	// the first preview no longer holds, the new one does.
	if d := requestDigest(); d == got.PreviewDigest || d != again.PreviewDigest {
		t.Errorf("a reach changed after the preview: request %q, previews %q then %q", d, got.PreviewDigest, again.PreviewDigest)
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

var previewDigestForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
