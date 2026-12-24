package link

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

const settingsText = "machine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"

// An intent reaches the agent with its form and its contract; its report
// names only what does not match and is kept as it was named; an extra
// path is named only while the cluster allows config imports, and
// counted where it does not; a report that names every path, as an agent of
// an earlier release sent, is refused.
func TestASettingsIntentAndItsReport(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", settingsText, 2)
	mid := s.machine("cl-1", "10.0.0.1")

	hello := func(setting linkv1alpha1.ConfigImportSetting) uint64 {
		t.Helper()
		req := helloOf("s1")
		req.IntentLayers, req.IntentSettings, req.ConfigImport = true, true, setting
		hr, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || hr.GetSession() == nil {
			t.Fatalf("no session: %v %q", hr, reason)
		}
		return hr.GetSession().GetEpoch()
	}

	e := hello(linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_ALLOWED)
	resp, _, err := s.readIntent(a.id, e, "s1")
	if in := resp.GetIntent(); err != nil || in.GetForm() != "settings" || in.GetContract() != "1.14" || in.GetPatches() != settingsText {
		t.Fatalf("the intent: %v, %v", resp, err)
	}

	report := func(paths ...*linkv1alpha1.IntentPathResult) *linkv1alpha1.IntentReportRequest {
		return &linkv1alpha1.IntentReportRequest{Epoch: e, Stream: "s1", Machine: "10.0.0.1", IntentVersion: 2,
			IntentDigest: intent.Digest(settingsText), TalosVersion: "v1.14.5", Whole: true, Paths: paths}
	}
	differs := &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.b", State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS}
	extra := &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeLabels.x", State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA}
	if r, reason, err := s.report(a.id, report(differs, extra)); err != nil || r.GetTaken() == nil {
		t.Fatalf("a report: %v %q %v", r, reason, err)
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
	want := fmt.Sprint([]string{"differs machine.sysctls.b", "extra machine.nodeLabels.x"})
	if fmt.Sprint(got) != want {
		t.Fatalf("kept %v, want %v", got, want)
	}
	// Nothing named: the machine matches.
	if r, reason, err := s.report(a.id, report()); err != nil || r.GetTaken() == nil {
		t.Fatalf("a report that names nothing: %v %q %v", r, reason, err)
	}

	// A report that names every path is refused, and so is one naming an
	// extra path where imports are forbidden.
	everyPath := report(differs)
	everyPath.Whole = false
	if _, reason, _ := s.report(a.id, everyPath); reason == "" {
		t.Error("a report that names every path was taken")
	}
	e = hello(linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_FORBIDDEN)
	if _, reason, _ := s.report(a.id, report(extra)); reason == "" {
		t.Error("an extra path was taken where imports are forbidden")
	}
	counted := report()
	counted.Unnamed = 3
	if r, reason, err := s.report(a.id, counted); err != nil || r.GetTaken() == nil {
		t.Fatalf("extra paths counted, not named: %v %q %v", r, reason, err)
	}
	if kept, _ := s.keptReport(mid); kept.UnnamedExtra != 3 {
		t.Errorf("the count kept: %d, want 3", kept.UnnamedExtra)
	}
}

// An intent of members alone, without a text or a layer, is an intent: its
// agent is given it, for the machines it names.
func TestAnIntentOfMembersAloneIsGiven(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	set := &linkv1alpha1.ClusterIntent{Version: 1, Digest: intent.Digest(""), Form: "settings", Contract: "1.14",
		Members: []*linkv1alpha1.IntentMember{{}}}
	s.server.intentSet = func(context.Context, store.Queries, string) (*linkv1alpha1.ClusterIntent, bool, error) {
		return set, true, nil
	}
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || len(resp.GetIntent().GetMembers()) != 1 {
		t.Errorf("an intent of members alone: %v, %v", resp, err)
	}
	set.Members = nil
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("an intent of nothing: %v, %v; want none", resp, err)
	}
}
