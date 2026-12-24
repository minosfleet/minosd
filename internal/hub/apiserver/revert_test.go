package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// The version reverted: the label of version 1 changed, a label added
// that no machine had, and one added that a machine had already.
const revertedText = "machine:\n  nodeLabels:\n    example.com/apply: \"2\"\n    example.com/added: \"x\"\n    example.com/had: \"y\"\n"

// revertHub is a chosen hub whose intent went from version 1 to 2, both
// applied, and the request of version 2.
func revertHub(t *testing.T) (*chosenHub, string) {
	t.Helper()
	return revertHubOf(t, confirmedSteps())
}

// confirmedSteps end a request with both machines confirmed.
func confirmedSteps() []*linkv1alpha1.MachineStep {
	return []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "confirmed"}, {Machine: "10.5.0.3", State: "confirmed"}}
}

// revertHubOf: first, when not nil, is how the apply of version 1 ended,
// before version 2 is saved and applied.
func revertHubOf(t *testing.T, first []*linkv1alpha1.MachineStep) (*chosenHub, string) {
	t.Helper()
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	// The hub's counter of versions starts where the intent written
	// above is.
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	if first != nil {
		h.endWith(h.made(h.createVersion(1)).Id, first)
	}
	h.clock = h.clock.Add(time.Minute)
	resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: `"e"`}, Body: &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(revertedText)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("version 2 was not saved: %#v", resp)
	}
	h.compared(2, h.ids...)
	ar := h.made(h.createVersion(2))
	h.endConfirmed(ar.Id)
	return h, ar.Id
}

// endConfirmed offers the request to the agent and ends it with every
// machine confirmed.
func (h *chosenHub) endConfirmed(id string) { h.t.Helper(); h.endWith(id, confirmedSteps()) }

// endWith ends a request with the machines' steps the agent reports.
func (h *chosenHub) endWith(id string, steps []*linkv1alpha1.MachineStep) {
	h.t.Helper()
	h.offer()
	if err := h.progress(&linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: id, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED,
		Machines: steps}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *chosenHub) etag() string {
	h.t.Helper()
	var e string
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		row, err := q.GetClusterIntent(h.ctx, "cl-1")
		e = row.Etag
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return quoteETag(e)
}

func (h *chosenHub) revert(id string, dryRun bool) server.RevertClusterIntentResponseObject {
	h.t.Helper()
	body := &server.IntentRevertRequest{ApplyRequestId: id, DryRun: &dryRun}
	resp, err := h.s.RevertClusterIntent(h.ctx, server.RevertClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.RevertClusterIntentParams{IfMatch: h.etag()}, Body: body})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func actions(r server.IntentRevert) map[string]server.IntentRevertAction {
	out := map[string]server.IntentRevertAction{}
	for _, p := range r.Paths {
		out[p.Path] = p.Action
	}
	return out
}

// A text written by hand carries a removal only of a node label or taint:
// any other strategic-merge directive is refused on every save, also after
// a revert made one.
func TestAHandWrittenDeleteIsStillRefused(t *testing.T) {
	h, id := revertHub(t)
	made, ok := h.revert(id, false).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the revert was not made: %#v", made)
	}
	resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()},
		Body:   &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr("machine:\n  sysctls:\n    vm.example:\n      $patch: delete\n")}})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := resp.(server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || p.Refused == nil || (*p.Refused)[0].Reason != server.InvalidValue {
		t.Errorf("a hand-written $patch: delete of a sysctl: %#v", resp)
	}
	// The one form taken: a node label's key removed, kept in the text.
	text := "machine:\n  nodeLabels:\n    example.com/added:\n      $patch: delete\n"
	resp, err = h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()},
		Body:   &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(text)}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, isOK := resp.(server.ReplaceClusterIntent200JSONResponse); !isOK || ok.Body.Patches == nil || *ok.Body.Patches != text {
		t.Errorf("a node label's removal: %#v", resp)
	}
}

func (h *chosenHub) createVersion(v int64) server.CreateApplyRequestResponseObject {
	h.t.Helper()
	key := "k-" + h.clock.String() + string(rune('a'+v))
	h.clock = h.clock.Add(1)
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: v},
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func equalActions(a, b map[string]server.IntentRevertAction) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Only the latest change is reverted, and only one that changed a machine:
// a request that ended with no machine confirmed, and one whose version is
// no longer the current, are refused with their reasons.
func TestOnlyTheLatestConfirmedApplyIsReverted(t *testing.T) {
	h, id := revertHub(t)
	refusal := func(resp server.RevertClusterIntentResponseObject) server.IntentRevertRefusal {
		t.Helper()
		p, ok := resp.(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
		if !ok || p.RevertRefusal == nil {
			t.Fatalf("want 409, got %#v", resp)
		}
		return *p.RevertRefusal
	}
	// A second request of the same version, canceled before the agent
	// took it: no machine confirmed.
	canceled := h.createVersion(2)
	c := h.made(canceled)
	if _, err := h.s.CancelApplyRequest(h.ctx, server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: c.Id}); err != nil {
		t.Fatal(err)
	}
	if r := refusal(h.revert(c.Id, true)); r != server.IntentRevertRefusedNotConfirmed {
		t.Errorf("a request with no machine confirmed: %s", r)
	}
	if _, ok := h.revert(id, false).(server.RevertClusterIntent200JSONResponse); !ok {
		t.Fatal("the revert was not made")
	}
	if r := refusal(h.revert(id, true)); r != server.IntentRevertRefusedNotLatest {
		t.Errorf("a request whose version is no longer current: %s", r)
	}
}

// The same report again moves the kept time at most once a minute: the
// receipts within a minute of the kept time write nothing.
func TestTheSameReportAgainWritesAtMostOncePerMinute(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	settled := h.clock
	again := func(at ...time.Time) {
		t.Helper()
		for _, when := range at {
			for _, id := range h.ids {
				h.write(func(q store.Queries) error {
					set, _, err := readIntentSet(h.ctx, q, "cl-1")
					if err != nil {
						return err
					}
					_, _, err = writeReport(h.ctx, q, reportIn{clusterID: "cl-1", machineID: id, version: set.Version, digest: set.digest, talos: "v1.14.5", whole: true}, "[]", when)
					return err
				})
			}
		}
	}
	again(settled, settled.Add(10*time.Second), settled.Add(59*time.Second))
	h.checkReportedAt(settled)
	again(settled.Add(61 * time.Second))
	h.checkReportedAt(settled.Add(61 * time.Second))
	again(settled.Add(90*time.Second), settled.Add(2*time.Minute))
	h.checkReportedAt(settled.Add(61 * time.Second))
	// A kept time later than now (the clock ran ahead, then went back) is
	// written back to now at once.
	again(settled.Add(-5 * time.Minute))
	h.checkReportedAt(settled.Add(-5 * time.Minute))
}

func (h *chosenHub) checkReportedAt(want time.Time) {
	h.t.Helper()
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		for _, id := range h.ids {
			r, err := q.GetIntentReport(h.ctx, id)
			if err != nil {
				return err
			}
			if got := store.Time(r.ReportedAt); !got.Equal(want) {
				h.t.Errorf("machine %s: kept time %v, want %v", id, got, want)
			}
		}
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
}

// A revert goes back to the version the machines held, the one an earlier
// request applied; when none did, it would change no machine back and is
// refused, whatever versions were saved before.
func TestARevertGoesBackToTheVersionApplied(t *testing.T) {
	h, id := revertHubOf(t, nil)
	p, ok := h.revert(id, true).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
	if !ok || p.RevertRefusal == nil || *p.RevertRefusal != server.IntentRevertRefusedNoEarlierVersion {
		t.Fatalf("the first apply's revert: %#v, want 409 noEarlierVersion", h.revert(id, true))
	}

	h, id = revertHub(t)
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok || dry.Body.EarlierVersion != 1 {
		t.Fatalf("a revert after version 1 was applied: %#v, want from version 1", h.revert(id, true))
	}

	// Version 1 found every machine already meeting it, as the apply of
	// an imported configuration does: the agent ends each refused with
	// noChange, and the machines hold version 1 all the same.
	h, id = revertHubOf(t, []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "refused", Reason: "noChange"}, {Machine: "10.5.0.3", State: "refused", Reason: "noChange"}})
	dry, ok = h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok || dry.Body.EarlierVersion != 1 {
		t.Fatalf("a revert after version 1 met every machine: %#v, want from version 1", h.revert(id, true))
	}

	// Not when one machine was refused for another reason: the request
	// failed and that machine does not hold version 1.
	h, id = revertHubOf(t, []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "refused", Reason: "noChange"}, {Machine: "10.5.0.3", State: "rolledBack"}})
	p, ok = h.revert(id, true).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
	if !ok || p.RevertRefusal == nil || *p.RevertRefusal != server.IntentRevertRefusedNoEarlierVersion {
		t.Fatalf("a revert after a failed apply of version 1 that changed nothing: %#v, want 409 noEarlierVersion", h.revert(id, true))
	}
}

func TestAppliedBeforeIsTheLatestEarlierApplyOfAnotherVersion(t *testing.T) {
	done := func(id string, v, at int64, state string) store.ApplyRequest {
		return store.ApplyRequest{ID: id, IntentVersion: v, CreatedAt: at, State: string(server.ApplyDone), Machines: `[{"machine":"m","state":"` + state + `"}]`}
	}
	ar := done("ar", 5, 50, "confirmed")
	for _, tc := range []struct {
		name string
		reqs []store.ApplyRequest
		want int64
	}{
		{"none", []store.ApplyRequest{ar}, 0},
		{"one before", []store.ApplyRequest{done("a", 2, 10, "confirmed"), ar}, 2},
		{"the latest of two", []store.ApplyRequest{done("a", 2, 10, "confirmed"), done("b", 3, 20, "confirmed"), ar}, 3},
		{"not one that changed nothing", []store.ApplyRequest{done("a", 2, 10, "confirmed"), done("b", 3, 20, "rolledBack"), ar}, 2},
		{"one whose machines already met it", []store.ApplyRequest{done("a", 2, 10, "confirmed"), {ID: "b", IntentVersion: 3, CreatedAt: 20, State: string(server.ApplyDone), Machines: `[{"machine":"m","state":"refused","reason":"noChange"}]`}, ar}, 3},
		{"not one refused for another reason", []store.ApplyRequest{done("a", 2, 10, "confirmed"), {ID: "b", IntentVersion: 3, CreatedAt: 20, State: string(server.ApplyDone), Machines: `[{"machine":"m","state":"refused","reason":"notJudged"}]`}, ar}, 2},
		{"not one that met some machines and failed", []store.ApplyRequest{done("a", 2, 10, "confirmed"), {ID: "b", IntentVersion: 3, CreatedAt: 20, State: string(server.ApplyFailed), Machines: `[{"machine":"m","state":"refused","reason":"noChange"},{"machine":"n","state":"rolledBack"}]`}, ar}, 2},
		{"not one of the same version", []store.ApplyRequest{done("a", 2, 10, "confirmed"), done("b", 5, 20, "confirmed"), ar}, 2},
		{"not one made after", []store.ApplyRequest{done("a", 2, 10, "confirmed"), done("b", 3, 60, "confirmed"), ar}, 2},
		{"not one still open", []store.ApplyRequest{done("a", 2, 10, "confirmed"), {ID: "b", IntentVersion: 3, CreatedAt: 20, State: string(server.ApplyRunning), Machines: `[{"machine":"m","state":"confirmed"}]`}, ar}, 2},
		{"not one with no machines", []store.ApplyRequest{done("a", 2, 10, "confirmed"), {ID: "b", IntentVersion: 3, CreatedAt: 20, State: string(server.ApplyFailed)}, ar}, 2},
	} {
		v, found, err := appliedBefore(tc.reqs, ar)
		if err != nil || v != tc.want || found != (tc.want != 0) {
			t.Errorf("%s: %d %v %v, want %d", tc.name, v, found, err, tc.want)
		}
	}
}
