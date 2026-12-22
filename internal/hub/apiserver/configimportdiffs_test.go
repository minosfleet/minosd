package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/livelist"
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

// Machines are one entry only where state, layer and both values agree;
// the times are the hub's and outlive a new version; the list's bounds
// count each difference once and leave values out past their budget; a
// machine whose comparison did not name every path is not compared.
func TestTheDifferencesOfAnImportKeepTheirBounds(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4", "10.5.0.5")
	a, b, c, d := h.ids[0], h.ids[1], h.ids[2], h.ids[3]
	head := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"
	text := head + "  sysctls:\n    a: \"2\"\n"
	read := func(v string) string { return head + "  sysctls:\n    a: \"" + v + "\"\n" }
	covers, err := json.Marshal(h.ids)
	if err != nil {
		t.Fatal(err)
	}
	var set intentSet
	put := func(version int64) {
		t.Helper()
		h.write(func(q store.Queries) (err error) {
			if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: version, Digest: core.Digest(text), Form: "whole",
				SavedByKind: "anonymous", Etag: "e2", MachineIds: sql.NullString{String: string(covers), Valid: true}}); err != nil {
				return err
			}
			set, _, err = readIntentSet(h.ctx, q, "cl-1")
			return err
		})
	}
	put(1)
	h.write(func(q store.Queries) error {
		if err := q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-d", ClusterID: "cl-1", Target: `{"kind":"machine","machineId":"` + d + `"}`,
			Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"2\"\n", SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		reading, err := json.Marshal(intent.ImportReading{Machines: []intent.ImportMachine{
			{ID: a, Role: "worker", Text: read("1")}, {ID: b, Role: "worker", Text: read("1")}, {ID: c, Role: "worker", Text: read("3")}, {ID: d, Role: "worker", Text: read("1")}}})
		if err != nil {
			return err
		}
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReady), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), ReadAt: sql.NullInt64{Int64: store.Micros(h.clock), Valid: true},
			ExpiresAt: sql.NullInt64{Int64: store.Micros(h.clock.Add(time.Hour)), Valid: true}, Reading: sql.NullString{String: string(reading), Valid: true}})
	})
	h.write(func(q store.Queries) (err error) { set, _, err = readIntentSet(h.ctx, q, "cl-1"); return err })
	report := func(machine string, when time.Time, entries ...server.IntentPathResult) {
		t.Helper()
		p, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error {
			in := reportIn{clusterID: "cl-1", machineID: machine, version: set.Version, digest: set.digest, talos: "v1.14.5", whole: true}
			_, _, err := writeReport(h.ctx, q, in, string(p), when)
			return err
		})
	}
	earlier := h.clock.Add(-time.Hour)
	// A time a caller sends is not kept.
	forged := earlier.Add(-24 * time.Hour)
	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers, Since: &forged}
	for _, m := range []string{a, b, c} {
		report(m, earlier, sysctl)
	}
	report(d, earlier, server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers, LayerId: ptr("ly-d")})
	// A new version over the same difference: the time stays.
	put(2)
	h.write(func(q store.Queries) (err error) { set, _, err = readIntentSet(h.ctx, q, "cl-1"); return err })
	for _, m := range []string{a, b, c} {
		report(m, h.clock, server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers})
	}
	report(d, h.clock, server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers, LayerId: ptr("ly-d")})
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	get := func() server.ConfigImportDifferences {
		t.Helper()
		resp, err := h.s.GetConfigImportDifferences(op, server.GetConfigImportDifferencesRequestObject{ClusterId: "cl-1", Id: "ci-1"})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := resp.(server.GetConfigImportDifferences200JSONResponse)
		if !ok {
			t.Fatalf("not read: %#v", resp)
		}
		return server.ConfigImportDifferences(r)
	}
	r := get()
	if len(r.Differences) != 3 {
		t.Fatalf("a, b alike; c another value; d another layer: %+v", r.Differences)
	}
	ab, cv, dl := r.Differences[0], r.Differences[1], r.Differences[2]
	if len(ab.Machines) != 2 || len(cv.Machines) != 1 || cv.Machines[0].MachineId != c || str(cv.Cluster) != "\"3\"\n" ||
		len(dl.Machines) != 1 || dl.Machines[0].MachineId != d || dl.LayerId == nil || *dl.LayerId != "ly-d" {
		t.Errorf("grouping: %+v", r.Differences)
	}
	want := earlier.UTC().Truncate(time.Second)
	for _, m := range ab.Machines {
		if m.Since == nil || !m.Since.Equal(want) {
			t.Errorf("machine %s: since %v, want %v (kept across the version, not the caller's)", m.MachineId, m.Since, want)
		}
	}
	// The bounds: one difference over the list's bound counts once, and
	// values past the answer's budget are left out.
	defer func(n, v int) { maxDifferences, maxDifferenceValues = n, v }(maxDifferences, maxDifferenceValues)
	maxDifferences, maxDifferenceValues = 1, 8
	r = get()
	if len(r.Differences) != 1 || r.LeftOut != 2 || r.Differences[0].Hub == nil {
		t.Errorf("a bound of one: %d given, %d left out, %+v", len(r.Differences), r.LeftOut, r.Differences)
	}
	// Of the three left out, one is held by two machines.
	maxDifferences = 0
	if r = get(); len(r.Differences) != 0 || r.LeftOut != 3 {
		t.Errorf("a bound of none: %d given, %d left out", len(r.Differences), r.LeftOut)
	}
	maxDifferences, maxDifferenceValues = 1000, 1
	if r = get(); r.Differences[0].ValuesLeftOut == nil || r.Differences[0].Hub != nil || r.Differences[0].Cluster != nil {
		t.Errorf("past the values' budget: %+v", r.Differences[0])
	}
	maxDifferenceValues = 8 << 20
	// A comparison that counted paths it did not name.
	h.write(func(q store.Queries) error {
		rep, err := q.GetIntentReport(h.ctx, c)
		if err != nil {
			return err
		}
		rep.UnnamedExtra = 1
		return q.PutIntentReport(h.ctx, rep)
	})
	if r = get(); len(r.NotCompared) != 1 || r.NotCompared[0] != c || len(r.Differences) != 2 {
		t.Errorf("a comparison with unnamed paths: %v, %+v", r.NotCompared, r.Differences)
	}
}

// A path whose state came while the comparison stayed at one version is
// marked changed on the machine, and an apply of the machine then asks for
// overwritesChange; a state that came with a new version is a save's.
func TestAChangeOnTheMachineIsToldFromASave(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	a := h.ids[0]
	text := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"2\"\n"
	var set intentSet
	put := func(version int64, body string) {
		t.Helper()
		h.write(func(q store.Queries) (err error) {
			if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: body, Version: version, Digest: core.Digest(body), Form: "whole",
				SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers()}); err != nil {
				return err
			}
			set, _, err = readIntentSet(h.ctx, q, "cl-1")
			return err
		})
	}
	report := func(when time.Time, entries ...server.IntentPathResult) map[pathAt]bool {
		t.Helper()
		p, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		marked := map[pathAt]bool{}
		h.write(func(q store.Queries) error {
			in := reportIn{clusterID: "cl-1", machineID: a, version: set.Version, digest: set.digest, talos: "v1.14.5", whole: true}
			if _, _, err := writeReport(h.ctx, q, in, string(p), when); err != nil {
				return err
			}
			r, err := q.GetIntentReport(h.ctx, a)
			if err != nil {
				return err
			}
			var got []server.IntentPathResult
			if err := json.Unmarshal([]byte(r.Paths), &got); err != nil {
				return err
			}
			for _, e := range got {
				if e.ChangedOnMachine != nil && *e.ChangedOnMachine {
					marked[pathAt{e.Document, e.Path, e.State}] = true
				}
			}
			return nil
		})
		return marked
	}
	x := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}
	z := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.z", State: server.IntentExtra}
	w := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.w", State: server.IntentAbsent}
	put(1, text)
	if m := report(h.clock.Add(-time.Hour), x); len(m) != 0 {
		t.Errorf("a first report marks %v", m)
	}
	if m := report(h.clock.Add(-time.Minute), x, z); len(m) != 1 || !m[pathAt{z.Document, z.Path, z.State}] {
		t.Errorf("a path that came on the same version: %v", m)
	}
	machines := []server.Machine{}
	h.write(func(q store.Queries) (err error) { machines, err = clusterMachines(h.ctx, q, "cl-1"); return err })
	h.write(func(q store.Queries) error {
		need, _, _, compared, err := wholeRequestWarnings(h.ctx, q, set, machines, []string{a}, h.clock)
		if err != nil {
			return err
		}
		if !compared || !slices.Contains(need, server.ApplyWarningOverwritesChange) {
			t.Errorf("an apply over a change on the machine asks for %v (compared %v)", need, compared)
		}
		return nil
	})
	// Acknowledged, the request is made and names the word.
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", epoch); return err })
	key := "k-" + t.Name()
	keyNone := key + "-none"
	none, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1",
		Body:   &server.ApplyRequestCreate{IntentVersion: set.Version, MachineIds: &[]string{a}},
		Params: server.CreateApplyRequestParams{IdempotencyKey: &keyNone}})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := none.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictWarningsNotAcknowledged ||
		p.Warnings == nil || !slices.Contains(*p.Warnings, server.ApplyWarningOverwritesChange) {
		t.Errorf("a request that does not acknowledge overwritesChange: %#v", none)
	}
	var ack []server.ApplyWarning
	h.write(func(q store.Queries) (err error) {
		ack, _, _, _, err = wholeRequestWarnings(h.ctx, q, set, machines, []string{a}, h.clock)
		return err
	})
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1",
		Body:   &server.ApplyRequestCreate{IntentVersion: set.Version, MachineIds: &[]string{a}, AcknowledgedWarnings: &ack},
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		t.Fatalf("a request acknowledging overwritesChange: %v", err)
	}
	made := h.made(resp)
	if !slices.Contains(made.AcknowledgedWarnings, server.ApplyWarningOverwritesChange) {
		t.Errorf("the request made acknowledges %v; want overwritesChange among them", made.AcknowledgedWarnings)
	}
	// Its offer carries the word to the agent, which passes it over.
	h.write(func(q store.Queries) error {
		r, err := q.GetApplyRequest(h.ctx, made.Id)
		if err != nil {
			return err
		}
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		o, why, err := h.link.offerOf(h.ctx, q, c, r, epoch)
		if err != nil {
			return err
		}
		if o == nil || !slices.Contains(o.GetAcknowledgedWarnings(), string(server.ApplyWarningOverwritesChange)) {
			t.Errorf("the offer: %v %q; want overwritesChange among its acknowledged words", o, why)
		}
		return nil
	})
	// A new version: the mark of a change stays while its state does, and
	// what comes with the version is not marked.
	put(2, text+"    w: \"1\"\n")
	if m := report(h.clock, x, z, w); len(m) != 1 || !m[pathAt{z.Document, z.Path, z.State}] {
		t.Errorf("after a save: %v", m)
	}
}

// A report kept by a hub that stamped no times names its differences
// without one: they are not new, so the next report of the same version
// marks only what it did not name. One the hub cannot read marks nothing.
func TestAReportKeptWithoutTimesMarksNothingOld(t *testing.T) {
	x := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}
	z := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.z", State: server.IntentExtra}
	enc := func(es ...server.IntentPathResult) string {
		b, err := json.Marshal(es)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	marked := func(out string, timeless bool) map[string]bool {
		var got []server.IntentPathResult
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, e := range got {
			if e.ChangedOnMachine != nil && *e.ChangedOnMachine {
				m[e.Path] = true
			}
			if timeless && e.Path == x.Path && e.Since != nil {
				t.Errorf("a difference kept without a time is given one: %v", *e.Since)
			}
		}
		return m
	}
	out, err := withSince(enc(x, z), enc(x), true, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := marked(out, true); len(m) != 1 || !m[z.Path] {
		t.Errorf("after a report kept without times: %v", m)
	}
	out, err = withSince(enc(x, z), "not json", true, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := marked(out, false); len(m) != 0 {
		t.Errorf("after a kept report the hub cannot read: %v", m)
	}
}

// A layer that begins to reach a machine under the same version (its Node
// got the label the layer selects by) brings differences the machine did
// not make: they are new, and not marked as changed on the machine. A
// path of a layer that reached it before is.
func TestADifferenceOfALayerThatJustReachedIsNotTheMachines(t *testing.T) {
	enc := func(es ...server.IntentPathResult) string {
		b, err := json.Marshal(es)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	marked := func(out string) map[string]bool {
		var got []server.IntentPathResult
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, e := range got {
			if e.Since == nil {
				t.Errorf("%s has no time", e.Path)
			}
			if e.ChangedOnMachine != nil && *e.ChangedOnMachine {
				m[e.Path] = true
			}
		}
		return m
	}
	base := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}
	late := server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeAnnotations.m", State: server.IntentAbsent, LayerId: ptr("ly-late")}
	old := server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeAnnotations.o", State: server.IntentAbsent, LayerId: ptr("ly-old")}
	// The whole form: the kept report counted ly-old, and named nothing.
	out, err := withSince(enc(base, late, old), "[]", true, now, arrivedLayers(true, `["ly-old"]`, func(string) bool { return false }))
	if err != nil {
		t.Fatal(err)
	}
	if m := marked(out); len(m) != 2 || !m[base.Path] || !m[old.Path] {
		t.Errorf("the whole form: %v", m)
	}
	// The patches form: the kept report named ly-old's path as matching.
	was := old
	was.State = server.IntentMatches
	out, err = withSince(enc(base, late, old), enc(was), true, now, arrivedLayers(false, "", func(string) bool { return false }))
	if err != nil {
		t.Fatal(err)
	}
	if m := marked(out); len(m) != 2 || !m[base.Path] || !m[old.Path] {
		t.Errorf("the patches form: %v", m)
	}
}

// The hub's own warnings are no word of the agent's list: each is read
// back as the hub's.
func TestTheHubsWordsAreNoneOfTheAgents(t *testing.T) {
	for _, w := range hubWords {
		if livelist.IsWord(string(w)) {
			t.Errorf("%s is a word of the agent's list too", w)
		}
	}
}
