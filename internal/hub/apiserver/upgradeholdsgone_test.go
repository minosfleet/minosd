package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// Once the agent goes on past a held pause, its report names no holds and
// no drainHeld: the view says none.
func TestHoldsGoWhenTheAgentGoesOn(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	pick := server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}
	if _, ok := f.resume(pick).(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume was refused")
	}
	f.poll()
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "installing", nil); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	if m := v.Machines[0]; m.Holds != nil || m.Reason != nil {
		t.Fatalf("after the agent went on the machine says %v, holds %v", m.Reason, m.Holds)
	}
}
