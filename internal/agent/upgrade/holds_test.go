package upgrade

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// held is a pod a one-replica budget holds.
var held = Hold{Namespace: "istio-system", Name: "istiod-79d674fb96-b6jkk", UID: "6f0c1a52-6d3b-4a7e-9a55-0d1f9b2c3e4f",
	Budgets: []string{"istiod"}, CurrentHealthy: 1, DesiredHealthy: 1, Expected: 1, Always: true,
	ControllerKind: "Deployment", ControllerName: "istiod"}

// heldReq is a request whose follower takes pauses on held drains.
func heldReq() Request {
	r := req()
	r.DrainHolds = true
	return r
}

// pick is a resume's picks, as Control.Picks reads them.
type pick struct{ uids []PodPick }

func (p *pick) read() []PodPick { return slices.Clone(p.uids) }

// The pause found before anything changes: budgets that hold pods of the
// worker's node are waited for, the node untouched, up to the drain
// timeout; then the run pauses before it, the worker pending and the pods
// named. A resume that picks the pod lets the drain delete it, and the
// machine ends done.
func TestAHoldFoundBeforeTheInstallPausesAndAPickDeletes(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").holds = []Hold{held}
	reps, p := &reports{}, &pick{}
	var atPause Report
	installs, cordons := -1, -1
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			atPause = reps.last()
			installs, cordons = len(c.written("install")), len(c.written("cordon"))
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if atPause.Phase != PhasePaused || atPause.PausedFor != PausedForDrainHeld || atPause.Next == nil || atPause.Next.Machine != "10.0.1.10" {
		t.Fatalf("at the pause: phase %v for %v next %+v", atPause.Phase, atPause.PausedFor, atPause.Next)
	}
	w := stepOf(atPause, "10.0.1.10")
	if w.State != Pending || w.Reason != ReasonDrainHeld || len(w.Holds) != 1 || w.Holds[0].UID != held.UID {
		t.Errorf("the worker at the pause: %+v", w)
	}
	// The control plane went before it; nothing of the worker changed.
	if installs != 1 || cordons != 1 || c.cordoned["10.0.1.10"] {
		t.Errorf("at the pause: %d installs, %d cordons, worker cordoned %v", installs, cordons, c.cordoned["10.0.1.10"])
	}
	if got := c.writtenAll("delete"); !slices.Equal(got, []string{"delete istio-system/istiod-79d674fb96-b6jkk"}) {
		t.Errorf("deleted %v", got)
	}
	if w := stepOf(rep, "10.0.1.10"); w.State != Done || w.Reason != "" || len(w.Holds) != 0 {
		t.Errorf("the worker at the end: %+v", w)
	}
	// It waited the drain's timeout before it paused.
	if n := c.m("10.0.1.10").holdsRead; n < 3 {
		t.Errorf("the budgets were read %d times before the pause", n)
	}
}

// A hold that goes while the run waits is no pause.
func TestAHoldThatGoesIsNoPause(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").clearAfter = []Hold{held}, 3
	paused := false
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Resume: func(context.Context) error { paused = true; return nil }})
	if rep.End != "" || paused || len(c.writtenAll("delete")) != 0 {
		t.Errorf("ended %q, paused %v, deleted %v", rep.End, paused, c.writtenAll("delete"))
	}
	if w := stepOf(rep, "10.0.1.10"); w.Reason != "" || len(w.Holds) != 0 {
		t.Errorf("the worker: %+v", w)
	}
}

// A drain the budgets hold to its bound after the cordon (they did not
// show before it) gives the node back and pauses; the machine is
// installed, said so, and is not installed again after the resume.
func TestAHeldDrainGivesTheNodeBackAndPauses(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
	kv := Pin{Namespace: "kv", Name: "kv-0", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", Claim: "data-kv-0", ControllerKind: "StatefulSet", ControllerName: "kv"}
	c.m("10.0.1.10").waiting = []Pin{kv}
	reps, p := &reports{}, &pick{}
	var atPause Report
	cordoned := true
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			atPause = reps.last()
			cordoned = c.cordoned["10.0.1.10"]
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	w := stepOf(atPause, "10.0.1.10")
	if atPause.PausedFor != PausedForDrainHeld || w.State != Installed || w.Reason != ReasonDrainHeld || w.NodeUID != "" || cordoned {
		t.Errorf("at the pause: %v, worker %+v, cordoned %v", atPause.PausedFor, w, cordoned)
	}
	if len(w.Waiting) != 1 || w.Waiting[0] != kv {
		t.Errorf("the pods waiting for the node at the pause: %+v", w.Waiting)
	}
	if lw := ProgressOf("ur-1", atPause); len(lw.Machines) == 0 || len(stepOfLink(lw, "10.0.1.10").Waiting) != 1 || stepOfLink(lw, "10.0.1.10").Waiting[0].Claim != "data-kv-0" {
		t.Errorf("the link's report of the pause: %+v", lw.Machines)
	}
	if w := stepOf(rep, "10.0.1.10"); len(w.Waiting) != 0 {
		t.Errorf("the pods waiting are still said at the end: %+v", w.Waiting)
	}
	if n := len(slices.DeleteFunc(c.written("install"), func(a string) bool { return a != "10.0.1.10" })); n != 1 {
		t.Errorf("the worker installed %d times", n)
	}
	eq(t, "the worker's writes", c.kindsOf("10.0.1.10"), []string{"pull", "install", "cordon", "drain", "uncordon", "cordon", "drain", "reboot", "uncordon"})
}

// A resume refused at a held pause ends the machine where it stands, its
// node not cordoned, and the run canceled.
func TestARefusedResumeAtAHeldPause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		hidden bool
		state  string
	}{
		{"before the install", false, "skipped/canceled"},
		{"after the drain", true, "installedNotRebooted/canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, tc.hidden
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Resume: func(context.Context) error { return errors.New("canceled") }})
			if rep.End != EndCanceled || states(rep)["10.0.1.10"] != tc.state || c.cordoned["10.0.1.10"] {
				t.Errorf("ended %q, %v, cordoned %v", rep.End, states(rep), c.cordoned["10.0.1.10"])
			}
		})
	}
}

// Without DrainHolds the run reads no budget and a held drain ends the
// machine drainBlocked, as before.
func TestWithoutDrainHoldsAHeldDrainEndsDrainBlocked(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Resume: func(context.Context) error {
		t.Error("paused")
		return nil
	}})
	if rep.End != EndDrainBlocked || states(rep)["10.0.1.10"] != "installedNotRebooted/drainBlocked" || c.m("10.0.1.10").holdsRead != 0 {
		t.Errorf("ended %q, %v, budgets read %d times", rep.End, states(rep), c.m("10.0.1.10").holdsRead)
	}
}

// A budget read that fails is no hold: the drain judges.
func TestAFailedBudgetReadIsNoHold(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holdsFail = true
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{}); rep.End != "" {
		t.Errorf("ended %q, %v", rep.End, states(rep))
	}
}

// A takeover of a request paused for a held drain pauses at the same
// machine without waiting again.
func TestATakeoverOfAHeldPausePausesAtOnce(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").holds = []Hold{held}
	c.m("10.0.0.10").version = target
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Pending, Reason: ReasonDrainHeld},
		{Machine: "10.0.1.11", State: Pending},
	}
	paused := 0
	reads := -1
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		paused++
		reads = c.m("10.0.1.10").holdsRead
		c.m("10.0.1.10").holds = nil
		return nil
	}})
	// Paused before anything of the run, the budgets not read yet.
	if rep.End != "" || paused != 1 || reads != 0 {
		t.Errorf("ended %q, %v; paused %d after %d reads", rep.End, states(rep), paused, reads)
	}
}

// A Kubernetes worker's held drain pauses before its kubelet, the worker
// pending, and a pick lets it go on.
func TestAKubernetesWorkersHeldDrain(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout, r.DrainHolds = true, req().DrainTimeout, true
	reps, p := &reports{}, &pick{}
	var atPause Report
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			atPause = reps.last()
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if w := stepOf(atPause, "10.0.1.10"); atPause.PausedFor != PausedForDrainHeld || w.State != Pending || w.Reason != ReasonDrainHeld || atPause.Next.Part != PartKubelet {
		t.Errorf("at the pause: %v %+v next %+v", atPause.PausedFor, w, atPause.Next)
	}
	if len(c.writtenAll("delete")) != 1 {
		t.Errorf("deleted %v", c.writtenAll("delete"))
	}
}

// last is the last report given.
func (r *reports) last() Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.all) == 0 {
		return Report{}
	}
	return r.all[len(r.all)-1]
}

// stepOf is the machine's step in rep.
func stepOf(rep Report, addr string) MachineStep {
	for _, m := range rep.Machines {
		if m.Machine == addr {
			return m
		}
	}
	return MachineStep{}
}

// writtenAll are the writes of a kind, whole.
func (c *cluster) writtenAll(kind string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, w := range c.writes {
		if kindOf(w) == kind {
			out = append(out, w)
		}
	}
	return out
}

// kindsOf are the kinds of the writes on the machine, in order.
func (c *cluster) kindsOf(addr string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, w := range c.writes {
		if containsAddr(w, addr) && kindOf(w) != "holds" {
			out = append(out, kindOf(w))
		}
	}
	return out
}

// A machine installed and held after its cordon that reboots into the new
// version during the pause (the owner's reboot, a crash) is passed after
// the resume: its version is read again, and it is not cordoned, drained
// or rebooted once more; a pick deletes nothing there.
func TestAHeldMachineThatRebootedDuringThePauseIsPassed(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
	p := &pick{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Picks: p.read,
		Resume: func(context.Context) error {
			c.m("10.0.1.10").version = target
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" || states(rep)["10.0.1.10"] != string(AlreadyAt)+"/" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "the worker's writes", c.kindsOf("10.0.1.10"), []string{"pull", "install", "cordon", "drain", "uncordon"})
}

// stepOfLink is the machine's step of a report in the link's form.
func stepOfLink(p linkclient.UpgradeProgress, addr string) linkclient.UpgradeMachineStep {
	for _, m := range p.Machines {
		if m.Machine == addr {
			return m
		}
	}
	return linkclient.UpgradeMachineStep{}
}

// waitingOnlyHeld fails for a report whose machine names waiting pods
// without the word drainHeld: the hub refuses such a report.
func waitingOnlyHeld(t *testing.T, all []Report) {
	t.Helper()
	for i, rep := range all {
		for _, m := range rep.Machines {
			if len(m.Waiting) != 0 && m.Reason != ReasonDrainHeld {
				t.Errorf("report %d: %s is %s/%s with %d pods waiting", i, m.Machine, m.State, m.Reason, len(m.Waiting))
			}
		}
	}
}

// After a held drain that named waiting pods, every report the run gives,
// on Continue, on Stop and in a takeover, names them only with drainHeld.
func TestWaitingPodsGoWithTheWordDrainHeld(t *testing.T) {
	kv := Pin{Namespace: "kv", Name: "kv-0", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", Claim: "data-kv-0", ControllerKind: "StatefulSet", ControllerName: "kv"}
	for _, tc := range []struct {
		name   string
		resume func(c *cluster) error
	}{
		{"continue", func(c *cluster) error { c.m("10.0.1.10").holds = nil; return nil }},
		{"stop", func(*cluster) error { return errors.New("canceled") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
			c.m("10.0.1.10").waiting = []Pin{kv}
			reps := &reports{}
			saw := false
			engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Resume: func(context.Context) error {
				saw = len(stepOf(reps.last(), "10.0.1.10").Waiting) == 1
				return tc.resume(c)
			}})
			if !saw {
				t.Error("the pause named no waiting pod")
			}
			waitingOnlyHeld(t, reps.all)
		})
	}
	t.Run("takeover", func(t *testing.T) {
		c := newCluster(1, 1)
		c.m("10.0.0.10").version = target
		r := heldReq()
		r.Last = []MachineStep{
			{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
			{Machine: "10.0.1.10", State: Pending, Reason: ReasonDrainHeld, Holds: []Hold{held}, Waiting: []Pin{kv}},
		}
		reps := &reports{}
		engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error { return nil }})
		waitingOnlyHeld(t, reps.all)
	})
}
