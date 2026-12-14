package link

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

const wholeText = "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"

// An intent of the whole form reaches only an agent whose Hello in this
// session said it compares that form, and carries its form; its report
// names only what does not match and is kept whole, matches included; an
// extra path is named only while the cluster allows config imports; a
// report of the other form is refused.
func TestAWholeIntentAndItsReport(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(0)
	s.server.intentSet = apiserver.LinkIntent
	s.server.configImport = &apiserver.ImportLink{}
	a, _ := s.joined("cl-1", "s1")
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-cl-1", Patches: wholeText,
			Version: 2, Digest: intent.Digest(wholeText), SavedByKind: "anonymous", Etag: "e", Form: "whole"})
	})
	mid := s.machine("cl-1", "10.0.0.1")

	hello := func(whole bool, setting linkv1alpha1.ConfigImportSetting) uint64 {
		t.Helper()
		req := helloOf("s1")
		req.IntentLayers, req.IntentWhole, req.ConfigImport = true, whole, setting
		hr, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || hr.GetSession() == nil {
			t.Fatalf("no session: %v %q", hr, reason)
		}
		return hr.GetSession().GetEpoch()
	}

	e := hello(false, linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_ALLOWED)
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Fatalf("a whole intent to an agent that does not compare it: %v, %v; want none", resp, err)
	}
	e = hello(true, linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_ALLOWED)
	resp, _, err := s.readIntent(a.id, e, "s1")
	if err != nil || resp.GetIntent().GetForm() != "whole" || resp.GetIntent().GetPatches() != wholeText {
		t.Fatalf("a whole intent to an agent that compares it: %v, %v", resp, err)
	}

	whole := func(paths ...*linkv1alpha1.IntentPathResult) *linkv1alpha1.IntentReportRequest {
		return &linkv1alpha1.IntentReportRequest{Epoch: e, Stream: "s1", Machine: "10.0.0.1", IntentVersion: 2,
			IntentDigest: intent.Digest(wholeText), TalosVersion: "v1.14.5", Whole: true, Paths: paths}
	}
	differs := &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.b", State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS}
	extra := &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeLabels.x", State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA}
	if r, reason, err := s.report(a.id, whole(differs, extra)); err != nil || r.GetTaken() == nil {
		t.Fatalf("a whole report: %v %q %v", r, reason, err)
	}
	kept, found := s.keptReport(mid)
	if !found {
		t.Fatal("no report kept")
	}
	var paths []server.IntentPathResult
	if err := json.Unmarshal([]byte(kept.Paths), &paths); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range paths {
		got = append(got, fmt.Sprintf("%s %s", p.State, p.Path))
	}
	want := fmt.Sprint([]string{"matches machine.token", "matches machine.sysctls.a", "differs machine.sysctls.b", "extra machine.nodeLabels.x"})
	if fmt.Sprint(got) != want {
		t.Fatalf("kept %v, want %v", got, want)
	}
	// Nothing named: the machine matches.
	if r, reason, err := s.report(a.id, whole()); err != nil || r.GetTaken() == nil {
		t.Fatalf("a whole report that names nothing: %v %q %v", r, reason, err)
	}

	// A report of the patches form against a whole intent is refused, and
	// so is a whole report naming an extra path where imports are
	// forbidden.
	patches := whole(differs)
	patches.Whole = false
	if _, reason, _ := s.report(a.id, patches); reason == "" {
		t.Error("a patches report of a whole intent was taken")
	}
	e = hello(true, linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_FORBIDDEN)
	if _, reason, _ := s.report(a.id, whole(extra)); reason == "" {
		t.Error("an extra path was taken where imports are forbidden")
	}
	counted := whole()
	counted.Unnamed = 3
	if r, reason, err := s.report(a.id, counted); err != nil || r.GetTaken() == nil {
		t.Fatalf("extra paths counted, not named: %v %q %v", r, reason, err)
	}
	if kept, _ := s.keptReport(mid); kept.UnnamedExtra != 3 {
		t.Errorf("the count kept: %d, want 3", kept.UnnamedExtra)
	}
	// An extra state in a report of the patches form is refused by its form.
	odd := reportOf(e, "s1", "10.0.0.1", 2, intent.Digest(wholeText), linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA)
	if _, reason, _ := s.report(a.id, odd); reason == "" {
		t.Error("an extra state outside the whole form was taken")
	}
}
