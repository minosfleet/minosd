package apiserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// The version reverted: the label of version 1 changed, a label added
// that no machine had, and one added that a machine had already.
const revertedText = "machine:\n  nodeLabels:\n    example.com/apply: \"2\"\n    example.com/added: \"x\"\n    example.com/had: \"y\"\n"

// revertHub is a chosen hub whose intent went from version 1 to 2, with
// reports against version 2 in which the machines lack example.com/added
// and the second machine has example.com/had, and an ended apply of
// version 2.
func revertHub(t *testing.T) (*chosenHub, string) { return revertHubAged(t, 0) }

// revertHubAged is revertHub with the reports made age before the request.
func revertHubAged(t *testing.T, age time.Duration) (*chosenHub, string) {
	t.Helper()
	return revertHubFed(t, age, nil)
}

// revertHubFed is revertHubAged with then called after the reports are
// kept and before the request is made, with each machine's kept paths.
func revertHubFed(t *testing.T, age time.Duration, then func(h *chosenHub, paths map[string]string)) (*chosenHub, string) {
	t.Helper()
	return revertHubOf(t, age, then, confirmedSteps())
}

// revertHubOf is revertHubFed; firstApplied says whether version 1 was
// applied (a machine confirmed) before version 2 was saved.
// confirmedSteps end a request with both machines confirmed.
func confirmedSteps() []*linkv1alpha1.MachineStep {
	return []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "confirmed"}, {Machine: "10.5.0.3", State: "confirmed"}}
}

// revertHubOf: first, when not nil, is how the apply of version 1 ended,
// before version 2 is saved and applied.
func revertHubOf(t *testing.T, age time.Duration, then func(h *chosenHub, paths map[string]string), first []*linkv1alpha1.MachineStep) (*chosenHub, string) {
	t.Helper()
	kept := map[string]string{}
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	// The hub's counter of versions starts where the intent written
	// above is.
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	if first != nil {
		// What the machines held before the reverted apply: a revert
		// goes back to it.
		key := "k-first"
		made, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1},
			Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		h.endWith(h.made(made).Id, first)
	}
	resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: `"e"`}, Body: &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(revertedText)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("version 2 was not saved: %#v", resp)
	}
	paths, refused := core.Check(revertedText)
	if refused != nil {
		t.Fatal("the reverted text is refused")
	}
	h.write(func(q store.Queries) error {
		for i, id := range h.ids {
			var entries []server.IntentPathResult
			for _, p := range paths {
				state := server.IntentDiffers
				switch {
				case p.Path == `machine.nodeLabels."example.com/added"`:
					state = server.IntentAbsent
				case p.Path == `machine.nodeLabels."example.com/had"` && i == 0:
					state = server.IntentAbsent
				case p.Path == `machine.nodeLabels."example.com/had"`:
					state = server.IntentMatches
				}
				entries = append(entries, server.IntentPathResult{Document: p.Document, Path: p.Path, State: state})
			}
			js, err := json.Marshal(entries)
			if err != nil {
				return err
			}
			if err := q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: 2, IntentDigest: intent.Digest(revertedText),
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock.Add(-age)), Paths: string(js)}); err != nil {
				return err
			}
			kept[id] = string(js)
		}
		return nil
	})
	if then != nil {
		then(h, kept)
	}
	key := "k-revert"
	made, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 2},
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		t.Fatal(err)
	}
	ar := h.made(made)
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

func (h *chosenHub) revert(id string, dryRun bool, choices ...server.IntentRevertChoice) server.RevertClusterIntentResponseObject {
	h.t.Helper()
	body := &server.IntentRevertRequest{ApplyRequestId: id, DryRun: &dryRun}
	if choices != nil {
		body.Choices = &choices
	}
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

// A revert removes the field the reverted version added where no machine
// had it, restores the changed field to the earlier version's value, and
// asks for the field a machine had before: it makes nothing until the owner
// chose, and never guesses a value.
func TestARevertRemovesAddedRestoresChangedAndAsksTheRest(t *testing.T) {
	h, id := revertHub(t)
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the dry run: %#v", h.revert(id, true))
	}
	want := map[string]server.IntentRevertAction{
		`machine.nodeLabels."example.com/apply"`: server.IntentRevertRestores,
		`machine.nodeLabels."example.com/added"`: server.IntentRevertRemoves,
		`machine.nodeLabels."example.com/had"`:   server.IntentRevertUnknown,
	}
	if got := actions(dry.Body); !equalActions(got, want) {
		t.Errorf("the dry run says %v, want %v", got, want)
	}
	if dry.Body.Intent != nil || dry.Body.EarlierVersion != 1 || dry.Body.RevertedVersion != 2 {
		t.Errorf("the dry run made something, or names other versions: %+v", dry.Body)
	}
	p, ok := h.revert(id, false).(server.RevertClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || p.RevertRefusal == nil || *p.RevertRefusal != server.IntentRevertRefusedChoiceMissing {
		t.Fatalf("a revert without the owner's choice: %#v", p)
	}
	made, ok := h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertLeave}).(server.RevertClusterIntent200JSONResponse)
	if !ok || made.Body.Intent == nil {
		t.Fatalf("the revert was not made: %#v", made)
	}
	in := made.Body.Intent
	if textOf(in.Patches) != "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n" {
		t.Errorf("the new text is not the earlier version's: %q", textOf(in.Patches))
	}
	if in.Removals == nil || len(*in.Removals) != 1 || (*in.Removals)[0].Path != `machine.nodeLabels."example.com/added"` {
		t.Errorf("the new version removes %v, want only the added label", in.Removals)
	}
	// The agent is given the removal only when it said it takes them.
	if set, _ := h.linkIntent(); set != nil {
		t.Errorf("an agent that does not take removals was given %v", set)
	}
	resp := h.createVersion(in.Version)
	if c, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.ApplyConflictAgentCannotRemove {
		t.Errorf("an apply of removals for an agent that does not take them: %#v", resp)
	}
	h.agentTakesRemovals()
	set, _ := h.linkIntent()
	if set == nil || len(set.GetRemovals()) != 1 || set.GetRemovals()[0].GetNames()[2] != "example.com/added" || set.GetDigest() == intent.Digest(set.GetPatches()) {
		t.Errorf("the agent is given %v", set)
	}
	if _, ok := h.createVersion(in.Version).(server.CreateApplyRequest201JSONResponse); !ok {
		t.Error("an apply of the revert was not made for an agent that takes removals")
	}
}

// A choice for a path the hub knows is refused, and a value the owner
// writes is held to every rule of a save.
func TestARevertChoiceIsHeldToTheRules(t *testing.T) {
	h, id := revertHub(t)
	resp := h.revert(id, true, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/added"`, Action: server.IntentRevertLeave})
	if p, ok := resp.(server.RevertClusterIntent422ApplicationProblemPlusJSONResponse); !ok || *p.RevertRefusal != server.IntentRevertRefusedChoiceNotAsked {
		t.Errorf("a choice for a path that is not unknown: %#v", resp)
	}
	// A YAML double-quoted scalar: the escapes are YAML's.
	key := `"-----BEGIN PRIVATE KEY-----\nMIIBVAIBADANBgkqhkiG9w0BAQEFAASCAT4wggE6AgEAAkEA\n-----END PRIVATE KEY-----\n"`
	resp = h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertValue, Value: ptr(key)})
	p, ok := resp.(server.RevertClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || *p.RevertRefusal != server.IntentRevertRefusedTextRefused || p.Refused == nil {
		t.Fatalf("a value with key material: %#v", resp)
	}
	if b, _ := json.Marshal(p); containsAny(string(b), "MIIBVAIBADAN", "PRIVATE KEY") {
		t.Error("the refusal repeats the value")
	}
	made, ok := h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertValue, Value: ptr("z")}).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("a revert with a value was not made")
	}
	if paths, refused := core.Check(textOf(made.Body.Intent.Patches)); refused != nil || len(paths) != 2 {
		t.Errorf("the text with the value: %v %v", paths, refused)
	}
}

// A text written by hand carries a removal only of a node label or taint:
// any other strategic-merge directive is refused on every save, also after
// a revert made one.
func TestAHandWrittenDeleteIsStillRefused(t *testing.T) {
	h, id := revertHub(t)
	made, ok := h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertLeave}).(server.RevertClusterIntent200JSONResponse)
	if !ok || made.Body.Intent.Removals == nil {
		t.Fatalf("the revert was not made: %#v", made)
	}
	resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()},
		Body:   &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr("machine:\n  sysctls:\n    vm.example:\n      $patch: delete\n")}})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := resp.(server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || p.Refused == nil || (*p.Refused)[0].Reason != server.PatchDirective {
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

// agentTakesRemovals is a Hello in which the agent says it takes layers
// and removals.
func (h *chosenHub) agentTakesRemovals() {
	h.t.Helper()
	e := h.agentSays(true)
	h.write(func(q store.Queries) error {
		_, err := h.link.Mode(h.ctx, q, "cl-1", true, true, e, e, 0, h.clock)
		return err
	})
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

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		for i := 0; i+len(x) <= len(s); i++ {
			if s[i:i+len(x)] == x {
				return true
			}
		}
	}
	return false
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
	if _, ok := h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertLeave}).(server.RevertClusterIntent200JSONResponse); !ok {
		t.Fatal("the revert was not made")
	}
	if r := refusal(h.revert(id, true)); r != server.IntentRevertRefusedNotLatest {
		t.Errorf("a request whose version is no longer current: %s", r)
	}
}

// A record of reports older than ten minutes before the request tells
// nothing: every added path is unknown.
func TestAnOldRecordMakesEveryAddedPathUnknown(t *testing.T) {
	h, id := revertHubAged(t, 11*time.Minute)
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("the dry run was refused")
	}
	if a := actions(dry.Body)[`machine.nodeLabels."example.com/added"`]; a != server.IntentRevertUnknown {
		t.Errorf("an added label on an old record: %s, want unknown", a)
	}
}

// sameReports has every machine's agent send its kept report again at
// each of the times, as the link takes it.
func (h *chosenHub) sameReports(paths map[string]string, at ...time.Time) {
	h.t.Helper()
	for _, when := range at {
		for _, id := range h.ids {
			h.write(func(q store.Queries) error {
				in := reportIn{clusterID: "cl-1", machineID: id, version: 2, digest: intent.Digest(revertedText), talos: "v1.14.5"}
				changed, batch, err := writeReport(h.ctx, q, in, paths[id], when)
				if changed || batch != nil {
					h.t.Errorf("the same report again at %v: changed %v, an event %v", when, changed, batch != nil)
				}
				return err
			})
		}
	}
}

// An agent that keeps sending the same comparison keeps the record
// current: a revert asked fifteen minutes after the reports settled still
// removes what no machine had (the record's age is its last receipt).
func TestTheSameReportAgainKeepsTheRecordCurrent(t *testing.T) {
	h, id := revertHubFed(t, 15*time.Minute, func(h *chosenHub, paths map[string]string) {
		var at []time.Time
		for m := 14; m >= 1; m-- {
			at = append(at, h.clock.Add(-time.Duration(m)*time.Minute))
		}
		h.sameReports(paths, at...)
	})
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("the dry run was refused")
	}
	if a := actions(dry.Body)[`machine.nodeLabels."example.com/added"`]; a != server.IntentRevertRemoves {
		t.Errorf("an added label, the agent reporting until a minute before: %s, want remove", a)
	}
}

// An agent that fell silent lets its record age: it reported the same
// comparison until eleven minutes before the request, then nothing.
func TestASilentAgentsRecordGoesOld(t *testing.T) {
	h, id := revertHubFed(t, 20*time.Minute, func(h *chosenHub, paths map[string]string) {
		var at []time.Time
		for m := 19; m >= 11; m-- {
			at = append(at, h.clock.Add(-time.Duration(m)*time.Minute))
		}
		h.sameReports(paths, at...)
	})
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("the dry run was refused")
	}
	if a := actions(dry.Body)[`machine.nodeLabels."example.com/added"`]; a != server.IntentRevertUnknown {
		t.Errorf("an added label, the agent silent for eleven minutes: %s, want unknown", a)
	}
}

// A record kept at a time later than the request (a hub clock that ran
// ahead) is no record: every added path is unknown.
func TestARecordFromTheFutureIsNoRecord(t *testing.T) {
	h, id := revertHubFed(t, 0, func(h *chosenHub, paths map[string]string) {
		h.sameReports(paths, h.clock.Add(5*time.Minute))
	})
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("the dry run was refused")
	}
	if a := actions(dry.Body)[`machine.nodeLabels."example.com/added"`]; a != server.IntentRevertUnknown {
		t.Errorf("an added label, the record kept five minutes ahead: %s, want unknown", a)
	}
}

// The same report again moves the kept time at most once a minute: the
// receipts within a minute of the kept time write nothing.
func TestTheSameReportAgainWritesAtMostOncePerMinute(t *testing.T) {
	var settled time.Time
	_, _ = revertHubFed(t, 0, func(h *chosenHub, paths map[string]string) {
		settled = h.clock
		h.sameReports(paths, settled.Add(10*time.Second), settled.Add(59*time.Second))
		h.checkReportedAt(settled)
		h.sameReports(paths, settled.Add(61*time.Second))
		h.checkReportedAt(settled.Add(61 * time.Second))
		h.sameReports(paths, settled.Add(90*time.Second), settled.Add(2*time.Minute))
		h.checkReportedAt(settled.Add(61 * time.Second))
		// A kept time later than now (the clock ran ahead, then went
		// back) is written back to now at once.
		h.sameReports(paths, settled.Add(-5*time.Minute))
		h.checkReportedAt(settled.Add(-5 * time.Minute))
	})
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

// A dry run makes every check the revert makes: a value with key material
// is refused there too, with its parts and never its value.
func TestADryRunChecksTheValues(t *testing.T) {
	h, id := revertHub(t)
	key := `"-----BEGIN PRIVATE KEY-----\nMIIBVAIBADANBgkqhkiG9w0BAQEFAASCAT4wggE6AgEAAkEA\n-----END PRIVATE KEY-----\n"`
	resp := h.revert(id, true, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertValue, Value: ptr(key)})
	p, ok := resp.(server.RevertClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || *p.RevertRefusal != server.IntentRevertRefusedTextRefused {
		t.Errorf("a dry run with key material: %#v", resp)
	}
}

// The offer of an apply of removals fails for an agent whose session no
// longer says it takes them.
func TestTheOfferOfRemovalsFailsForAnAgentThatDoesNotTakeThem(t *testing.T) {
	h, id := revertHub(t)
	made, ok := h.revert(id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertLeave}).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatal("the revert was not made")
	}
	h.agentTakesRemovals()
	r := h.made(h.createVersion(made.Body.Intent.Version))
	// A later Hello that says layers and not removals.
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) (err error) {
		_, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
		return err
	})
	if got := h.read(r.Id); got.State != server.ApplyFailed || got.Reason == nil || *got.Reason != server.ApplyReasonAgentCannotRemove {
		t.Errorf("the request after the offer: %s %v, want failed agentCannotRemove", got.State, got.Reason)
	}
}

// A path is removed only when no machine had it under any part: a text
// path that the workers had under a layer is unknown.
func TestARemovalDoesNotReachMachinesThatHadTheField(t *testing.T) {
	const x = "machine:\n  nodeLabels:\n    example.com/x: \"1\"\n"
	earlier := []core.RevertPart{{Patches: "machine:\n  nodeLabels:\n    example.com/keep: \"1\"\n"}}
	reverted := []core.RevertPart{
		{Patches: "machine:\n  nodeLabels:\n    example.com/keep: \"1\"\n    example.com/x: \"1\"\n"},
		{Layer: "lay-1", Target: `{"kind":"role","role":"worker"}`, Patches: x},
	}
	p := core.Path{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/x"`}
	before := &core.Before{Complete: true, Present: map[core.PartPath]bool{{Layer: "", Path: p}: false, {Layer: "lay-1", Path: p}: true}}
	plan, err := core.PlanRevert(earlier, reverted, before, map[core.PartPath]core.RevertChoice{
		{Layer: "", Path: p}: {Action: core.ChoiceLeave}, {Layer: "lay-1", Path: p}: {Action: core.ChoiceLeave},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range plan.Parts {
		if len(part.Removals) > 0 {
			t.Errorf("part %q removes %+v though the workers had the field before the apply", part.Layer, part.Removals)
		}
	}
}

// A layer's removals go when the layer is written.
func TestALayerWriteDropsItsRemovals(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	l := hubLayer(t, h.s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: "machine:\n  nodeLabels:\n    example.com/a: \"1\"\n"})
	h.write(func(q store.Queries) error {
		row, err := q.GetIntentLayer(h.ctx, "cl-1", l.Id)
		if err != nil {
			return err
		}
		row.Removals = `[{"names":["machine","nodeLabels","example.com/b"]}]`
		return q.PutIntentLayer(h.ctx, row)
	})
	resp, err := h.s.ReplaceIntentLayer(h.ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: l.Id,
		Params: server.ReplaceIntentLayerParams{IfMatch: "*"},
		Body:   &server.IntentLayerWrite{Target: hubTarget(t, "role", "controlplane"), Patches: "machine:\n  nodeLabels:\n    example.com/c: \"1\"\n"}})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.ReplaceIntentLayer200JSONResponse)
	if !isOK {
		t.Fatalf("replace: %T %+v", resp, resp)
	}
	if ok.Body.Removals != nil {
		t.Errorf("after a replace of target and text the layer still removes %+v", *ok.Body.Removals)
	}
}

// A revert goes back to the version the machines held, the one an earlier
// request applied; when none did, it would change no machine back and is
// refused, whatever versions were saved before.
func TestARevertGoesBackToTheVersionApplied(t *testing.T) {
	h, id := revertHubOf(t, 0, nil, nil)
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
	h, id = revertHubOf(t, 0, nil, []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "refused", Reason: "noChange"}, {Machine: "10.5.0.3", State: "refused", Reason: "noChange"}})
	dry, ok = h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok || dry.Body.EarlierVersion != 1 {
		t.Fatalf("a revert after version 1 met every machine: %#v, want from version 1", h.revert(id, true))
	}

	// Not when one machine was refused for another reason: the request
	// failed and that machine does not hold version 1.
	h, id = revertHubOf(t, 0, nil, []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", State: "refused", Reason: "noChange"}, {Machine: "10.5.0.3", State: "rolledBack"}})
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

// An intent of the whole form has no revert yet: the hub says so first,
// on a dry run too, not that a kept text is unreadable.
func TestARevertOfTheWholeFormSaysItIsNotBuilt(t *testing.T) {
	h, id := revertHub(t)
	h.write(func(q store.Queries) error {
		row, err := q.GetClusterIntent(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		row.Form = string(server.IntentFormWhole)
		return q.PutClusterIntent(h.ctx, row)
	})
	for _, dry := range []bool{true, false} {
		p, ok := h.revert(id, dry).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
		if !ok || p.Detail == nil || *p.Detail != wholeHeld {
			t.Fatalf("dry run %v: %#v, want 409 %q", dry, h.revert(id, dry), wholeHeld)
		}
	}
}

// A revert writes patches of every machine: it does not go back to a
// version saved in another form, which covered only the machines its import
// read, and says so on a dry run too.
func TestARevertDoesNotGoBackToAnotherForm(t *testing.T) {
	for form, contract := range map[server.IntentForm]string{server.IntentFormSettings: "1.14", server.IntentFormWhole: ""} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
		// The version numbers after the one the hub starts with.
		h.write(func(q store.Queries) error {
			for range 2 {
				if _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); err != nil {
					return err
				}
			}
			// Version 2: an import of the control plane alone, applied there.
			if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: settingsText, Version: 2, Digest: core.Digest(settingsText),
				Form: string(form), Contract: contract, SavedByKind: "anonymous", Etag: "e", MachineIds: store.NullString(ptr(`["` + h.ids[0] + `"]`))}); err != nil {
				return err
			}
			return q.InsertApplyRequest(h.ctx, store.ApplyRequest{ID: "ar-first", ClusterID: "cl-1", IntentVersion: 2, IntentDigest: core.Digest(settingsText), State: string(server.ApplyDone),
				RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), UpdatedAt: store.Micros(h.clock), Machines: `[{"machine":"10.5.0.2","state":"confirmed"}]`})
		})
		h.clock = h.clock.Add(time.Minute)
		// The owner goes back to patches: the intent deleted, version 3
		// saved and applied.
		if resp, err := h.s.DeleteClusterIntent(h.ctx, server.DeleteClusterIntentRequestObject{ClusterId: "cl-1"}); err != nil {
			t.Fatal(resp, err)
		}
		patches := "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n"
		made, err := h.s.CreateClusterIntent(h.ctx, server.CreateClusterIntentRequestObject{ClusterId: "cl-1", Body: &server.CreateClusterIntentJSONRequestBody{Patches: &patches}})
		if r, ok := made.(server.CreateClusterIntent201JSONResponse); err != nil || !ok || r.Body.Version != 3 {
			t.Fatalf("version 3: %v %#v", err, made)
		}
		ar := h.made(h.createVersion(3))
		h.endConfirmed(ar.Id)
		for _, dry := range []bool{true, false} {
			p, ok := h.revert(ar.Id, dry).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
			if !ok || p.Detail == nil || *p.Detail != earlierHeld {
				t.Errorf("%s, dry run %v: want 409 %q", form, dry, earlierHeld)
			}
		}
		if row := h.intentRow(); row.Version != 3 || row.Patches != patches {
			t.Errorf("%s: the intent after the refusals: version %d of form %q:\n%s", form, row.Version, row.Form, row.Patches)
		}
	}
}
