package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// What the agent says of a machine it could not compare reaches the API: a
// machine that waits for its comparison and one whose comparison never
// comes were the same to a reader. The time is when it was first said, a
// comparison ends it, and it is of the version it was said of.
func TestAMachineNotComparedSaysWhy(t *testing.T) {
	h := handHub(t, "role")
	id := h.ids[1]
	first := h.clock
	viewer := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Viewer, Clusters: []string{"cl-1"}}}})
	say := func(why linkv1alpha1.NotComparedReason, at time.Time) {
		t.Helper()
		var set intentSet
		h.write(func(q store.Queries) (err error) { set, _, err = readIntentSet(h.ctx, q, "cl-1"); return err })
		write, err := (&IntentReports{Store: h.db}).Prepare(h.ctx, "cl-1", &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: "10.5.0.3",
			IntentVersion: uint64(set.Version), IntentDigest: set.digest, NotCompared: true, NotComparedReason: why}, at) //nolint:gosec // a version of the test
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error { _, _, err := write(h.ctx, q); return err })
	}
	report := func() server.IntentReport {
		t.Helper()
		got, err := h.s.GetMachineIntentReport(viewer, server.GetMachineIntentReportRequestObject{MachineId: id})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := got.(server.GetMachineIntentReport200JSONResponse)
		if !ok {
			t.Fatalf("the report: %#v", got)
		}
		return server.IntentReport(r)
	}
	cannot := func() int32 {
		t.Helper()
		c := []server.Cluster{{Id: "cl-1", Observed: &server.ClusterObserved{}}}
		if err := h.s.withIntentCounts(h.ctx, c); err != nil || c[0].Observed.Intent == nil {
			t.Fatalf("the cluster's counts: %+v, %v", c[0].Observed.Intent, err)
		}
		return c[0].Observed.Intent.CannotCompare
	}
	is := func(when string, why server.IntentNotComparedReason, since time.Time, counted int32) {
		t.Helper()
		r := report()
		if r.Comparison != server.None || r.IntentVersion != nil || r.NotCompared == nil || r.NotCompared.Reason != why || !r.NotCompared.Since.Equal(since) {
			t.Errorf("%s: %+v, not compared %+v; want %s since %s", when, r, r.NotCompared, why, since)
		}
		if n := cannot(); n != counted {
			t.Errorf("%s: %d machines cannot be compared, want %d", when, n, counted)
		}
	}
	h.write(func(q store.Queries) error { _, err := q.DeleteIntentReports(h.ctx, "cl-1"); return err })
	if r := report(); r.Comparison != server.None || r.NotCompared != nil || cannot() != 0 {
		t.Errorf("before the agent said anything: %+v", r)
	}
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_READ, first)
	is("not read, just now", server.NotRead, first, 0)
	h.clock = first.Add(11 * time.Minute)
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_READ, h.clock)
	is("not read for long", server.NotRead, first, 1)
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_REPORT_REFUSED, h.clock)
	is("refused by the hub", server.ReportRefused, h.clock, 1)
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOTHING_REACHES, h.clock)
	is("nothing reaches it", server.NothingReaches, h.clock, 0)
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_UNSPECIFIED, h.clock)
	is("an agent that does not say why", server.NotSaid, h.clock, 0)
	say(99, h.clock)
	is("a reason this hub does not know", server.NotSaid, h.clock, 0)

	h.handReport(id, server.IntentDiffers, []string{"ly-1"}, h.clock)
	if r := report(); r.Comparison != server.Current || r.NotCompared != nil {
		t.Errorf("compared again: %+v", r)
	}
	say(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_JUDGED, h.clock)
	is("cannot be judged", server.NotJudged, h.clock, 1)
	h.handVersion(2)
	if r := report(); r.NotCompared != nil || cannot() != 0 {
		t.Errorf("a new version: said of the one before: %+v", r.NotCompared)
	}
}
