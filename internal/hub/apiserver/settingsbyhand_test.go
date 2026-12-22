package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

func (h *chosenHub) createSettings(text, contract string) server.CreateClusterIntentResponseObject {
	h.t.Helper()
	resp, err := h.s.CreateClusterIntent(h.ctx, server.CreateClusterIntentRequestObject{ClusterId: "cl-1", Body: &server.ClusterIntentCreate{Patches: &text, Contract: &contract}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

// An intent created with a contract is of the settings form and covers no
// machine: nobody has read what the machines hold beside the text, so no
// apply of it reaches one, a machine chosen by name included.
func TestSettingsWrittenByHandReachNoMachine(t *testing.T) {
	const settingsText = "machine:\n  sysctls:\n    vm.a: \"1\"\n    vm.b: !remove\n"
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.write(func(q store.Queries) error { _, err := q.DeleteClusterIntent(h.ctx, "cl-1"); return err })
	if _, ok := h.createSettings("machine:\n  token: abc\n", "1.14").(server.CreateClusterIntent422ApplicationProblemPlusJSONResponse); !ok {
		t.Error("a text with a secret was taken")
	}
	if _, ok := h.createSettings(settingsText, "1.2").(server.CreateClusterIntent422ApplicationProblemPlusJSONResponse); !ok {
		t.Error("a contract this hub makes no base for was taken")
	}
	made, ok := h.createSettings(settingsText, "1.14").(server.CreateClusterIntent201JSONResponse)
	if !ok {
		t.Fatalf("not created: %#v", h.createSettings(settingsText, "1.14"))
	}
	in := made.Body
	if in.Form != server.IntentFormSettings || in.Contract == nil || *in.Contract != "1.14" || in.MachineIds == nil || len(*in.MachineIds) != 0 || in.Patches == nil || *in.Patches != settingsText {
		t.Errorf("the intent: %+v", in)
	}
	for name, ids := range map[string]*[]string{"every machine": nil, "one by name": {h.ids[0]}} {
		key := "k-" + name
		resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Params: server.CreateApplyRequestParams{IdempotencyKey: &key},
			Body: &server.ApplyRequestCreate{IntentVersion: in.Version, MachineIds: ids}})
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictMachineNotImported {
			t.Errorf("an apply to %s: %#v, want 409 machineNotImported", name, resp)
		}
	}
}
