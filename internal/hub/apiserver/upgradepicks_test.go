package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// Picks are of one pause. A late copy of the paused report, before the
// agent took the resume, is the same pause and keeps the resume. Once the
// agent took it and went on, a second pause on the same held drain starts
// with no picks: a resume without picks gives the agent none, so no pod
// is deleted on the word of a person who saw the earlier pause.
func TestPicksAreOfOnePause(t *testing.T) {
	f := newHeldFixture(t, true)
	held := linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD
	if err := f.pause(held, heldPod()); err != nil {
		t.Fatal(err)
	}
	pick := server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}
	if _, ok := f.resume(pick).(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume with a held pod was refused")
	}
	if err := f.pause(held, heldPod()); err != nil {
		t.Fatal(err)
	}
	if r := f.row(); !r.ResumePicks.Valid || !r.ResumeAsked {
		t.Fatalf("a late copy of the pause dropped the resume: picks %v, asked %v", r.ResumePicks, r.ResumeAsked)
	}
	if _, r := f.poll(); r == nil || len(r.GetDeletePods()) != 1 {
		t.Fatalf("the resume given: %v", r)
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	if err := f.pause(held, heldPod()); err != nil {
		t.Fatal(err)
	}
	if r := f.row(); r.ResumePicks.Valid || r.ResumeAsked {
		t.Fatalf("the earlier picks at the second pause: picks %v, asked %v", r.ResumePicks, r.ResumeAsked)
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("a plain resume was refused")
	}
	if _, r := f.poll(); r == nil || len(r.GetDeletePods()) != 0 {
		t.Fatalf("a plain resume at the second pause: %v", r)
	}
}
