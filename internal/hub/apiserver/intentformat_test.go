package apiserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// TestRewriteFactsOfAView: the holders of the control plane's role label are
// the machines whose KubeNodeConfig names it, by id, and only those; a
// settings problem leaves them unknown, a member problem says a machine
// may be missing.
func TestRewriteFactsOfAView(t *testing.T) {
	role := func(addr, kind string) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: addr, Kind: kind, Fields: []*linkv1alpha1.ObservedField{settingField(nodeRoleSetting, "label", clearValue(""))}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		role("10.0.0.1", "settings/KubeNodeConfig"),
		// The same path in another document holds no label of KubeNodeConfig.
		role("10.0.0.2", "settings/v1alpha1"),
		{Machine: "10.0.0.3", Kind: "settings/KubeNodeConfig", Fields: []*linkv1alpha1.ObservedField{settingField("labels{=team}", "label", clearValue("x"))}},
	}}
	f := RewriteFactsOf("c1", v)
	if !slices.Equal(f.RoleHolders, []string{MachineID("c1", "10.0.0.1")}) || !f.HoldersKnown || !f.MembersRead {
		t.Errorf("%+v", f)
	}
	withProblem := func(what string) View {
		w := v
		w.Problems = []*linkv1alpha1.Problem{{What: what, Code: "too-many"}}
		return w
	}
	if f := RewriteFactsOf("c1", withProblem("talos/member")); f.MembersRead {
		t.Errorf("a member list problem: %+v", f)
	}
	if f := RewriteFactsOf("c1", withProblem("settings")); f.HoldersKnown {
		t.Errorf("a settings problem: %+v", f)
	}
	if f := RewriteFactsOf("c1", View{Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "talos/version"}}}); f.HoldersKnown {
		t.Errorf("no settings at all: %+v", f)
	}
}

// TestTheSettingsReadShowsNoRewriteFacts: the facts are kept beside the
// settings and the API's read does not carry them.
func TestTheSettingsReadShowsNoRewriteFacts(t *testing.T) {
	s, _ := quietCluster(t, time.Minute, 2*time.Minute)
	ctx := context.Background()
	facts := RewriteFactsOf("cl-1", View{Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "settings/KubeNodeConfig",
		Fields: []*linkv1alpha1.ObservedField{settingField(nodeRoleSetting, "label", clearValue(""))}}}})
	set := server.ClusterSettings{Read: server.SettingsReadReported, Machines: 1}
	if err := s.Observe(ctx, "cl-1", Observation{Settings: &set, Rewrite: &facts, Health: server.ClusterHealth{Status: server.HealthStatusUnknown}}); err != nil {
		t.Fatal(err)
	}
	resp, err := s.GetClusterSettings(ctx, server.GetClusterSettingsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(resp)
	if strings.Contains(string(b), "rewrite") || strings.Contains(string(b), "roleHolders") {
		t.Errorf("the read carries the facts: %s", b)
	}
	var kept storedSettings
	err = s.store.Read(ctx, func(q store.Queries) error {
		doc, err := q.GetClusterSettings(ctx, "cl-1")
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(doc.Doc), &kept)
	})
	if err != nil || kept.Rewrite == nil || !slices.Equal(kept.Rewrite.RoleHolders, facts.RoleHolders) || kept.Machines != 1 {
		t.Errorf("kept %+v, %v", kept, err)
	}
}

// TestARewriteFollowsTheAgentsShownState: the hub decides on the state its
// API shows, which goes stale with time alone.
func TestARewriteFollowsTheAgentsShownState(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	reason := func() server.IntentFormatRefusalReason {
		t.Helper()
		resp, err := s.FormatIntentText(context.Background(), server.FormatIntentTextRequestObject{ClusterId: "cl-1",
			Body: &server.IntentFormatRequest{Action: server.IntentFormatRewrite, Patches: "machine:\n  nodeLabels:\n    a: b\n"}})
		if err != nil {
			t.Fatal(err)
		}
		ok, isOK := resp.(server.FormatIntentText200JSONResponse)
		if !isOK || len(ok.Refusals) != 1 {
			t.Fatalf("got %T %+v", resp, resp)
		}
		return ok.Refusals[0].Reason
	}
	// Connected, and no machines: the next reason in line.
	if got := reason(); got != server.IntentFormatNoMachines {
		t.Fatalf("connected: %s", got)
	}
	c.add(time.Minute)
	if got := reason(); got != server.IntentFormatAgentNotConnected {
		t.Fatalf("stale: %s", got)
	}
	c.add(time.Minute)
	if got := reason(); got != server.IntentFormatAgentNotConnected {
		t.Fatalf("disconnected: %s", got)
	}
}

// TestAPublishedViewCarriesTheRewriteFacts: the observation a view is
// published as carries the facts, and a holder's id is the id the hub gives
// that machine.
func TestAPublishedViewCarriesTheRewriteFacts(t *testing.T) {
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		{Machine: "10.0.0.1", Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: wireClear("v1.14.5")}}},
		{Machine: "10.0.0.1", Kind: "settings/KubeNodeConfig", Fields: []*linkv1alpha1.ObservedField{settingField(nodeRoleSetting, "label", clearValue(""))}},
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if o.Rewrite == nil || len(o.Machines) != 1 || !slices.Equal(o.Rewrite.RoleHolders, []string{MachineID("cl-1", o.Machines[0].UID)}) {
		t.Fatalf("facts %+v, machines %+v", o.Rewrite, o.Machines)
	}
}
