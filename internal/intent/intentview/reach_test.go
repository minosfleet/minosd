package intentview

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// A layer counts as not compared only the machines it may reach: a role
// layer those of its role, a machine layer its machine, a labels layer
// every machine; after a comparison of every machine, none is left.
func TestASourceCountsOnlyTheMachinesItMayReach(t *testing.T) {
	target := func(tg any) string {
		var out server.IntentLayerTarget
		var err error
		switch v := tg.(type) {
		case server.IntentLayerRoleTarget:
			err = out.FromIntentLayerRoleTarget(v)
		case server.IntentLayerMachineTarget:
			err = out.FromIntentLayerMachineTarget(v)
		case server.IntentLayerLabelsTarget:
			err = out.FromIntentLayerLabelsTarget(v)
		}
		if err != nil {
			t.Fatal(err)
		}
		r, problem := ReadTarget(out)
		if problem != "" {
			t.Fatal(problem)
		}
		return r.JSON
	}
	machines := []server.Machine{
		{Id: "cp-1", Role: server.Controlplane}, {Id: "cp-2", Role: server.Controlplane}, {Id: "cp-3", Role: server.Controlplane},
		{Id: "w-1", Role: server.Worker}, {Id: "w-2", Role: server.Worker},
	}
	layers := []SetLayer{
		{ID: "ly-cp", Target: target(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.Controlplane}), Rank: RankRole, Patches: "machine:\n  nodeLabels:\n    a: b\n"},
		{ID: "ly-lb", Target: target(server.IntentLayerLabelsTarget{Kind: server.IntentLayerTargetLabels, Labels: map[string]string{"pool": "edge"}}), Rank: RankLabels, Patches: "machine:\n  nodeLabels:\n    c: d\n"},
		{ID: "ly-w2", Target: target(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: "w-2"}), Rank: RankMachine, Patches: "machine:\n  nodeLabels:\n    e: f\n"},
	}
	reach := NewSetReach(layers, machines)
	sums := SetSummaries("machine:\n  nodeLabels:\n    z: y\n", nil, layers, func(i int) int {
		if i < 0 {
			return reach.Count("")
		}
		return reach.Count(layers[i].ID)
	})
	want := map[string]int32{"": 5, "ly-cp": 3, "ly-lb": 5, "ly-w2": 1}
	for _, s := range sums {
		if got := s.NotCompared; got != want[deref(s.LayerId)] {
			t.Errorf("%q starts with %d not compared, want %d", deref(s.LayerId), got, want[deref(s.LayerId)])
		}
	}
	// Every machine compared, none in the labels layer: nothing is left
	// not compared.
	var reports []server.IntentReport
	for _, m := range machines {
		r := server.IntentReport{MachineId: m.Id, Comparison: server.Current, Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: "machine.nodeLabels{=z}", State: server.IntentMatches}}}
		if m.Role == server.Controlplane {
			r.Paths = append(r.Paths, server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeLabels{=a}", State: server.IntentMatches, LayerId: new("ly-cp")})
		}
		reports = append(reports, r)
	}
	CountSet(sums, reports, func(i int, machineID string) bool { return reach.ReachesID(deref(sums[i].LayerId), machineID) })
	for _, s := range sums {
		if s.NotCompared != 0 {
			t.Errorf("%q: %d left not compared after every machine was", deref(s.LayerId), s.NotCompared)
		}
	}
	if !reach.ReachesID("ly-lb", "w-1") || reach.ReachesID("ly-cp", "w-1") || reach.ReachesID("ly-w2", "w-1") || reach.ReachesID("", "gone") {
		t.Error("ReachesID")
	}
}
