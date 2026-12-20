package apiserver

import (
	"database/sql"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
)

// A request of the whole or the settings form reaches only the machines
// its version covers (the machines of the config import it was saved
// from): a request of every machine is stored as the covered machines of
// the cluster, a chosen machine not covered is refused, and a version that
// covers none of the cluster's machines takes no request. A machine that
// joined after the import is never reached.
func TestAnImportedApplyReachesOnlyTheMachinesTheVersionCovers(t *testing.T) {
	for _, form := range []string{"whole", "settings"} {
		t.Run(form, func(t *testing.T) { importedApplyReachesCovered(t, form) })
	}
}

func importedApplyReachesCovered(t *testing.T, form string) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	text, contract := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    net.core.somaxconn: \"1024\"\n", ""
	if form == "settings" {
		text, contract = settingsText, "1.14"
	}
	digest := intent.Digest(text)
	covering := func(ids ...string) sql.NullString {
		b, err := json.Marshal(ids)
		if err != nil {
			t.Fatal(err)
		}
		return sql.NullString{String: string(b), Valid: true}
	}
	put := func(covers sql.NullString) {
		h.write(func(q store.Queries) error {
			return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: digest, Form: form, Contract: contract, SavedByKind: "anonymous", Etag: "e2", MachineIds: covers})
		})
	}
	// The third machine joined after the import: the version covers the
	// first two.
	put(covering(h.ids[0], h.ids[1]))
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error {
		if form == "settings" {
			_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
			return err
		}
		_, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", epoch)
		return err
	})
	sysctl := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.vm.max_map_count", State: server.IntentDiffers}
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
	version := int64(1)
	create := func(ack []server.ApplyWarning, ids ...string) server.CreateApplyRequestResponseObject {
		t.Helper()
		body := &server.ApplyRequestCreate{IntentVersion: version}
		if ack != nil {
			body.AcknowledgedWarnings = &ack
		}
		if ids != nil {
			body.MachineIds = &ids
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
	// A caller holding an old version is told to read the intent again,
	// whatever it chose.
	version = 7
	conflict(create(nil, h.ids[2]), server.ApplyConflictIntentNotCurrent)
	version = 1
	// A chosen machine that is not covered.
	conflict(create(nil, h.ids[2]), server.ApplyConflictMachineNotImported)
	conflict(create(nil, h.ids[0], h.ids[2]), server.ApplyConflictMachineNotImported)
	// A request of every machine: the covered ones, stored as chosen.
	r := h.made(create(nil))
	if r.MachineIds == nil || !slices.Equal(slices.Sorted(slices.Values(*r.MachineIds)), slices.Sorted(slices.Values([]string{h.ids[0], h.ids[1]}))) {
		t.Fatalf("a request of every machine reaches %v, want the two covered", r.MachineIds)
	}
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, r.Id)
		if err != nil {
			return err
		}
		chosen, err := chosenOf(row)
		if err != nil {
			return err
		}
		if slices.Contains(chosen, "10.5.0.4") || len(chosen) != 2 {
			t.Errorf("the stored request names %v", chosen)
		}
		// Stored without a list (made before the hub kept one), it is
		// given to no agent: it would reach every machine.
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		row.ChosenMachines = sql.NullString{}
		o, why, err := h.link.offerOf(h.ctx, q, c, row, epoch)
		if err != nil {
			return err
		}
		if o != nil || why != string(server.ApplyReasonIntentRefused) {
			t.Errorf("a whole request without a list is offered: %v %q", o, why)
		}
		return nil
	})
	// A version that covers none of the cluster's machines, or a whole
	// intent kept before the list: no request (refused before the open
	// request is).
	put(covering("ma-gone"))
	conflict(create(nil), server.ApplyConflictMachineNotImported)
	put(sql.NullString{})
	conflict(create(nil), server.ApplyConflictMachineNotImported)
}
