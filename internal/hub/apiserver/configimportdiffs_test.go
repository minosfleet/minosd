package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// The differences of an import's read: per path, the machines that differ
// alike, with the values on both sides and since when each machine's
// comparison has named the path so; the machines the version does not
// cover, the covered ones not read and those not compared are named apart.
func TestTheDifferencesOfAnImportGroupMachinesWithTheirValues(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	a, b, joined := h.ids[0], h.ids[1], h.ids[2]
	text := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"2\"\n"
	read := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"1\"\n"
	extra := read + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n"
	covers, err := json.Marshal([]string{a, b, "mc-gone"})
	if err != nil {
		t.Fatal(err)
	}
	var set intentSet
	h.write(func(q store.Queries) (err error) {
		if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: core.Digest(text), Form: "whole",
			SavedByKind: "anonymous", Etag: "e2", MachineIds: sql.NullString{String: string(covers), Valid: true}}); err != nil {
			return err
		}
		reading, err := json.Marshal(intent.ImportReading{Machines: []intent.ImportMachine{
			{ID: a, Role: "controlplane", Text: read}, {ID: b, Role: "worker", Text: extra}, {ID: joined, Role: "worker", Text: read}}})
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
	// Each machine's report goes through the hub's own write; a path's
	// time stays while its state does.
	earlier := h.clock.Add(-time.Hour)
	report := func(machine string, when time.Time, entries ...server.IntentPathResult) {
		t.Helper()
		p, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error {
			in := reportIn{clusterID: "cl-1", machineID: machine, version: 1, digest: set.digest, talos: "v1.14.5", whole: true}
			_, _, err := writeReport(h.ctx, q, in, string(p), when)
			return err
		})
	}
	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}
	doc := server.IntentPathResult{Document: "TimeSyncConfig", State: server.IntentExtra}
	report(a, earlier, sysctl)
	// A new path in the next report: the report is written again, and the
	// path that stayed keeps its time.
	report(a, h.clock, sysctl, server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.z", State: server.IntentAbsent})
	report(b, h.clock, sysctl, doc)
	h.write(func(q store.Queries) error {
		r, err := q.GetIntentReport(h.ctx, a)
		if err != nil {
			return err
		}
		if got := sinceOf(r)[pathAt{"v1alpha1", "machine.sysctls.a", server.IntentDiffers}]; !got.Equal(earlier.UTC().Truncate(time.Second)) {
			t.Errorf("the time a state was first named: %v, want %v", got, earlier)
		}
		return nil
	})
	as := func(role auth.Role) context.Context {
		return auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{"cl-1"}}}})
	}
	get := func(ctx context.Context) server.GetConfigImportDifferencesResponseObject {
		t.Helper()
		resp, err := h.s.GetConfigImportDifferences(ctx, server.GetConfigImportDifferencesRequestObject{ClusterId: "cl-1", Id: "ci-1"})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if _, ok := get(as(auth.Viewer)).(server.GetConfigImportDifferences403ApplicationProblemPlusJSONResponse); !ok {
		t.Error("a viewer reads the values of a read")
	}
	resp, ok := get(as(auth.Operator)).(server.GetConfigImportDifferences200JSONResponse)
	if !ok {
		t.Fatalf("not read: %#v", get(as(auth.Operator)))
	}
	got := map[string]server.ConfigImportDifference{}
	for _, d := range resp.Differences {
		got[string(d.State)+" "+d.Document+" "+d.Path] = d
	}
	if len(got) != 3 {
		t.Fatalf("differences: %+v", resp.Differences)
	}
	s := got["differs v1alpha1 machine.sysctls.a"]
	if len(s.Machines) != 2 || s.Machines[0].MachineId != a || s.Machines[1].MachineId != b || str(s.Hub) != "\"2\"\n" || str(s.Cluster) != "\"1\"\n" {
		t.Errorf("a change on both machines: %+v", s)
	}
	if s.Machines[0].Since == nil || !s.Machines[0].Since.Equal(earlier.UTC().Truncate(time.Second)) || s.Machines[1].Since == nil || !s.Machines[1].Since.Equal(h.clock.UTC().Truncate(time.Second)) {
		t.Errorf("since: %+v", s.Machines)
	}
	if d := got["extra TimeSyncConfig "]; len(d.Machines) != 1 || d.Machines[0].MachineId != b || d.Hub != nil || str(d.Cluster) != "apiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n" {
		t.Errorf("a document only one machine holds: %+v", d)
	}
	if len(resp.NotCovered) != 1 || resp.NotCovered[0] != joined || len(resp.NotRead) != 1 || resp.NotRead[0] != "mc-gone" || len(resp.NotCompared) != 0 {
		t.Errorf("not covered %v, not read %v, not compared %v", resp.NotCovered, resp.NotRead, resp.NotCompared)
	}
	// A machine whose comparison is gone is named, and its differences are
	// not given: the hub cannot tell which layers reach it.
	h.write(func(q store.Queries) error { _, err := q.DeleteIntentReport(h.ctx, b); return err })
	resp, ok = get(as(auth.Operator)).(server.GetConfigImportDifferences200JSONResponse)
	if !ok || len(resp.NotCompared) != 1 || resp.NotCompared[0] != b || len(resp.Differences) != 1 || len(resp.Differences[0].Machines) != 1 {
		t.Errorf("a machine not compared: %+v", resp)
	}
}

func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
