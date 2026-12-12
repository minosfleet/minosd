package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// While a drain waits for its holds the agent says them on the draining
// step with when it stops waiting: the view shows both; a time too far
// from the hub's clock is not kept, and the takeover's last steps carry no
// bound (a new session waits anew).
func TestADrainsWaitShowsItsHoldsAndItsBound(t *testing.T) {
	f := newHeldFixture(t, true)
	state := "draining"
	send := func(until int64) error {
		f.rev++
		req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
			Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{
				{Machine: stepMachine, ControlPlane: true, State: state, Reason: "cordonedByRun", Holds: []*linkv1alpha1.DrainHold{heldPod()}, HeldUntilMicros: until}}}
		return f.db.Write(f.ctx, func(q store.Queries) error {
			_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
			return err
		})
	}
	until := f.clock.Add(7 * time.Minute).Truncate(time.Microsecond)
	if err := send(until.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	if len(v.Machines) != 1 || v.Machines[0].Holds == nil || len(*v.Machines[0].Holds) != 1 {
		t.Fatalf("the holds of the drain's wait: %+v", v.Machines)
	}
	if got := v.Machines[0].HeldUntil; got == nil || !got.Equal(until) {
		t.Fatalf("heldUntil %v, sent %v", got, until)
	}
	if err := send(f.clock.Add(48 * time.Hour).UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if got := f.view().Machines[0].HeldUntil; got != nil {
		t.Errorf("a bound two days ahead was kept: %v", got)
	}
	// A bound of a request that is not running is not shown: a pause
	// has no time bound.
	f.rev++
	paused := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: stepNext, PausedFor: linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, ControlPlane: true, State: "pending", Reason: "drainHeld", Holds: []*linkv1alpha1.DrainHold{heldPod()}, HeldUntilMicros: until.UnixMicro()}}}
	if err := f.db.Write(f.ctx, func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", paused, f.clock)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.State != "paused" || v.Machines[0].HeldUntil != nil {
		t.Fatalf("a paused request shows a bound: %v %v", v.State, v.Machines[0].HeldUntil)
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume was refused")
	}
	f.poll()
	// A bound on a machine that does not wait is not shown.
	state = "rebooting"
	if err := send(until.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	if got := f.view().Machines[0].HeldUntil; got != nil {
		t.Errorf("a bound of a rebooting machine was shown: %v", got)
	}
	state = "draining"
	if err := send(until.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.hello(true)
	o, _ := f.poll()
	if !o.GetTakeover() || len(o.GetLast()) != 1 || o.GetLast()[0].GetHeldUntilMicros() != 0 {
		t.Fatalf("the takeover's last steps: %v", o.GetLast())
	}
}
