package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A request of every machine runs on the machines of the view when it was
// first given. A machine that joins the view during the run is not one of
// them: the run's end, naming the machines it was given, is taken as done
// (there is no word for a machine the run never had).
func TestAMachineThatJoinsDuringTheRunDoesNotHoldItsEnd(t *testing.T) {
	f := newUpFixture(t)
	r := f.created()
	if o := f.offered(); o.GetRequest() != r.Id {
		t.Fatalf("the offer: %v", o)
	}
	if _, _, err := f.report(r.Id, 1, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "", "", "installing", ""); err != nil {
		t.Fatalf("a running report: %v", err)
	}
	f.write(func(q store.Queries) error {
		id := MachineID("cl-1", "10.5.0.3")
		return q.UpsertMachine(f.ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: `{"id":"` + id + `","addresses":["10.5.0.3"]}`})
	})
	if _, _, err := f.report(r.Id, 2, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED, "", "", "done", ""); err != nil {
		t.Fatalf("the end, after a machine joined the view: %v", err)
	}
	if s, _ := f.stored(r.Id); s.State != string(server.UpgradeDone) {
		t.Fatalf("the request ended %q", s.State)
	}
}
