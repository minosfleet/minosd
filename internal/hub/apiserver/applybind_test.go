package apiserver

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A request of the whole form made after a config import is bound to that
// import's read of each of its machines: the hub takes the import only when
// it is ready, of the cluster, read every machine of the request with its
// digest, and only from an agent that said it checks reads; the offer
// carries each machine's read, and goes only to such a session.
func TestAWholeApplyIsBoundToTheReadItWasShown(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	text := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"
	digest := intent.Digest(text)
	h.write(func(q store.Queries) error {
		return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: digest, Form: "whole", SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers()})
	})
	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.kubelet.extraArgs.max-pods", State: server.IntentDiffers}
	b, err := json.Marshal([]server.IntentPathResult{sysctl})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range h.ids {
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(b)})
		})
	}
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", epoch); return err })
	read := func(c byte) string { return "0123456789abcdef:" + strings.Repeat(string(c), 64) }
	imported := func(id string, ms ...view.ImportMachine) {
		t.Helper()
		rjs, err := json.Marshal(view.ImportReading{Machines: ms})
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error {
			return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: id, ClusterID: "cl-1", State: string(server.ConfigImportStateReady), Machines: "[]",
				RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), ReadAt: sql.NullInt64{Int64: store.Micros(h.clock), Valid: true},
				ExpiresAt: sql.NullInt64{Int64: store.Micros(h.clock.Add(time.Hour)), Valid: true}, Reading: store.NullString(ptr(string(rjs)))})
		})
	}
	both := []view.ImportMachine{{ID: h.ids[0], Addr: "10.5.0.2", Role: "controlplane", Text: text, Read: read('a')}, {ID: h.ids[1], Addr: "10.5.0.3", Role: "worker", Text: text, Read: read('b')}}
	// ci-1 is read by the agent through the link's hook, which keeps each
	// machine's digest with its address.
	link := &ImportLink{}
	h.write(func(q store.Queries) error {
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReading), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), SentEpoch: epoch})
	})
	h.write(func(q store.Queries) error {
		// The two steps of the link's call, the judging one here in the same transaction.
		keep, err := link.Result(h.ctx, q, "cl-1", epoch, "ci-1", []*linkv1alpha1.ConfigImportMachine{
			{Machine: "10.5.0.2", Role: "controlplane", Text: text, Read: read('a')},
			{Machine: "10.5.0.3", Role: "worker", Text: text, Read: read('b')},
		}, false, h.clock)
		if err != nil {
			return err
		}
		known, _, err := keep(h.ctx, q)
		if err == nil && !known {
			t.Fatal("the read was not taken")
		}
		return err
	})
	hello := func(applyReads bool) {
		t.Helper()
		h.write(func(q store.Queries) error {
			_, err := link.Hello(h.ctx, q, "cl-1", epoch, true, store.ConfigImportAllowed, true, false, applyReads)
			return err
		})
	}
	imported("ci-2", both[0], view.ImportMachine{ID: h.ids[1], Addr: "10.5.0.3", Role: "worker", Text: text})
	var previewed *[]server.ApplyPreviewed
	create := func(importID string, ack []server.ApplyWarning) server.CreateApplyRequestResponseObject {
		t.Helper()
		body := &server.ApplyRequestCreate{IntentVersion: 1, Previewed: previewed}
		if importID != "" {
			body.ConfigImportId = &importID
		}
		if ack != nil {
			body.AcknowledgedWarnings = &ack
		}
		key := "k-" + time.Now().Format("150405.000000000")
		resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
			Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	conflict := func(resp server.CreateApplyRequestResponseObject, want server.ApplyConflict, says string) server.CreateApplyRequest409ApplicationProblemPlusJSONResponse {
		t.Helper()
		p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != want || (says != "" && (p.Detail == nil || !strings.Contains(*p.Detail, says))) {
			t.Fatalf("want 409 %s saying %q, got %#v", want, says, resp)
		}
		return p
	}
	need := conflict(create("ci-1", nil), server.ApplyConflictWarningsNotAcknowledged, "")
	ack := *need.Warnings
	// An agent that has not said it checks reads: refused.
	hello(false)
	conflict(create("ci-1", ack), server.ApplyConflictAgentCannotCheckReads, "checks a machine against its read")
	hello(true)
	conflict(create("ci-9", ack), server.ApplyConflictImportNotUsable, "no such config import")
	conflict(create("ci-2", ack), server.ApplyConflictImportNotUsable, "did not read every machine")
	// An import whose values were dropped.
	imported("ci-3", both...)
	h.write(func(q store.Queries) error {
		i, err := q.GetConfigImport(h.ctx, "cl-1", "ci-3")
		if err != nil {
			return err
		}
		i.ExpiresAt = sql.NullInt64{Int64: store.Micros(h.clock.Add(-time.Minute)), Valid: true}
		_, err = q.UpdateConfigImport(h.ctx, i)
		return err
	})
	conflict(create("ci-3", ack), server.ApplyConflictImportNotUsable, "not ready, or its values were dropped")

	// The previews the caller looked at: each must be what the machine is
	// compared on now.
	var set intentSet
	h.write(func(q store.Queries) (err error) { set, _, err = readIntentSet(h.ctx, q, "cl-1"); return err })
	asShown := previewDigest("ci-1", 1, set.digest, intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}}))
	unprocessable := func(resp server.CreateApplyRequestResponseObject, says string) {
		t.Helper()
		if p, ok := resp.(server.CreateApplyRequest422ApplicationProblemPlusJSONResponse); !ok || p.Detail == nil || !strings.Contains(*p.Detail, says) {
			t.Errorf("want 422 saying %q, got %#v", says, resp)
		}
	}
	previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: asShown}}
	unprocessable(create("", ack), "give configImportId with it")
	previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: asShown}, {MachineId: h.ids[0], PreviewDigest: asShown}}
	unprocessable(create("ci-1", ack), "twice")
	previewed = &[]server.ApplyPreviewed{{MachineId: "ma-none", PreviewDigest: asShown}}
	conflict(create("ci-1", ack), server.ApplyConflictPreviewChanged, "not a machine of the request")
	// A preview given on other differences (a label moved, a layer
	// reaching it then): refused.
	other := previewDigest("ci-1", 1, set.digest, intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State), Layer: "ly-a"}}))
	previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: asShown}, {MachineId: h.ids[1], PreviewDigest: other}}
	conflict(create("ci-1", ack), server.ApplyConflictPreviewChanged, "machine "+h.ids[1]+" is now compared otherwise")
	// Of another import, or another version.
	previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: previewDigest("ci-2", 1, set.digest, intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}}))}}
	conflict(create("ci-1", ack), server.ApplyConflictPreviewChanged, "compared otherwise")
	shownNow := intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}})
	for name, d := range map[string]string{
		"another version":         previewDigest("ci-1", 2, set.digest, shownNow),
		"another intent's digest": previewDigest("ci-1", 1, "sha256:0", shownNow),
	} {
		previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: d}}
		if p, ok := create("ci-1", ack).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictPreviewChanged {
			t.Errorf("a preview of %s was taken", name)
		}
	}
	previewed = &[]server.ApplyPreviewed{{MachineId: h.ids[0], PreviewDigest: asShown}, {MachineId: h.ids[1], PreviewDigest: asShown}}
	r := h.made(create("ci-1", ack))
	if r.ConfigImportId == nil || *r.ConfigImportId != "ci-1" {
		t.Errorf("the request's import: %v", r.ConfigImportId)
	}
	offerAt := func(epoch int64) (*linkv1alpha1.ApplyOffer, string) {
		t.Helper()
		var (
			o   *linkv1alpha1.ApplyOffer
			why string
		)
		h.write(func(q store.Queries) (err error) {
			c, err := q.GetCluster(h.ctx, "cl-1")
			if err != nil {
				return err
			}
			row, err := q.GetApplyRequest(h.ctx, r.Id)
			if err != nil {
				return err
			}
			o, why, err = h.link.offerOf(h.ctx, q, c, row, epoch)
			return err
		})
		return o, why
	}
	o, why := offerAt(epoch)
	if o == nil {
		t.Fatalf("not offered: %q", why)
	}
	got := map[string]string{}
	for _, x := range o.GetShown() {
		got[x.GetMachine()] = x.GetRead()
	}
	if got["10.5.0.2"] != read('a') || got["10.5.0.3"] != read('b') {
		t.Errorf("the reads the offer carries: %v", got)
	}
	// A later session that has not said it checks reads is given nothing.
	later := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", later); return err })
	if o, why := offerAt(later); o != nil || why != string(server.ApplyReasonAgentCannotCheckReads) {
		t.Errorf("offered to a session that does not check reads: %v %q", o, why)
	}
	// A stored binding that lacks a machine of the request is offered to
	// no one.
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentApplyReads(h.ctx, "cl-1", later); return err })
	h.write(func(q store.Queries) error {
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		row, err := q.GetApplyRequest(h.ctx, r.Id)
		if err != nil {
			return err
		}
		row.BoundReads = store.NullString(ptr(`{"10.5.0.2":"` + read('a') + `"}`))
		if o, _, err := h.link.offerOf(h.ctx, q, c, row, later); err == nil || o != nil {
			t.Errorf("a binding without every machine: %v %v", o, err)
		}
		return nil
	}) // Offered to a session that does not check reads, the request ends
	// with that reason, which the store takes.
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentApplyReads(h.ctx, "cl-1", 0); return err })
	h.write(func(q store.Queries) error {
		o, _, err := h.link.Offer(h.ctx, q, "cl-1", later, h.clock)
		if o != nil {
			t.Errorf("offered to a session that does not check reads: %v", o)
		}
		return err
	})
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, r.Id)
		if err == nil && (row.State != string(server.ApplyFailed) || row.Reason.String != string(server.ApplyReasonAgentCannotCheckReads)) {
			t.Errorf("the request after the offer: %s %v", row.State, row.Reason)
		}
		return err
	})
}
