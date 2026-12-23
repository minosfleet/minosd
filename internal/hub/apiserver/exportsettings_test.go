package apiserver

import (
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/describe"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// Settings of an import, exported and pushed as they are, give the agent
// the same texts for the same machines, and no other machine: the way an
// owner takes them to files. A move of the lead takes the export as its
// reference, though it names no endpoint.
func TestSettingsExportedAndPushedCoverTheSameMachines(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	const (
		all    = "machine:\n  sysctls: !replace\n    net.core.somaxconn: \"1\"\n"
		worker = "machine:\n  sysctls:\n    vm.max_map_count: !remove\n"
		one    = "machine:\n  sysctls:\n    net.core.somaxconn: \"5\"\n"
	)
	at := store.Micros(h.clock)
	h.write(func(q store.Queries) error {
		ms, err := q.ListMachines(h.ctx)
		if err != nil {
			return err
		}
		for _, m := range ms {
			var doc server.Machine
			if err := json.Unmarshal([]byte(m.Doc), &doc); err != nil {
				return err
			}
			doc.Versions.Kubelet = ptr("v1.36.3")
			b, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			m.Doc = string(b)
			if err := q.UpsertMachine(h.ctx, m); err != nil {
				return err
			}
		}
		covered, err := json.Marshal(h.ids[:2])
		if err != nil {
			return err
		}
		if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: all, Version: 2, Digest: intent.Digest(all), SavedByKind: "anonymous", Etag: "e2",
			Form: string(server.IntentFormSettings), Contract: "1.13", CoversBy: store.CoversImport, MachineIds: sql.NullString{String: string(covered), Valid: true}}); err != nil {
			return err
		}
		for id, l := range map[string][2]string{"ly-w": {`{"kind":"role","role":"worker"}`, worker}, "ly-1": {`{"kind":"machine","machineId":"` + h.ids[1] + `"}`, one}} {
			if err := q.PutIntentLayer(h.ctx, store.IntentLayer{ID: id, ClusterID: "cl-1", Target: l[0], Patches: l[1], SavedByKind: "anonymous", SavedAt: at, Etag: id}); err != nil {
				return err
			}
		}
		return nil
	})

	operator := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	resp, err := h.s.GetClusterDescriptionExport(operator, server.GetClusterDescriptionExportRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	ex, ok := resp.(server.GetClusterDescriptionExport200JSONResponse)
	if !ok || ex.Partial {
		t.Fatalf("the export: %#v", resp)
	}
	h.write(func(q store.Queries) error {
		ref, omitted, err := leadReference(h.ctx, q, "cl-1")
		if err != nil || omitted != nil || ref.Base != describe.BaseGenerated || len(ref.Machines) != 2 {
			t.Errorf("the lead's reference: %+v %v %v", ref, omitted, err)
		}
		return nil
	})

	h.agentBuildsMembers(true)
	pushed, err := h.s.CreateClusterDescription(h.ctx, server.CreateClusterDescriptionRequestObject{ClusterId: "cl-1",
		Body: &server.ClusterDescriptionWrite{File: ex.File, Files: ex.Files}})
	if err != nil {
		t.Fatal(err)
	}
	if r, is := pushed.(server.CreateClusterDescription422ApplicationProblemPlusJSONResponse); is {
		t.Fatalf("the push of the export: %s %+v", *r.Detail, *r.Problems)
	}
	if _, ok := pushed.(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push of the export: %#v", pushed)
	}
	if row := h.intentRow(); row.Form != string(server.IntentFormSettings) || row.Contract != "1.13" {
		t.Errorf("the intent after the push: form %q, contract %q", row.Form, row.Contract)
	}
	in, _ := h.linkIntent()
	if in == nil {
		t.Fatal("the agent is not given the intent")
	}
	var texts []string
	for _, l := range in.GetLayers() {
		texts = append(texts, l.GetPatches())
	}
	if want := []string{all, all, worker, one}; !slices.Equal(texts, want) {
		t.Errorf("the agent is given\n%s\nwant\n%s", strings.Join(texts, "---\n"), strings.Join(want, "---\n"))
	}
	var said []*linkv1alpha1.IntentMatchOutcome
	for _, m := range in.GetMembers() {
		said = append(said, memberAt(m.GetId(), map[string]string{"node-0": "10.5.0.2", "node-1": "10.5.0.3"}[m.GetId()]))
	}
	var byKeys []*linkv1alpha1.IntentMatchOutcome
	for _, l := range in.GetLayers() {
		if l.GetPatches() == one {
			byKeys = append(byKeys, memberAt(l.GetId(), "10.5.0.3"))
		}
	}
	if err := h.db.Write(h.ctx, func(q store.Queries) error {
		_, _, err := IntentMatch(nil)(h.ctx, q, "cl-1", &linkv1alpha1.IntentMatchRequest{IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(), Outcomes: byKeys, Members: said, Roles: true}, h.clock)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := h.coveredNow()
	slices.Sort(got)
	want := slices.Sorted(slices.Values(h.ids[:2]))
	if !slices.Equal(got, want) {
		t.Errorf("covered after the push: %v, want %v", got, want)
	}
}
