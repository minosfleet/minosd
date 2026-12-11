package apiserver

import (
	"fmt"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

const waitingUID = "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03"

func waitingPod() *linkv1alpha1.WaitingPod {
	return &linkv1alpha1.WaitingPod{Namespace: "kv", Name: "kv-0", Uid: waitingUID, Claim: "data-kv-0", ControllerKind: "StatefulSet", ControllerName: "kv"}
}

// report sends a paused report whose one machine has the reason and the
// waiting pods given.
func (f *heldFixture) reportWaiting(why linkv1alpha1.UpgradePausedFor, reason string, waiting ...*linkv1alpha1.WaitingPod) error {
	f.t.Helper()
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: stepNext, PausedFor: why, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, ControlPlane: true, State: "pending", Reason: reason, Holds: []*linkv1alpha1.DrainHold{heldPod()}, Waiting: waiting}}}
	if reason != "drainHeld" {
		req.Machines[0].Holds = nil
	}
	return f.db.Write(f.ctx, func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
}

// A held pause names the pods the drain evicted that wait for the node:
// the view shows them with their claim and controller, and a takeover is
// given them back in the machine's last step.
func TestAHeldPauseShowsThePodsWaitingForTheNode(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.reportWaiting(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, "drainHeld", waitingPod()); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	if len(v.Machines) != 1 || v.Machines[0].Waiting == nil || len(*v.Machines[0].Waiting) != 1 {
		t.Fatalf("the waiting pods: %+v", v.Machines)
	}
	w := (*v.Machines[0].Waiting)[0]
	if w.Namespace != "kv" || w.Pod != "kv-0" || w.PodUid != waitingUID || w.Claim != "data-kv-0" ||
		w.ControllerKind == nil || *w.ControllerKind != "StatefulSet" || w.ControllerName == nil || *w.ControllerName != "kv" {
		t.Fatalf("the waiting pod: %+v", w)
	}
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.hello(true)
	o, _ := f.poll()
	if !o.GetTakeover() || len(o.GetLast()) != 1 || len(o.GetLast()[0].GetWaiting()) != 1 || o.GetLast()[0].GetWaiting()[0].GetUid() != waitingUID {
		t.Fatalf("the takeover's last steps: %v", o.GetLast())
	}
}

// Waiting pods are taken only with the reason drainHeld, and only in
// their forms: a name, a UID and a claim each, once, a controller named
// whole.
func TestWaitingPodsAreTakenOnlyInTheirForm(t *testing.T) {
	f := newHeldFixture(t, true)
	f.rev++
	running := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
		Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: stepMachine, ControlPlane: true, State: "installing"}}}
	send := func() error {
		return f.db.Write(f.ctx, func(q store.Queries) error {
			_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", running, f.clock)
			return err
		})
	}
	if err := send(); err != nil {
		t.Fatalf("a running report: %v", err)
	}
	f.rev++
	running.Revision = f.rev
	running.Machines[0].Waiting = []*linkv1alpha1.WaitingPod{waitingPod()}
	if err := send(); err == nil {
		t.Error("waiting pods of a machine not held were taken")
	}
	f.rev++
	bad := []func(w *linkv1alpha1.WaitingPod){
		func(w *linkv1alpha1.WaitingPod) { w.Claim = "" },
		func(w *linkv1alpha1.WaitingPod) { w.Uid = "not-a-uid" },
		func(w *linkv1alpha1.WaitingPod) { w.Name = "Kv_0" },
		func(w *linkv1alpha1.WaitingPod) { w.ControllerName = "" },
	}
	for i, mutate := range bad {
		w := waitingPod()
		mutate(w)
		if err := f.reportWaiting(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, "drainHeld", w); err == nil {
			t.Errorf("case %d: a waiting pod out of its form was taken: %v", i, w)
		}
	}
	if err := f.reportWaiting(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, "drainHeld", waitingPod(), waitingPod()); err == nil {
		t.Error("a waiting pod named twice was taken")
	}
	many := make([]*linkv1alpha1.WaitingPod, maxHolds+1)
	for i := range many {
		many[i] = waitingPod()
		many[i].Name = fmt.Sprintf("kv-%d", i)
		many[i].Uid = fmt.Sprintf("0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a%04x", i)
	}
	if err := f.reportWaiting(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, "drainHeld", many...); err == nil {
		t.Error("more waiting pods than a machine names were taken")
	}
}
