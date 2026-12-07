package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// handedOver marks the request handed over by the session of epoch, as
// the link does in a HandOver's transaction.
func (f *upFixture) handedOver(id string, epoch int64) {
	f.t.Helper()
	f.write(func(q store.Queries) error { return f.link.HandedOver(f.ctx, q, "cl-1", id, epoch, f.clock) })
}

// A request its session handed over at a step's boundary is given to the
// next session at once; without the mark, or with the mark of another
// session, the next session waits for the request to go quiet.
func TestAHandedOverRequestIsTakenOverAtOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		mark   func(f *upFixture, id string)
		atOnce bool
	}{
		"handed over":            {func(f *upFixture, id string) { f.handedOver(id, f.epoch) }, true},
		"not handed over":        {func(*upFixture, string) {}, false},
		"another session's mark": {func(f *upFixture, id string) { f.handedOver(id, f.epoch+1) }, false},
		"another request's mark": {func(f *upFixture, _ string) { f.handedOver("up-000000000000000000000000", f.epoch) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpFixture(t)
			id := f.created().Id
			if o := f.offered(); o.GetRequest() != id {
				t.Fatalf("the offer: %v", o)
			}
			if known, _, err := f.report(id, 1, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "", "", "pending", ""); err != nil || !known {
				t.Fatalf("the report: %v %v", known, err)
			}
			tc.mark(f, id)
			f.clock = f.clock.Add(5 * time.Second)
			f.hello(true)
			o := f.offered()
			if got := o.GetRequest() == id && o.GetTakeover(); got != tc.atOnce {
				t.Fatalf("taken over at once: %v, want %v (%v)", got, tc.atOnce, o)
			}
			if !tc.atOnce {
				f.clock = f.clock.Add(UpgradeTakeoverQuiet)
				if o := f.offered(); o.GetRequest() != id || !o.GetTakeover() {
					t.Fatalf("after the quiet: %v", o)
				}
			}
		})
	}
}

// The mark holds only for the session that had the request: once the next
// session took it over, a mark of the earlier one no longer lets a third
// take it at once.
func TestAHandOverMarkEndsWithItsSession(t *testing.T) {
	f := newUpFixture(t)
	id := f.created().Id
	f.offered()
	if _, _, err := f.report(id, 1, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "", "", "pending", ""); err != nil {
		t.Fatal(err)
	}
	f.handedOver(id, f.epoch)
	f.hello(true)
	if o := f.offered(); !o.GetTakeover() {
		t.Fatalf("not taken over: %v", o)
	}
	if _, _, err := f.report(id, 1, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "", "", "pending", ""); err != nil {
		t.Fatal(err)
	}
	f.hello(true)
	if o := f.offered(); o != nil {
		t.Fatalf("a third session took it at once: %v", o)
	}
	if r, _ := f.stored(id); !r.HandedOverEpoch.Valid {
		t.Errorf("the earlier mark: %v", r.HandedOverEpoch)
	}
}
