package upgrade

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// pauseWatch drives a run's pauses as a hub would: where it pauses, read at
// each step's boundary, and what each pause held when the run waited.
type pauseWatch struct {
	mu     sync.Mutex
	pauses Pauses
	reps   reports
	c      *cluster
	// at are the steps the run waited before, in order; held says what a
	// pause held that it must not (a node cordoned, a try pending, a
	// machine in a step).
	at   []Step
	held []string
	// onResume, when set, runs at each pause before the resume.
	onResume func(n int)
}

func (w *pauseWatch) get() Pauses {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pauses
}

func (w *pauseWatch) set(p Pauses) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pauses = p
}

func (w *pauseWatch) control() Control {
	return Control{Report: w.reps.add, Pauses: w.get, Resume: w.resume}
}

func (w *pauseWatch) resume(context.Context) error {
	w.reps.mu.Lock()
	last := w.reps.all[len(w.reps.all)-1]
	w.reps.mu.Unlock()
	switch {
	case last.Phase != PhasePaused:
		w.held = append(w.held, fmt.Sprintf("the last report before the wait is not paused: %d", last.Phase))
	case last.Next == nil:
		w.held = append(w.held, "the paused report names no step")
	default:
		w.at = append(w.at, *last.Next)
	}
	for _, m := range last.Machines {
		if m.State != Pending && !m.State.final() && !(m.ControlPlane && between(m.State)) {
			w.held = append(w.held, m.Machine+" is in a step: "+string(m.State))
		}
	}
	w.c.mu.Lock()
	for addr, on := range w.c.cordoned {
		if on {
			w.held = append(w.held, addr+" is cordoned")
		}
	}
	for _, m := range w.c.machines {
		if m.kc != nil && m.kc.prev != nil {
			w.held = append(w.held, m.addr+" has a try pending")
		}
	}
	w.c.mu.Unlock()
	if w.onResume != nil {
		w.onResume(len(w.at))
	}
	return nil
}

func stepsOf(at []Step) []string {
	var out []string
	for _, s := range at {
		out = append(out, string(s.Part)+" "+s.Machine)
	}
	return out
}

// In the step mode a Talos run pauses after every machine that ended done,
// before the next, naming it; each resume lets exactly one machine go;
// workers go one at a time whatever the batches; the agent's own machine
// is last; a pause holds no cordon and no machine in a step.
func TestTheStepModeOfATalosRun(t *testing.T) {
	c := newCluster(2, 5)
	r := req()
	r.BatchCount = 3
	r.AllowTwoControlPlanes = true
	r.Pauses = PausesEachStep
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var installs []int
	w.onResume = func(int) { installs = append(installs, len(c.written("install"))) }
	rep := engine(t, c, "10.0.1.14").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.0.11", "machine 10.0.1.10", "machine 10.0.1.11",
		"machine 10.0.1.12", "machine 10.0.1.13", "machine 10.0.1.14"})
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
	if want := []int{1, 2, 3, 4, 5, 6}; !slices.Equal(installs, want) {
		t.Errorf("installs at each pause %v, want %v: one machine per resume", installs, want)
	}
	if rep.Next != nil {
		t.Errorf("the run's end names a step: %v", rep.Next)
	}
}

// In the step mode a Kubernetes run that moves the control planes' static
// pods first pauses after each control plane's API server, then after the
// rest of each control plane's images, then after each kubelet; a pause
// holds no try pending, no cordon, and no machine in a step other than a
// control plane between two of its steps.
func TestTheStepModeOfAKubernetesRun(t *testing.T) {
	c := newKubeCluster(2, 2, k8sFrom)
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.BatchCount = 2
	r.Pauses = PausesEachStep
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var tries []int
	w.onResume = func(int) { tries = append(tries, len(c.tries())) }
	rep := kubeEngine(t, c, "10.0.1.11").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{
		"controlPlaneImages 10.0.0.11", "controlPlaneImages 10.0.0.10", "controlPlaneImages 10.0.0.11",
		"kubelet 10.0.0.10", "kubelet 10.0.0.11", "kubelet 10.0.1.10", "kubelet 10.0.1.11",
		"manifests 10.0.0.10",
	})
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
	// Each API server, then three more fields of each control plane, then
	// one kubelet per step.
	want := []int{1, 2, 5, 8, 9, 10, 11}
	for i := range want {
		if i >= len(tries) || tries[i] != want[i] {
			t.Fatalf("tries at each pause %v, want %v", tries, want)
		}
	}
}

// "Pause after the current step" while a machine is in its step: the step
// runs to its end, its cordon given back, and the run pauses before the
// next; from then on workers go one at a time.
func TestAPauseAskedMidStepLetsTheStepFinish(t *testing.T) {
	t.Run("talos", func(t *testing.T) {
		c := newCluster(1, 4)
		r := req()
		r.BatchCount = 2
		w := &pauseWatch{pauses: PausesAsAsked, c: c}
		ctl := w.control()
		ctl.Report = func(rep Report) {
			w.reps.add(rep)
			for _, m := range rep.Machines {
				if m.Machine == "10.0.1.10" && m.State == Rebooting {
					w.set(PausesEachStep)
				}
			}
		}
		rep := engine(t, c, "10.0.1.13").Run(context.Background(), r, ctl)
		if rep.End != "" {
			t.Fatalf("ended %q, %v", rep.End, states(rep))
		}
		eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.11", "machine 10.0.1.12", "machine 10.0.1.13"})
		if len(w.held) > 0 {
			t.Errorf("a pause held: %v", w.held)
		}
	})
	t.Run("kubernetes", func(t *testing.T) {
		c := newKubeCluster(1, 3, k8sFrom)
		r := kreq(k8sTo)
		r.Drain, r.DrainTimeout = true, 10*time.Minute
		r.BatchCount = 2
		w := &pauseWatch{pauses: PausesAsAsked, c: c}
		ctl := w.control()
		ctl.Report = func(rep Report) {
			w.reps.add(rep)
			for _, m := range rep.Machines {
				if m.Machine == "10.0.1.10" && m.State == UpgradingKubelet {
					w.set(PausesEachStep)
				}
			}
		}
		rep := kubeEngine(t, c, "10.0.1.12").Run(context.Background(), r, ctl)
		if rep.End != "" {
			t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
		}
		eq(t, "paused before", stepsOf(w.at), []string{"kubelet 10.0.1.11", "kubelet 10.0.1.12", "manifests 10.0.0.10"})
		if len(w.held) > 0 {
			t.Errorf("a pause held: %v", w.held)
		}
	})
}

// "Run the rest without pauses" ends the step mode at the next boundary,
// and a request that pauses after its first worker does not pause when the
// hub says none.
func TestARunWithoutPauses(t *testing.T) {
	c := newCluster(1, 3)
	r := req()
	r.Pauses = PausesEachStep
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	w.onResume = func(int) { w.set(PausesNone) }
	if rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control()); rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.10"})

	c = newCluster(1, 3)
	r = req()
	r.PauseAfterFirstWorker = true
	w = &pauseWatch{pauses: PausesNone, c: c}
	if rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control()); rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), nil)
}

// The pause after the first worker names the step that waits.
func TestThePauseAfterTheFirstWorkerNamesTheNextStep(t *testing.T) {
	c := newCluster(1, 3)
	r := req()
	r.PauseAfterFirstWorker = true
	w := &pauseWatch{pauses: PausesAsAsked, c: c}
	if rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control()); rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.11"})
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
}

// A run in the step mode taken over by another session pauses before its
// first step, when no machine is in a step: nothing changes before the
// resume.
func TestATakeoverInTheStepModePausesFirst(t *testing.T) {
	c := newCluster(1, 3)
	for _, a := range []string{"10.0.0.10", "10.0.1.10"} {
		c.m(a).version = target
	}
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Done, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var installs []int
	w.onResume = func(int) { installs = append(installs, len(c.written("install"))) }
	if rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control()); rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.11", "machine 10.0.1.12"})
	if len(installs) == 0 || installs[0] != 0 {
		t.Errorf("installs at each pause %v: a machine changed before the first resume", installs)
	}
}

// A takeover whose next machine is in a step does not pause before it: the
// step goes on to its end, and the run pauses after it.
func TestATakeoverInTheStepModeFinishesAStepInFlight(t *testing.T) {
	c := newCluster(1, 3)
	c.m("10.0.0.10").version = target
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Installed, FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	if rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control()); rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.11", "machine 10.0.1.12"})
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
}

// A run that would pause while a cordon of the request stays (one the run
// may have made and cannot give back) does not pause: the next machine is
// not begun and the run ends, nothing asked of the resume.
func TestAPauseThatWouldHoldACordonEndsTheRun(t *testing.T) {
	c := newCluster(1, 3)
	for _, a := range []string{"10.0.0.10", "10.0.1.10"} {
		c.m(a).version = target
	}
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Done, Reason: ReasonCordonKept, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	if rep.End != EndMachineFailed || len(w.at) > 0 || len(c.written("install")) > 0 {
		t.Errorf("ended %q; paused before %v; installs %v; %v", rep.End, stepsOf(w.at), c.written("install"), states(rep))
	}
	if got := states(rep)["10.0.1.11"]; got != "skipped/unexpected" {
		t.Errorf("the next machine: %s", got)
	}
}

// What a pause must not hold, each on its own: a try pending, a node the
// run cordoned on a machine that did not end done, a cordon kept, a machine
// in a step; a control plane between its static pods and its kubelet, and a
// machine done whose node was given back, hold nothing.
func TestWhatAPauseMustNotHold(t *testing.T) {
	c := newCluster(1, 1)
	e := engine(t, c, "10.0.1.10")
	for _, tc := range []struct {
		name  string
		en    entry
		tried bool
		holds bool
	}{
		{"pending", entry{step: MachineStep{State: Pending}}, false, false},
		{"done, its node given back", entry{uncordon: true, step: MachineStep{State: Done}}, false, false},
		{"between its static pods and its kubelet", entry{cp: true, imagesDone: true, step: MachineStep{State: SettingKubeProxy}}, false, false},
		{"in its kubelet's turn, before the drain or the try", entry{cp: true, imagesDone: true, step: MachineStep{State: PreparingKubelet}}, false, false},
		{"a try pending", entry{step: MachineStep{State: Done}}, true, true},
		{"cordoned by the run, not done", entry{uncordon: true, step: MachineStep{State: Failed}}, false, true},
		{"a cordon kept", entry{kept: ReasonNodeReplaced, step: MachineStep{State: Done}}, false, true},
		{"in a step", entry{step: MachineStep{State: Draining}}, false, true},
		{"a kubelet's step after the static pods", entry{cp: true, imagesDone: true, step: MachineStep{State: UpgradingKubelet}}, false, true},
	} {
		en := tc.en
		en.addr = "10.0.1.10"
		e.forget(en.addr)
		if tc.tried {
			e.remember(en.addr, &tried{field: "kubelet", at: c.clock})
		}
		r := &run{e: e, entries: []*entry{&en}}
		if got := r.holding() != nil; got != tc.holds {
			t.Errorf("%s: holds %v, want %v", tc.name, got, tc.holds)
		}
	}
	e.forget("10.0.1.10")
}

// A Kubernetes run in the step mode taken over while paused between a
// control plane's static pods and the kubelets: the control planes keep
// what they run, so they are not in a step. The run pauses before it
// reports any machine in another state (the hub holds a pause nobody
// resumed to the states it kept), and its next step is the first kubelet.
func TestAKubernetesTakeoverBetweenTheImagesAndTheKubeletsPausesFirst(t *testing.T) {
	c := newKubeCluster(2, 1, k8sFrom)
	for _, a := range []string{"10.0.0.10", "10.0.0.11"} {
		m := c.m(a)
		for f, img := range map[string]string{"apiServer": "registry.k8s.io/kube-apiserver:", "controllerManager": "registry.k8s.io/kube-controller-manager:",
			"scheduler": "registry.k8s.io/kube-scheduler:", "kubeProxy": "registry.k8s.io/kube-proxy:"} {
			m.kc.active[f] = img + k8sTo
			m.kc.stored[f] = img + k8sTo
		}
		m.kc.run(m, c.clock)
	}
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.0.11", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.1.10", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var moved []string
	first := true
	w.onResume = func(int) {
		if !first {
			return
		}
		first = false
		w.reps.mu.Lock()
		defer w.reps.mu.Unlock()
		for _, rep := range w.reps.all {
			for _, m := range rep.Machines {
				if m.Machine != "10.0.1.10" && m.State != SettingKubeProxy {
					moved = append(moved, m.Machine+" "+string(m.State))
				}
			}
		}
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if len(moved) > 0 {
		t.Errorf("machines reported in another state before the first resume: %v", moved)
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "kubelet 10.0.0.10" {
		t.Errorf("paused before %v, want the kubelet of 10.0.0.10 first", stepsOf(w.at))
	}
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
}

// atVersion sets the machine's static pods and kube-proxy (images), and its
// kubelet (kubelet), to the version v, kept and running.
func atVersion(c *cluster, addr, v string, images, kubelet bool) {
	m := c.m(addr)
	if images {
		for f, img := range map[string]string{"apiServer": "registry.k8s.io/kube-apiserver:", "controllerManager": "registry.k8s.io/kube-controller-manager:",
			"scheduler": "registry.k8s.io/kube-scheduler:", "kubeProxy": "registry.k8s.io/kube-proxy:"} {
			m.kc.active[f] = img + v
			m.kc.stored[f] = img + v
		}
	}
	if kubelet {
		m.kc.active["kubelet"] = "ghcr.io/siderolabs/kubelet:" + v
		m.kc.stored["kubelet"] = "ghcr.io/siderolabs/kubelet:" + v
	}
	m.kc.run(m, c.clock)
}

// A Kubernetes request in steps on two control planes, taken over while
// the second one waits between its static pods and its kubelet, the first
// done and the agent's new pod on a worker: no static pod is left to move
// first, and the run still pauses before that control plane's kubelet,
// with nothing tried, cordoned or reported moving before the resume.
func TestAKubernetesTakeoverWithNoStaticPodLeftPausesFirst(t *testing.T) {
	c := newKubeCluster(2, 1, k8sFrom)
	atVersion(c, "10.0.0.10", k8sTo, true, true)
	atVersion(c, "10.0.0.11", k8sTo, true, false)
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: k8sFrom, Started: c.now(), Ended: c.now()},
		{Machine: "10.0.0.11", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.1.10", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var moved []string
	tries, cordons := -1, -1
	w.onResume = func(n int) {
		if n != 1 {
			return
		}
		tries, cordons = len(c.tries()), len(c.written("cordon"))
		w.reps.mu.Lock()
		defer w.reps.mu.Unlock()
		for _, rep := range w.reps.all {
			for _, m := range rep.Machines {
				if m.Machine == "10.0.0.11" && m.State != SettingKubeProxy {
					moved = append(moved, m.Machine+" "+string(m.State))
				}
			}
		}
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "kubelet 10.0.0.11" {
		t.Errorf("paused before %v, want the kubelet of 10.0.0.11 first", stepsOf(w.at))
	}
	if len(moved) > 0 {
		t.Errorf("reported in another state before the first resume: %v", moved)
	}
	if tries != 0 || cordons != 0 {
		t.Errorf("before the first resume: %d tries, %d cordons", tries, cordons)
	}
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
}

// The released pause after the first worker, a Kubernetes request on two
// control planes, taken over after that pause was reached: the second
// control plane waits between its static pods and its kubelet, and the
// agent's new pod is on a worker or on the control plane already done.
// Nothing is tried or cordoned before the resume.
func TestAKubernetesTakeoverAfterTheFirstWorkerMovesNothingBeforeTheResume(t *testing.T) {
	for _, own := range []string{"10.0.1.11", "10.0.0.10"} {
		t.Run(own, func(t *testing.T) {
			c := newKubeCluster(2, 2, k8sFrom)
			atVersion(c, "10.0.0.10", k8sTo, true, true)
			atVersion(c, "10.0.0.11", k8sTo, true, false)
			atVersion(c, "10.0.1.10", k8sTo, false, true)
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			r.PauseAfterFirstWorker = true
			r.Last = []MachineStep{
				{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: k8sFrom, Started: c.now(), Ended: c.now()},
				{Machine: "10.0.0.11", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
				{Machine: "10.0.1.10", State: Done, FromVersion: k8sFrom, Started: c.now(), Ended: c.now()},
				{Machine: "10.0.1.11", State: Pending},
			}
			pauses, tries, cordons := 0, -1, -1
			ctl := Control{Resume: func(context.Context) error {
				if pauses == 0 {
					tries, cordons = len(c.tries()), len(c.written("cordon"))
				}
				pauses++
				return nil
			}}
			rep := kubeEngine(t, c, own).Run(context.Background(), r, ctl)
			if rep.End != "" {
				t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if pauses != 1 {
				t.Errorf("paused %d times, want once", pauses)
			}
			if tries != 0 || cordons != 0 {
				t.Errorf("before the resume: %d tries, %d cordons", tries, cordons)
			}
		})
	}
}

// A Kubernetes request on two control planes whose static pods were moved
// first, taken over while the first control plane is in its kubelet's step
// with its node cordoned by the run: that step goes on to its end and its
// node is given back, and in the step mode the run pauses after it, before
// the second control plane's kubelet.
func TestAKubernetesTakeoverInAKubeletStepEndsItBeforeAPause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  State
		pauses Pauses
	}{
		{"draining, in steps", Draining, PausesEachStep},
		{"draining, without steps", Draining, PausesAsAsked},
		{"upgradingKubelet, in steps", UpgradingKubelet, PausesEachStep},
		{"upgradingKubelet, without steps", UpgradingKubelet, PausesAsAsked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(2, 1, k8sFrom)
			atVersion(c, "10.0.0.10", k8sTo, true, false)
			atVersion(c, "10.0.0.11", k8sTo, true, false)
			c.cordoned["10.0.0.10"] = true
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			r.Pauses = tc.pauses
			r.Last = []MachineStep{
				{Machine: "10.0.0.10", ControlPlane: true, State: tc.state, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.0.10").uid(), FromVersion: k8sFrom, Started: c.now()},
				{Machine: "10.0.0.11", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
				{Machine: "10.0.1.10", State: Pending},
			}
			w := &pauseWatch{pauses: tc.pauses, c: c}
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, w.control())
			if rep.End != "" {
				t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if c.cordoned["10.0.0.10"] {
				t.Errorf("the node of 10.0.0.10 stays cordoned")
			}
			if len(w.held) > 0 {
				t.Errorf("a pause held: %v", w.held)
			}
			if tc.pauses == PausesEachStep && (len(w.at) == 0 || stepsOf(w.at)[0] != "kubelet 10.0.0.11") {
				t.Errorf("paused before %v, want the kubelet of 10.0.0.11 first", stepsOf(w.at))
			}
		})
	}
}

// A pause asked while the first worker's step runs, after the last report
// taken before that step ended (while it is checked, or once it is done),
// is seen at the next boundary: the run pauses before the next worker and
// before each after it, and the batch of two the request asks for is not
// begun.
func TestAPauseAskedLateInAStepIsSeenBeforeTheNext(t *testing.T) {
	for _, at := range []State{Checking, Done} {
		t.Run(string(at), func(t *testing.T) {
			c := newCluster(1, 4)
			r := req()
			r.BatchCount = 2
			w := &pauseWatch{pauses: PausesAsAsked, c: c}
			var mu sync.Mutex
			hub := PausesAsAsked
			ctl := w.control()
			ctl.Report = func(rep Report) {
				w.reps.add(rep)
				for _, m := range rep.Machines {
					if m.Machine == "10.0.1.10" && m.State == at {
						mu.Lock()
						hub = PausesEachStep
						mu.Unlock()
					}
				}
			}
			// The hub's word reaches the run only in the answer to a
			// report taken: Proceed and Taken.
			hear := func(context.Context) error {
				mu.Lock()
				p := hub
				mu.Unlock()
				w.set(p)
				return nil
			}
			ctl.Proceed, ctl.Taken = hear, hear
			rep := engine(t, c, "10.0.1.13").Run(context.Background(), r, ctl)
			if rep.End != "" {
				t.Fatalf("ended %q, %v", rep.End, states(rep))
			}
			eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.1.11", "machine 10.0.1.12", "machine 10.0.1.13"})
			if len(w.held) > 0 {
				t.Errorf("a pause held: %v", w.held)
			}
		})
	}
}

// The released pause after the first worker, which ended done with a
// cordon the run could not give back: the run does not pause with that
// node cordoned; it ends there, the next machine skipped.
func TestThePauseAfterTheFirstWorkerHoldsNoKeptCordon(t *testing.T) {
	c := newCluster(1, 3)
	for _, a := range []string{"10.0.0.10", "10.0.1.10"} {
		c.m(a).version = target
	}
	r := req()
	r.PauseAfterFirstWorker = true
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Done, Reason: ReasonCordonKept, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesAsAsked, c: c}
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	if len(w.at) != 0 {
		t.Errorf("paused before %v", stepsOf(w.at))
	}
	if rep.End == "" || states(rep)["10.0.1.11"] != "skipped/unexpected" {
		t.Errorf("ended %q, %v", rep.End, states(rep))
	}
	if n := len(c.written("install")); n != 0 {
		t.Errorf("%d installs", n)
	}
}

// A request in steps taken over from a report that says a worker was
// being cordoned (cordoning: the cordon's answer was not heard), with its
// node cordoned: the run cannot tell who cordoned it and leaves it so, and
// it never pauses with that node cordoned: the request ends at the next
// boundary instead, the next machine skipped. The same when the worker
// already runs the target.
func TestATakeoverFromCordoningNeverPausesWithTheNodeCordoned(t *testing.T) {
	for _, atTarget := range []bool{false, true} {
		t.Run(fmt.Sprintf("at the target %v", atTarget), func(t *testing.T) {
			c := newCluster(1, 3)
			c.m("10.0.0.10").version = target
			if atTarget {
				c.m("10.0.1.10").version = target
			}
			c.cordoned["10.0.1.10"] = true
			r := req()
			r.Pauses = PausesEachStep
			r.Last = []MachineStep{
				{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
				{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from, Started: c.now()},
				{Machine: "10.0.1.11", State: Pending},
				{Machine: "10.0.1.12", State: Pending},
			}
			w := &pauseWatch{pauses: PausesEachStep, c: c}
			rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
			if len(w.at) != 0 || len(w.held) != 0 {
				t.Errorf("paused before %v, holding %v", stepsOf(w.at), w.held)
			}
			got := states(rep)
			if rep.End == "" || got["10.0.1.11"] != "skipped/unexpected" {
				t.Errorf("ended %q, %v", rep.End, got)
			}
			if !c.cordoned["10.0.1.10"] {
				t.Errorf("the node of 10.0.1.10 was uncordoned")
			}
		})
	}
}

// A request paused after its first worker, with batches of three, is put
// in step mode while it waits: after the resume one worker goes, not a
// batch, and the run pauses before the next.
func TestStepModeAskedDuringThePauseAfterTheFirstWorkerTakesOneWorker(t *testing.T) {
	c := newCluster(1, 6)
	r := req()
	r.BatchCount = 3
	r.PauseAfterFirstWorker = true
	w := &pauseWatch{pauses: PausesAsAsked, c: c}
	var installs []int
	w.onResume = func(n int) {
		installs = append(installs, len(c.written("install")))
		if n == 1 {
			w.set(PausesEachStep)
		}
	}
	rep := engine(t, c, "10.0.1.15").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if len(installs) < 2 || installs[1]-installs[0] != 1 {
		t.Errorf("installs at each pause %v: after the resume more than one worker went before the next pause", installs)
	}
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
}

// A request in steps taken over while a worker drains, behind a control
// plane not begun (the earlier agent's own machine, kept for last); the
// new agent runs on another control plane. The worker found in its step
// runs to its end first, and the run pauses after it, before that control
// plane.
func TestATakeoverRunsAStepInFlightBeforeAMachineNotBegun(t *testing.T) {
	c := newCluster(3, 2)
	c.m("10.0.0.11").version = target
	c.m("10.0.0.12").version = target
	c.cordoned["10.0.1.10"] = true
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.11", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.0.12", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.1.10").uid(), FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := engine(t, c, "10.0.0.11").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "machine 10.0.0.10" {
		t.Errorf("paused before %v, want the control plane 10.0.0.10 first", stepsOf(w.at))
	}
	if len(w.held) > 0 || c.cordoned["10.0.1.10"] {
		t.Errorf("a pause held %v; cordoned %v", w.held, c.cordoned)
	}
}

// The same for Kubernetes: static pods first on three control planes,
// taken over while the second is in its kubelet's step, the first waiting
// between its two steps and the new agent on the third.
func TestAKubernetesTakeoverRunsAKubeletStepBeforeAWaitingControlPlane(t *testing.T) {
	c := newKubeCluster(3, 1, k8sFrom)
	for _, a := range []string{"10.0.0.10", "10.0.0.11", "10.0.0.12"} {
		atVersion(c, a, k8sTo, true, false)
	}
	c.cordoned["10.0.0.11"] = true
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.11", ControlPlane: true, State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.0.11").uid(), FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.0.12", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.1.10", State: Pending},
		{Machine: "10.0.0.10", ControlPlane: true, State: SettingKubeProxy, FromVersion: k8sFrom, Started: c.now()},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := kubeEngine(t, c, "10.0.0.12").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "kubelet 10.0.0.10" {
		t.Errorf("paused before %v, want the kubelet of 10.0.0.10 first", stepsOf(w.at))
	}
	if len(w.held) > 0 || c.cordoned["10.0.0.11"] {
		t.Errorf("a pause held %v; cordoned %v", w.held, c.cordoned)
	}
}

// A Kubernetes request in steps taken over while a control plane is in the
// second pass of its static pods (every API server moved, the new agent on
// the third): the step in flight ends first and the run then pauses before
// the second pass of the next one (that nothing of those left between the
// passes moves before it is TestAKubernetesTakeoverBetweenThePasses...).
func TestAKubernetesTakeoverEndsASecondPassStepBeforeItsFirstPause(t *testing.T) {
	c := newKubeCluster(3, 1, k8sFrom)
	for _, a := range []string{"10.0.0.10", "10.0.0.11", "10.0.0.12"} {
		m := c.m(a)
		m.kc.active["apiServer"] = "registry.k8s.io/kube-apiserver:" + k8sTo
		m.kc.stored["apiServer"] = "registry.k8s.io/kube-apiserver:" + k8sTo
		m.kc.run(m, c.clock)
	}
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: UpgradingAPIServer, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.0.11", ControlPlane: true, State: UpgradingControllerManager, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.1.10", State: Pending},
		{Machine: "10.0.0.12", ControlPlane: true, State: UpgradingAPIServer, FromVersion: k8sFrom, Started: c.now()},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := kubeEngine(t, c, "10.0.0.12").Run(context.Background(), r, w.control())
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "controlPlaneImages 10.0.0.10" {
		t.Errorf("paused before %v, want the second pass of 10.0.0.10 first", stepsOf(w.at))
	}
	if len(w.held) > 0 {
		t.Errorf("a pause held %v", w.held)
	}
	if got := c.tries(); len(got) < 3 || !slices.Equal(got[:3], []string{"10.0.0.11 controllerManager", "10.0.0.11 scheduler", "10.0.0.11 kubeProxy"}) {
		t.Errorf("tries %v, want the step in flight first", got)
	}
}

// A takeover of an earlier agent's order (one control plane whole at a
// time) left a control plane in its controller manager while the others'
// API servers run the version before: the second pass reads the API
// servers from the cluster and stops before any change.
func TestAKubernetesTakeoverOfTheEarlierOrderStopsBeforeAComponentPassesAnAPIServer(t *testing.T) {
	c := newKubeCluster(3, 1, "v1.36.5")
	setK8s(c, "10.0.0.11", "v1.37.3")
	m := c.m("10.0.0.11")
	for _, f := range []string{"controllerManager", "scheduler", "kubeProxy", "kubelet"} {
		m.kc.active[f] = strings.Replace(m.kc.active[f], "v1.37.3", "v1.36.5", 1)
		m.kc.stored[f] = m.kc.active[f]
	}
	m.kc.run(m, c.clock)
	r := kreq("v1.37.3")
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
		{Machine: "10.0.0.11", ControlPlane: true, State: UpgradingControllerManager, FromVersion: "v1.36.5", Started: c.now()},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End == "" {
		t.Fatalf("the run ended done: %v", states(rep))
	}
	if got := states(rep)["10.0.0.11"]; got != "failed/"+string(ReasonAPIServerBehind) {
		t.Errorf("10.0.0.11 ended %q, want failed/apiServerBehind", got)
	}
	if got := c.tries(); len(got) != 0 {
		t.Errorf("tries %v, want none", got)
	}
}

// A Kubernetes request in steps taken over between the two passes (the API
// servers of two control planes moved, the third not begun): the moved
// ones are only read again, nothing is tried and no machine moves before
// the run pauses before the third one's API server, then every API server
// is moved before any other component.
func TestAKubernetesTakeoverBetweenThePassesMovesNothingBeforeItsPause(t *testing.T) {
	c := newKubeCluster(3, 1, "v1.36.5")
	for _, a := range []string{"10.0.0.10", "10.0.0.11"} {
		m := c.m(a)
		m.kc.active["apiServer"] = "registry.k8s.io/kube-apiserver:v1.37.3"
		m.kc.stored["apiServer"] = "registry.k8s.io/kube-apiserver:v1.37.3"
		m.kc.run(m, c.clock)
	}
	r := kreq("v1.37.3")
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: UpgradingAPIServer, FromVersion: "v1.36.5", Started: c.now()},
		{Machine: "10.0.0.11", ControlPlane: true, State: UpgradingAPIServer, FromVersion: "v1.36.5", Started: c.now()},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	var tries []int
	w.onResume = func(int) { tries = append(tries, len(c.tries())) }
	// Every report before the first pause keeps the two control planes
	// where the hub's held pause has them.
	var moved []string
	ctl := w.control()
	ctl.Report = func(rep Report) {
		if len(w.at) == 0 && rep.Phase != PhasePaused {
			for _, m := range rep.Machines {
				if (m.Machine == "10.0.0.10" || m.Machine == "10.0.0.11") && m.State != UpgradingAPIServer {
					moved = append(moved, m.Machine+" "+string(m.State))
				}
			}
		}
		w.reps.add(rep)
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, ctl)
	if len(moved) > 0 {
		t.Errorf("reported moving before the pause: %v", moved)
	}
	if rep.End != "" {
		t.Fatalf("ended %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if len(w.at) == 0 || stepsOf(w.at)[0] != "controlPlaneImages 10.0.0.12" || len(tries) == 0 || tries[0] != 0 {
		t.Fatalf("paused before %v with tries %v, want the API server of 10.0.0.12 first and nothing tried", stepsOf(w.at), tries)
	}
	if len(w.held) > 0 {
		t.Errorf("a pause held %v", w.held)
	}
	got := c.tries()
	if len(got) == 0 || got[0] != "10.0.0.12 apiServer" {
		t.Fatalf("tries %v", got)
	}
	for _, s := range got[1:] {
		if strings.HasSuffix(s, " apiServer") {
			t.Fatalf("an API server moved after another component: %v", got)
		}
	}
}

// A takeover from cordoning: the step says so at every report up to the
// drain and its cordon (cordoning) and from the drain on (cordonKept), so that a second takeover
// made at any report of the step, also before the drain, never pauses with
// the node cordoned.
func TestAnUnknownCordonIsSaidKeptAcrossASecondTakeover(t *testing.T) {
	mk := func() *cluster {
		c := newCluster(1, 3)
		c.m("10.0.0.10").version = target
		c.cordoned["10.0.1.10"] = true
		return c
	}
	c := mk()
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	caught := map[State][]MachineStep{}
	for _, rep := range w.reps.all {
		for _, m := range rep.Machines {
			if m.Machine != "10.0.1.10" || caught[m.State] != nil {
				continue
			}
			caught[m.State] = append([]MachineStep(nil), rep.Machines...)
			want := ReasonCordonKept
			if m.State == Installing || m.State == Installed || m.State == Cordoned {
				want = ReasonCordoning
			}
			if m.Reason != want {
				t.Errorf("%s said %q, want %q", m.State, m.Reason, want)
			}
		}
	}
	for _, st := range []State{Installing, Installed, Draining, Done} {
		if caught[st] == nil {
			t.Fatalf("no %s report of the worker", st)
		}
	}
	for st, last := range caught {
		t.Run("taken over at "+string(st), func(t *testing.T) {
			c := mk()
			if st == Done {
				c.m("10.0.1.10").version = target
			}
			r := req()
			r.Pauses = PausesEachStep
			r.Last = last
			w := &pauseWatch{pauses: PausesEachStep, c: c}
			rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
			if len(w.at) > 0 || !c.cordoned["10.0.1.10"] {
				t.Errorf("paused before %v; cordoned %v", stepsOf(w.at), c.cordoned)
			}
			if rep.End == "" {
				t.Errorf("the run went on: %v", states(rep))
			}
		})
	}
}

// The same for a Kubernetes worker: up to its drain the step says
// cordoning (pulling its images), so that a takeover there never pauses
// with the node cordoned.
func TestAnUnknownCordonIsSaidBeforeTheDrainOfAKubernetesWorker(t *testing.T) {
	mk := func() *cluster {
		c := newKubeCluster(1, 3, k8sFrom)
		atVersion(c, "10.0.0.10", k8sTo, true, true)
		c.cordoned["10.0.1.10"] = true
		return c
	}
	kr := func() Request {
		r := kreq(k8sTo)
		r.Drain, r.DrainTimeout = true, 10*time.Minute
		r.Pauses = PausesEachStep
		return r
	}
	c := mk()
	r := kr()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: k8sFrom},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: k8sFrom, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	kubeEngine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	var pulling []MachineStep
	for _, rep := range w.reps.all {
		for _, m := range rep.Machines {
			if m.Machine == "10.0.1.10" && m.State == PullingImages && pulling == nil {
				pulling = append([]MachineStep(nil), rep.Machines...)
				if m.Reason != ReasonCordoning {
					t.Errorf("pullingImages said %q, want %q", m.Reason, ReasonCordoning)
				}
			}
		}
	}
	if pulling == nil {
		t.Fatal("no pullingImages report of the worker")
	}
	c = mk()
	r = kr()
	r.Last = pulling
	w = &pauseWatch{pauses: PausesEachStep, c: c}
	rep := kubeEngine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	if len(w.at) > 0 || !c.cordoned["10.0.1.10"] {
		t.Errorf("paused before %v; cordoned %v; states %v", stepsOf(w.at), c.cordoned, states(rep))
	}
}

// A takeover from cordoning whose node is now the only one that takes
// pods: the cordon is not asked again and not read; the step says it kept,
// and the run does not pause with it.
func TestAnUnknownCordonOnTheOnlyNodeIsSaidKept(t *testing.T) {
	c := newCluster(1, 3)
	c.m("10.0.0.10").version = target
	c.cordoned["10.0.1.10"] = true
	c.alone = map[string]bool{"10.0.1.10": true}
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	if len(w.at) > 0 {
		t.Errorf("paused before %v with the node of 10.0.1.10 cordoned", stepsOf(w.at))
	}
	if got := states(rep)["10.0.1.10"]; got != "done/"+string(ReasonCordonKept) {
		t.Errorf("the worker: %s", got)
	}
}

// As above, with the hub's word reaching the run only in the answer to a
// report taken (Proceed): after the resume the run waits for a report
// taken before it reads the word and sizes the batch.
func TestAfterAResumeTheWordIsReadFromAReportTaken(t *testing.T) {
	c := newCluster(1, 6)
	r := req()
	r.BatchCount = 3
	r.PauseAfterFirstWorker = true
	w := &pauseWatch{pauses: PausesAsAsked, c: c}
	var mu sync.Mutex
	hub := PausesAsAsked
	var installs []int
	w.onResume = func(n int) {
		installs = append(installs, len(c.written("install")))
		if n == 1 {
			mu.Lock()
			hub = PausesEachStep
			mu.Unlock()
		}
	}
	ctl := w.control()
	hear := func(context.Context) error {
		mu.Lock()
		p := hub
		mu.Unlock()
		w.set(p)
		return nil
	}
	ctl.Proceed, ctl.Taken = hear, hear
	rep := engine(t, c, "10.0.1.15").Run(context.Background(), r, ctl)
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if len(installs) < 2 || installs[1]-installs[0] != 1 {
		t.Errorf("installs at each pause %v: after the resume more than one worker went before the next pause", installs)
	}
}

// A request in steps taken over after its first step found the machine at
// the version already (alreadyAt, with an end time): that was a step, so
// the new session pauses before its first one. A machine the plan found
// at the version (no end time) is no step, and the run does not pause
// before its first.
func TestATakeoverAfterAStepFoundAtTheVersionPausesFirst(t *testing.T) {
	for _, step := range []bool{true, false} {
		t.Run(fmt.Sprintf("a step %v", step), func(t *testing.T) {
			c := newCluster(1, 3)
			c.m("10.0.0.10").version = target
			r := req()
			r.Pauses = PausesEachStep
			at := MachineStep{Machine: "10.0.0.10", ControlPlane: true, State: AlreadyAt, FromVersion: from}
			if step {
				at.Started, at.Ended = c.now(), c.now()
			}
			r.Last = []MachineStep{at,
				{Machine: "10.0.1.10", State: Pending},
				{Machine: "10.0.1.11", State: Pending},
				{Machine: "10.0.1.12", State: Pending},
			}
			w := &pauseWatch{pauses: PausesEachStep, c: c}
			rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
			if rep.End != "" {
				t.Fatalf("ended %q, %v", rep.End, states(rep))
			}
			first := len(w.at) > 0 && stepsOf(w.at)[0] == "machine 10.0.1.10"
			if first != step {
				t.Errorf("paused before %v", stepsOf(w.at))
			}
		})
	}
}

// A takeover whose first worker was left in its step, with a control
// plane (the earlier agent's own) not begun: the worker ends first, it is
// counted done, and the pause after the first worker comes once, before
// the control plane.
func TestAFirstWorkerInAStepAtATakeoverPausesBeforeTheControlPlane(t *testing.T) {
	c := newCluster(3, 2)
	c.m("10.0.0.11").version = target
	c.m("10.0.0.12").version = target
	c.cordoned["10.0.1.10"] = true
	r := req()
	r.PauseAfterFirstWorker = true
	r.Last = []MachineStep{
		{Machine: "10.0.0.11", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.0.12", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.1.10").uid(), FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
	}
	w := &pauseWatch{pauses: PausesAsAsked, c: c}
	rep := engine(t, c, "10.0.0.11").Run(context.Background(), r, w.control())
	if got := stepsOf(w.at); len(got) != 1 || got[0] != "machine 10.0.0.10" {
		t.Errorf("paused before %v, want once, before the control plane 10.0.0.10", got)
	}
	if rep.End != "" {
		t.Errorf("ended %q: %v", rep.End, states(rep))
	}
}

// The only node that takes pods, taken over from cordoning, then taken
// over again while it reboots: the second takeover reads cordonKept and
// does not pause with the node cordoned.
func TestAnUnknownCordonOnTheOnlyNodeCrossesASecondTakeover(t *testing.T) {
	mk := func() *cluster {
		c := newCluster(1, 3)
		c.m("10.0.0.10").version = target
		c.cordoned["10.0.1.10"] = true
		c.alone = map[string]bool{"10.0.1.10": true}
		return c
	}
	c := mk()
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from, Started: c.now()},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	var last []MachineStep
	for _, rep := range w.reps.all {
		for _, m := range rep.Machines {
			if m.Machine == "10.0.1.10" && m.State == Rebooting && last == nil {
				last = append([]MachineStep(nil), rep.Machines...)
				if m.Reason != ReasonCordonKept {
					t.Errorf("rebooting said %q, want %q", m.Reason, ReasonCordonKept)
				}
			}
		}
	}
	if last == nil {
		t.Fatal("no rebooting report of the worker")
	}
	c = mk()
	c.m("10.0.1.10").version = target
	c.m("10.0.1.10").boot = 2
	c.m("10.0.1.10").bootAt = c.now().Add(time.Second)
	r = req()
	r.Pauses = PausesEachStep
	r.Last = last
	w = &pauseWatch{pauses: PausesEachStep, c: c}
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, w.control())
	if len(w.at) > 0 || !c.cordoned["10.0.1.10"] {
		t.Errorf("paused before %v; cordoned %v; states %v", stepsOf(w.at), c.cordoned, states(rep))
	}
}

// At a takeover the agent's own machine, left in a step, goes first like
// any machine in flight: it ends its step, and the run pauses before each
// machine after it, control planes then workers, its cordon given back.
func TestATakeoverOfTheOwnMachineInAStepGoesFirst(t *testing.T) {
	c := newCluster(3, 1)
	c.cordoned["10.0.0.11"] = true
	r := req()
	r.Pauses = PausesEachStep
	r.Last = []MachineStep{
		{Machine: "10.0.0.11", ControlPlane: true, State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.0.11").uid(), FromVersion: from, Started: c.now()},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
	}
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	rep := engine(t, c, "10.0.0.11").Run(context.Background(), r, w.control())
	eq(t, "installs", c.written("install"), []string{"10.0.0.11", "10.0.0.10", "10.0.0.12", "10.0.1.10"})
	eq(t, "paused before", stepsOf(w.at), []string{"machine 10.0.0.10", "machine 10.0.0.12", "machine 10.0.1.10"})
	if len(w.held) > 0 {
		t.Errorf("a pause held: %v", w.held)
	}
	if rep.End != "" {
		t.Errorf("ended %q", rep.End)
	}
	for m, st := range states(rep) {
		if st != string(Done)+"/" {
			t.Errorf("%s: %s", m, st)
		}
	}
	if c.cordoned["10.0.0.11"] {
		t.Errorf("the own machine's node, cordoned by the request, was not given back")
	}
}
