package apiserver

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

const settingsText = "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"

// putSettings stores version 1 of an intent of the settings form, covering
// every machine of the hub.
func (h *chosenHub) putSettings(text, contract string) string {
	h.t.Helper()
	digest := intent.Digest(text)
	h.write(func(q store.Queries) error {
		return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: digest,
			Form: string(server.IntentFormSettings), Contract: contract, SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers()})
	})
	return digest
}

// An intent of the settings form goes to an agent only in a session in
// which it said that it builds that form, with its contract and the form
// named; a later session that does not say it is given nothing.
func TestASettingsIntentGoesOnlyToAnAgentThatBuildsIt(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings(settingsText, "1.14")
	epoch := h.agentSays(true)
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("given to an agent that did not say it builds the form: %v", in)
	}
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	in, _ := h.linkIntent()
	if in == nil || in.GetForm() != "settings" || in.GetContract() != "1.14" || in.GetPatches() != settingsText {
		t.Fatalf("the settings intent as given: %v", in)
	}
	// An agent that said the whole form only is given nothing either.
	later := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", later); return err })
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("given to a later session that did not say it builds the form: %v", in)
	}
	// A text the agent's checks refuse is given to no agent.
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", later)
		return err
	})
	h.putSettings("machine:\n  token: abc\n", "1.14")
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("a text the settings' checks refuse was given: %v", in)
	}
	// Nor is a set whose layer's text those checks refuse.
	h.putSettings(settingsText, "1.14")
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  token: abc\n", SavedByKind: "anonymous", Etag: "e"})
	})
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("a layer the settings' checks refuse was given: %v", in)
	}
}

// An apply request on an intent of the settings form is refused while the
// agent has not said it builds that form, then judged by what the
// comparisons name, as one of the whole form, and offered bound to it.
func TestASettingsApplyIsGatedAndBound(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	digest := h.putSettings(settingsText, "1.14")
	create := func(ack []server.ApplyWarning) server.CreateApplyRequestResponseObject {
		t.Helper()
		body := &server.ApplyRequestCreate{IntentVersion: 1}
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
	conflict := func(resp server.CreateApplyRequestResponseObject, want server.ApplyConflict) server.CreateApplyRequest409ApplicationProblemPlusJSONResponse {
		t.Helper()
		p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != want {
			t.Fatalf("want 409 %s, got %#v", want, resp)
		}
		return p
	}
	report := func(machine string, paths ...server.IntentPathResult) {
		t.Helper()
		b, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(b)})
		})
	}
	epoch := h.agentSays(true)
	conflict(create(nil), server.ApplyConflictAgentCannotApplySettings)
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	conflict(create(nil), server.ApplyConflictIntentNotCompared)
	// A machine the agent said it cannot compare is named with the reason,
	// not to be waited for; what it said of another version is not told.
	for version, named := range map[int64]bool{1: true, 9: false} {
		h.write(func(q store.Queries) error {
			return q.PutIntentNotCompared(h.ctx, store.IntentNotCompared{MachineID: h.ids[1], ClusterID: "cl-1", IntentVersion: version, Reason: string(server.TooLarge), Since: store.Micros(h.clock)})
		})
		p := conflict(create(nil), server.ApplyConflictIntentNotCompared)
		if p.Detail == nil || strings.Contains(*p.Detail, "larger than the agent reads") != named || strings.Contains(*p.Detail, "wait for the agent's next comparison") == named {
			t.Errorf("not compared with version %d: %v", version, *p.Detail)
		}
	}
	// Only the machines the request chose are named.
	h.write(func(q store.Queries) error {
		return q.PutIntentNotCompared(h.ctx, store.IntentNotCompared{MachineID: h.ids[1], ClusterID: "cl-1", IntentVersion: 1, Reason: string(server.TooLarge), Since: store.Micros(h.clock)})
	})
	if p := conflict(h.create(h.ids[0]), server.ApplyConflictIntentNotCompared); p.Detail == nil || strings.Contains(*p.Detail, "larger than the agent reads") {
		t.Errorf("a request of the other machine alone is told of this one: %v", *p.Detail)
	}
	for why := range notComparedReasons {
		if w := notComparedReasons[why]; notComparedWords[w] == "" {
			t.Errorf("no words for %s", w)
		}
	}

	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.\"net.core.somaxconn\"", State: server.IntentDiffers}
	report(h.ids[0], sysctl)
	// Settings that cannot be given to a machine are no comparison to
	// judge an apply by.
	msg := intent.MsgSettingsKeptAbsent
	report(h.ids[1], server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls", State: server.IntentInvalid, Message: &msg})
	conflict(create(nil), server.ApplyConflictIntentNotCompared)
	report(h.ids[1])
	var acked []server.ApplyWarning
	resp := create(nil)
	if p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); ok {
		if p.Conflict != server.ApplyConflictWarningsNotAcknowledged || p.Warnings == nil {
			t.Fatalf("want the warnings to acknowledge, got %#v", p)
		}
		acked = *p.Warnings
		resp = create(acked)
	}
	first := h.made(resp)
	// Stored without what it was judged on (made before the hub kept it),
	// a request of the settings form is given to no agent.
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, first.Id)
		if err != nil {
			return err
		}
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		if o, why, err := h.link.offerOf(h.ctx, q, c, row, epoch); err != nil || o == nil {
			t.Errorf("the request as stored is not offered: %v %q %v", o, why, err)
		}
		row.Shown = sql.NullString{}
		o, why, err := h.link.offerOf(h.ctx, q, c, row, epoch)
		if err != nil {
			return err
		}
		if o != nil || why != string(server.ApplyReasonIntentRefused) {
			t.Errorf("a settings request without what it was judged on is offered: %v %q", o, why)
		}
		return nil
	})
	offerAt := func(epoch int64) *linkv1alpha1.ApplyOffer {
		t.Helper()
		var o *linkv1alpha1.ApplyOffer
		h.write(func(q store.Queries) (err error) {
			o, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
			return err
		})
		return o
	}
	// A later session that does not say it builds the form is offered
	// nothing, and the request ends refused.
	later := h.agentSays(true)
	if o := offerAt(later); o != nil {
		t.Fatalf("offered to a session that did not say it builds the form: %v", o)
	}
	if r := h.read(first.Id); r.State != server.ApplyFailed || r.Reason == nil || *r.Reason != server.ApplyReasonIntentRefused {
		t.Errorf("the request after the offer: %s %v, want failed %s", r.State, r.Reason, server.ApplyReasonIntentRefused)
	}
	// The session that says it is offered the next request.
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", later)
		return err
	})
	h.made(create(acked))
	o := offerAt(later)
	if o == nil || o.GetIntentDigest() != digest {
		t.Fatalf("not offered to the session that builds the form: %v", o)
	}
	want := map[string]string{
		"10.5.0.2": intent.ShownDigest([]intent.Shown{{Document: sysctl.Document, Path: sysctl.Path, State: string(sysctl.State)}}),
		"10.5.0.3": intent.ShownDigest(nil),
	}
	for _, x := range o.GetShown() {
		if want[x.GetMachine()] != x.GetDigest() {
			t.Errorf("machine %s bound to %s, want %s", x.GetMachine(), x.GetDigest(), want[x.GetMachine()])
		}
	}
	if len(o.GetShown()) != 2 {
		t.Errorf("bound machines: %v", o.GetShown())
	}
}

// A report of the settings form from the link is held to the settings: a
// path the settings set is named under the part that sets it, one they do
// not set is marked as Talos's default, and a report of the patches form
// against it is refused.
func TestASettingsReportIsHeldToTheSettings(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	digest := h.putSettings(settingsText, "1.14")
	reports := &IntentReports{Store: h.db}
	send := func(whole bool, paths ...*linkv1alpha1.IntentPathResult) error {
		t.Helper()
		req := &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: "10.5.0.2", IntentVersion: 1, IntentDigest: digest, TalosVersion: "v1.14.5",
			Whole: whole, Paths: paths}
		write, err := reports.Prepare(h.ctx, "cl-1", req, h.clock)
		if err != nil {
			return err
		}
		h.write(func(q store.Queries) error {
			_, _, err := write(h.ctx, q)
			return err
		})
		return nil
	}
	differs := linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS
	if err := send(false, &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.\"net.core.somaxconn\"", State: differs}); err == nil {
		t.Error("a report of the patches form was taken")
	}
	if err := send(true,
		&linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.\"net.core.somaxconn\"", State: differs},
		&linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.kubelet.extraArgs.max-pods", State: differs},
	); err != nil {
		t.Fatal(err)
	}
	var kept []server.IntentPathResult
	h.write(func(q store.Queries) error {
		r, err := q.GetIntentReport(h.ctx, h.ids[0])
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(r.Paths), &kept)
	})
	if len(kept) != 2 || kept[0].TalosDefault != nil || kept[1].TalosDefault == nil || !*kept[1].TalosDefault {
		t.Errorf("the kept report: %+v", kept)
	}
	// A path the settings set, named under a part that does not set it.
	if err := send(true, &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.\"net.core.somaxconn\"", State: differs, Layer: "ly-x"}); err == nil {
		t.Error("a path under a layer the set does not hold was taken")
	}
}

// putReadImport stores a ready config import of the read machines.
func (h *chosenHub) putReadImport(id string, ms []view.ImportMachine) {
	h.t.Helper()
	reading, err := json.Marshal(view.ImportReading{Machines: ms})
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: id, ClusterID: "cl-1", State: string(server.ConfigImportStateReady), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), ReadAt: sql.NullInt64{Int64: store.Micros(h.clock), Valid: true},
			ExpiresAt: sql.NullInt64{Int64: store.Micros(h.clock.Add(time.Hour)), Valid: true}, Reading: sql.NullString{String: string(reading), Valid: true}})
	})
}

// An import is proposed and saved in the settings form only when asked:
// the save writes that form with the read's contract, covering the
// machines the import read; a read without settings on every machine is not saved in it;
// the patches form is not proposed; the whole form stays the default.
func TestAnImportIsSavedInTheSettingsForm(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	read := "version: v1alpha1\nmachine:\n  type: !kept\n"
	h.putReadImport("ci-1", []view.ImportMachine{
		{ID: h.ids[0], Role: "controlplane", Text: read, Settings: settingsText, Contract: "1.14"},
		{ID: h.ids[1], Role: "worker", Text: read, Settings: settingsText, Contract: "1.14"},
	})
	h.putReadImport("ci-2", []view.ImportMachine{
		{ID: h.ids[0], Role: "controlplane", Text: read, Settings: settingsText, Contract: "1.14"},
		{ID: h.ids[1], Role: "worker", Text: read, SettingsReason: "secretInSettings"},
	})
	propose := func(id string, form *server.IntentForm) server.GetConfigImportProposalResponseObject {
		t.Helper()
		resp, err := h.s.GetConfigImportProposal(op, server.GetConfigImportProposalRequestObject{ClusterId: "cl-1", Id: id, Params: server.GetConfigImportProposalParams{Form: form}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	save := func(id string, form *server.IntentForm) server.SaveConfigImportResponseObject {
		t.Helper()
		key := "k-" + id + time.Now().Format("150405.000000000")
		var version *int64
		h.write(func(q store.Queries) error {
			if row, err := q.GetClusterIntent(h.ctx, "cl-1"); err == nil {
				version = &row.Version
			}
			return nil
		})
		resp, err := h.s.SaveConfigImport(op, server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: id, Body: &server.ConfigImportSave{Form: form, IntentVersion: version},
			Params: server.SaveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	settings, patches := server.IntentFormSettings, server.IntentFormPatches
	if p, ok := propose("ci-1", nil).(server.GetConfigImportProposal200JSONResponse); !ok || p.Form != server.IntentFormSettings || p.Settings == nil || p.Settings.State != server.ConfigImportSettingsReady {
		t.Errorf("the default proposal: %#v", p)
	}
	// Of a read without settings everywhere it is the whole form, and says why.
	if p, ok := propose("ci-2", nil).(server.GetConfigImportProposal200JSONResponse); !ok || p.Form != server.IntentFormWhole || len(p.Parts) == 0 || p.Settings == nil || p.Settings.State == server.ConfigImportSettingsReady {
		t.Errorf("the default proposal of a read without settings everywhere: %#v", p)
	}
	p, ok := propose("ci-1", &settings).(server.GetConfigImportProposal200JSONResponse)
	if !ok || p.Form != server.IntentFormSettings || p.Contract == nil || *p.Contract != "1.14" || len(p.Parts) != 1 {
		t.Fatalf("the settings proposal: %#v", p)
	}
	if c, ok := propose("ci-1", &patches).(server.GetConfigImportProposal409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.ConfigImportConflictNotThisForm {
		t.Errorf("a proposal in the patches form: %#v", c)
	}
	if c, ok := save("ci-2", &settings).(server.SaveConfigImport409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.ConfigImportConflictSettingsNotReady {
		t.Errorf("a save of a read without settings everywhere: %#v", c)
	}
	saved := save("ci-1", &settings)
	got, ok := saved.(server.SaveConfigImport201JSONResponse)
	if !ok || got.Body.Form != server.IntentFormSettings || got.Body.Contract == nil || *got.Body.Contract != "1.14" {
		t.Fatalf("the save in the settings form: %#v", saved)
	}
	h.write(func(q store.Queries) error {
		row, err := q.GetClusterIntent(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		if row.Form != "settings" || row.Contract != "1.14" || !slices.Equal(coveredMachines(row.MachineIds), slices.Sorted(slices.Values(h.ids))) || row.Patches != settingsText {
			t.Errorf("the stored intent: form %s contract %s covers %v text %q", row.Form, row.Contract, row.MachineIds, row.Patches)
		}
		return nil
	})
	// An edit of the text keeps the form, the contract and the machines
	// the import read: only an import replaces them.
	edited := "machine:\n  sysctls:\n    net.core.somaxconn: \"2048\"\n"
	replaced, err := h.s.ReplaceClusterIntent(op, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: `"` + got.Body.Etag + `"`}, Body: &server.ClusterIntentReplace{Patches: &edited}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := replaced.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("the edit: %#v", replaced)
	}
	h.write(func(q store.Queries) error {
		row, err := q.GetClusterIntent(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		if row.Form != "settings" || row.Contract != "1.14" || !slices.Equal(coveredMachines(row.MachineIds), slices.Sorted(slices.Values(h.ids))) || row.Patches != edited {
			t.Errorf("the edited intent: form %s contract %s covers %v text %q", row.Form, row.Contract, row.MachineIds, row.Patches)
		}
		return nil
	})
}

// The link's Hello records the session in which the agent said it builds
// the settings form, and a later Hello that does not say it takes that
// back: the settings intent then goes to the first session only.
func TestTheHelloRecordsTheSettingsForm(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings(settingsText, "1.14")
	link := &ImportLink{}
	hello := func(epoch int64, settings bool) int64 {
		t.Helper()
		var got int64
		h.write(func(q store.Queries) error {
			if _, err := link.Hello(h.ctx, q, "cl-1", epoch, true, store.ConfigImportAllowed, true, settings, false); err != nil {
				return err
			}
			c, err := q.GetCluster(h.ctx, "cl-1")
			got = c.AgentIntentSettingsEpoch
			return err
		})
		return got
	}
	epoch := h.agentSays(true)
	if got := hello(epoch, false); got != 0 {
		t.Fatalf("an agent that did not say it: settings epoch %d", got)
	}
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("given before the agent said it builds the form: %v", in)
	}
	if got := hello(epoch, true); got != epoch {
		t.Fatalf("an agent that said it: settings epoch %d, want %d", got, epoch)
	}
	if in, _ := h.linkIntent(); in == nil || in.GetForm() != "settings" {
		t.Fatalf("not given after the agent said it builds the form: %v", in)
	}
	later := h.agentSays(true)
	if got := hello(later, false); got != 0 {
		t.Fatalf("a later session that did not say it: settings epoch %d", got)
	}
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("given to a later session that did not say it: %v", in)
	}
}

// A save of an import in the settings form is held to the bound of the
// agent's read as one of the whole form: two machines whose own settings
// together pass it are refused with 409 tooLarge, and the intent stays.
func TestASettingsSaveIsHeldToTheIntentBound(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	read := "version: v1alpha1\nmachine:\n  type: !kept\n"
	own := func(key string, n int) string {
		return "machine:\n  sysctls:\n    " + key + ": \"" + strings.Repeat("x", n) + "\"\n"
	}
	save := func(id string, n int) server.SaveConfigImportResponseObject {
		t.Helper()
		h.putReadImport(id, []view.ImportMachine{
			{ID: h.ids[0], Role: "controlplane", Text: read, Settings: own("a", n), Contract: "1.14"},
			{ID: h.ids[1], Role: "worker", Text: read, Settings: own("b", n), Contract: "1.14"},
		})
		settings, key := server.IntentFormSettings, "k-"+id
		var version *int64
		h.write(func(q store.Queries) error {
			if row, err := q.GetClusterIntent(h.ctx, "cl-1"); err == nil {
				version = &row.Version
			}
			return nil
		})
		resp, err := h.s.SaveConfigImport(op, server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: id, Body: &server.ConfigImportSave{Form: &settings, IntentVersion: version},
			Params: server.SaveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp, ok := save("ci-small", 1<<10).(server.SaveConfigImport201JSONResponse); !ok || resp.Body.Form != server.IntentFormSettings {
		t.Fatalf("a save within the bound: %#v", resp)
	}
	before := hubIntentOf(t, h).Version
	p, ok := save("ci-large", 140<<10).(server.SaveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ConfigImportConflictTooLarge || p.Type == nil || *p.Type != intentTooLargeType {
		t.Fatalf("a save past the bound: %#v", p)
	}
	if v := hubIntentOf(t, h).Version; v != before {
		t.Errorf("a refused save left version %d, was %d", v, before)
	}
}
