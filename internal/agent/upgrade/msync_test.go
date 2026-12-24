package upgrade

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// manifestsOf is a report's manifests step as "state/reason machine".
func manifestsOf(rep Report) string {
	if rep.Manifests == nil {
		return "none"
	}
	return string(rep.Manifests.State) + "/" + string(rep.Manifests.Reason) + " " + rep.Manifests.Machine
}

// A Kubernetes upgrade ends with the manifests sync, read from a control
// plane on the target, once every machine is done: no report shows the
// sync begun while a machine was not done, and the sync's states are on
// the contract's list.
func TestAKubernetesUpgradeEndsWithTheManifestsSync(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	var reps reports
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{Report: reps.add})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v, %s", rep.End, rep.Refused, states(rep), manifestsOf(rep))
	}
	eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo})
	if got := manifestsOf(rep); got != "done/ 10.0.0.10" {
		t.Errorf("manifests %s", got)
	}
	if rep.Manifests.Started.IsZero() || rep.Manifests.Ended.Before(rep.Manifests.Started) {
		t.Errorf("times %v %v", rep.Manifests.Started, rep.Manifests.Ended)
	}
	// The check before any machine runs also on a patch step: it holds
	// the manifests to what the sync applies (the pre-checks of a minor
	// step are Check's to skip, by the versions it is given).
	eq(t, "checks", c.checks, []string{k8sFrom + "->" + k8sTo + " 1+1"})
	syncing := false
	for _, rp := range reps.all {
		if rp.Manifests == nil {
			t.Fatal("a report of a Kubernetes upgrade without its manifests step")
		}
		found := false
		for _, s := range ManifestsStates {
			found = found || s == rp.Manifests.State
		}
		if !found {
			t.Errorf("manifests state %q is not on the list", rp.Manifests.State)
		}
		if rp.Manifests.State == SyncingManifests {
			syncing = true
			for _, m := range rp.Machines {
				if m.State != Done {
					t.Errorf("the sync began with %s %s", m.Machine, m.State)
				}
			}
		}
	}
	if !syncing {
		t.Error("no report said syncingManifests")
	}
}

// A Talos upgrade has no manifests step.
func TestATalosUpgradeHasNoManifestsStep(t *testing.T) {
	c := newCluster(1, 1)
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
	if rep.End != "" || rep.Manifests != nil {
		t.Fatalf("end %q, manifests %s", rep.End, manifestsOf(rep))
	}
}

// A sync that fails ends the request manifestsSyncFailed with its word;
// the machines stay done.
func TestASyncThatFailsEndsTheRequest(t *testing.T) {
	for _, why := range []Reason{ReasonManifestsNotApplied, ReasonManifestsNotReady, ReasonManifestsOutside} {
		t.Run(string(why), func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			c.syncWord = why
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != EndManifests || rep.Refused != "" {
				t.Fatalf("end %q (%q)", rep.End, rep.Refused)
			}
			if got := manifestsOf(rep); got != "failed/"+string(why)+" 10.0.0.10" {
				t.Errorf("manifests %s", got)
			}
			for _, m := range rep.Machines {
				if m.State != Done {
					t.Errorf("%s %s", m.Machine, m.State)
				}
			}
			eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo})
		})
	}
}

// A control plane that renders kube-proxy at another version, or whose
// Manifests cannot be read, applied nothing: the next control plane is
// read. A control plane not on the target is not read at all.
func TestTheSyncTakesTheNextControlPlaneOnTarget(t *testing.T) {
	c := newKubeCluster(3, 1, k8sFrom)
	c.syncWords = map[string]Reason{"10.0.0.10": ReasonProxyNotOnTarget, "10.0.0.11": ReasonManifestsUnread}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q, %s", rep.End, manifestsOf(rep))
	}
	eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo, "10.0.0.11 " + k8sTo, "10.0.0.12 " + k8sTo})
	if got := manifestsOf(rep); got != "done/ 10.0.0.12" {
		t.Errorf("manifests %s", got)
	}
	// Each sync holds the rendering it applies to every control plane's,
	// and is told the cluster's size: its bound grows with it.
	if fmt.Sprint(c.syncCPs) != "[3 3 3]" || fmt.Sprint(c.syncNodes) != "[4 4 4]" {
		t.Errorf("control planes given to each sync: %v, members %v, want every one", c.syncCPs, c.syncNodes)
	}
	// Within 5 seconds: one member fewer is 15 seconds less.
	if want := DefaultSyncTimeout + 4*DefaultSyncPerNode; c.syncBound > want || c.syncBound < want-5*time.Second {
		t.Errorf("the sync's bound %s, want %s", c.syncBound, want)
	}
	// Two control planes that render different objects: the sync stops
	// there; another control plane's rendering is not tried.
	c = newKubeCluster(3, 1, k8sFrom)
	c.syncWords = map[string]Reason{"10.0.0.10": ReasonManifestsDiffer}
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndManifests || manifestsOf(rep) != "failed/manifestsDiffer 10.0.0.10" {
		t.Errorf("control planes that differ: end %q, %s", rep.End, manifestsOf(rep))
	}
	eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo})

	c = newKubeCluster(2, 1, k8sTo)
	c.syncWords = map[string]Reason{"10.0.0.10": ReasonProxyNotOnTarget}
	// The second control plane's scheduler is not on the target: it is
	// not read, and nothing is left to sync from.
	c.m("10.0.0.11").kc.active["scheduler"] = "registry.k8s.io/kube-scheduler:" + k8sFrom
	c.m("10.0.0.11").kc.stored["scheduler"] = "registry.k8s.io/kube-scheduler:" + k8sFrom
	c.m("10.0.0.11").kc.run(c.m("10.0.0.11"), c.clock)
	r := kreq(k8sTo)
	r.Machines = []string{"10.0.1.10"}
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != EndRefused || rep.Refused != ReasonCPsFirst {
		// The plan refuses a control plane left out off the target first.
		t.Fatalf("end %q (%q)", rep.End, rep.Refused)
	}
	if len(c.syncs) != 0 {
		t.Errorf("a refused request synced: %v", c.syncs)
	}
}

// No control plane on the target, read right before the sync: nothing is
// synced and the request ends manifestsSyncFailed.
func TestNoControlPlaneOnTargetSyncsNothing(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	back := func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if w := c.m("10.0.1.10"); w.kc.active["kubelet"] == "ghcr.io/siderolabs/kubelet:"+k8sTo {
			// The control plane's kubelet went back by hand after its step.
			cp := c.m("10.0.0.10")
			cp.kc.active["kubelet"] = "ghcr.io/siderolabs/kubelet:" + k8sFrom
			cp.kc.stored["kubelet"] = cp.kc.active["kubelet"]
			cp.kc.run(cp, c.clock)
		}
		return nil
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{Proceed: back})
	if rep.End != EndManifests || manifestsOf(rep) != "failed/noControlPlaneOnTarget " {
		t.Fatalf("end %q, %s, %v", rep.End, manifestsOf(rep), states(rep))
	}
	if len(c.syncs) != 0 {
		t.Errorf("synced %v", c.syncs)
	}
}

// A machine that does not end done ends the run before the sync: the
// sync is skipped, never begun.
func TestNoSyncAfterAMachineFailed(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").kc.applyRefused = true
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End == "" || rep.End == EndManifests {
		t.Fatalf("end %q", rep.End)
	}
	if got := manifestsOf(rep); got != "skipped/halted " {
		t.Errorf("manifests %s", got)
	}
	if len(c.syncs) != 0 {
		t.Errorf("synced %v", c.syncs)
	}
}

// Every machine at the version already: the sync still runs, as
// talosctl upgrade-k8s syncs whatever its other steps found.
func TestASyncAlsoWhenEveryMachineIsAtTheVersion(t *testing.T) {
	c := newKubeCluster(1, 1, k8sTo)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || manifestsOf(rep) != "done/ 10.0.0.10" {
		t.Fatalf("end %q, %s, %v", rep.End, manifestsOf(rep), states(rep))
	}
	if len(c.tries()) != 0 {
		t.Errorf("tries %v", c.tries())
	}
}

// A call-off at the boundary before the sync skips it: the request ends
// canceled, with every machine done.
func TestACallOffBeforeTheSyncSkipsIt(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	stop := func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.m("10.0.1.10").kc.active["kubelet"] == "ghcr.io/siderolabs/kubelet:"+k8sTo {
			return errors.New("stop")
		}
		return nil
	}
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{Proceed: stop})
	if rep.End != EndCanceled || manifestsOf(rep) != "skipped/canceled " {
		t.Fatalf("end %q, %s, %v", rep.End, manifestsOf(rep), states(rep))
	}
	if len(c.syncs) != 0 {
		t.Errorf("synced %v", c.syncs)
	}
}

// The fence ended before the sync: it is not begun.
func TestNoSyncAfterTheFence(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	// The fence ends once a report says every machine done.
	var mu sync.Mutex
	dead := false
	report := func(r Report) {
		done := len(r.Machines) > 0
		for _, m := range r.Machines {
			done = done && m.State == Done
		}
		mu.Lock()
		dead = dead || done
		mu.Unlock()
	}
	live := func() bool { mu.Lock(); defer mu.Unlock(); return !dead }
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{Live: live, Report: report})
	if rep.End != EndManifests || manifestsOf(rep) != "skipped/halted " {
		t.Fatalf("end %q, %s, %v", rep.End, manifestsOf(rep), states(rep))
	}
	if len(c.syncs) != 0 {
		t.Errorf("synced %v", c.syncs)
	}
}

// A sync begun runs to its end whatever a call-off says: its context is
// the run's to-the-end one, not the call-off's.
func TestABegunSyncIsNotCalledOff(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Manifests = callOffInSync{fms{c}, cancel}
	})
	rep := e.Run(ctx, kreq(k8sTo), Control{})
	if rep.End != "" || manifestsOf(rep) != "done/ 10.0.0.10" {
		t.Fatalf("end %q, %s", rep.End, manifestsOf(rep))
	}
}

type callOffInSync struct {
	fms
	cancel func()
}

func (f callOffInSync) Sync(ctx context.Context, node, target string, cps []string, nodes int, proxies []string) Reason {
	f.cancel()
	return f.fms.Sync(ctx, node, target, cps, nodes, proxies)
}

// In the step mode the run pauses before the sync as before a step, and
// names the manifests; nothing is synced before the resume. The pause
// after the first worker is not a pause before the sync.
func TestTheStepModePausesBeforeTheSync(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := &pauseWatch{pauses: PausesEachStep, c: c}
	synced := -1
	w.onResume = func(int) {
		if synced < 0 && len(w.at) > 0 && w.at[len(w.at)-1].Part == PartManifests {
			c.mu.Lock()
			synced = len(c.syncs)
			c.mu.Unlock()
		}
	}
	r := kreq(k8sTo)
	r.Pauses = PausesEachStep
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, w.control())
	if rep.End != "" || manifestsOf(rep) != "done/ 10.0.0.10" {
		t.Fatalf("end %q, %s", rep.End, manifestsOf(rep))
	}
	if len(w.at) == 0 || w.at[len(w.at)-1] != (Step{Machine: "10.0.0.10", Part: PartManifests}) {
		t.Fatalf("pauses %v", w.at)
	}
	if synced != 0 {
		t.Errorf("%d syncs before the resume", synced)
	}
	for _, h := range w.held {
		t.Error(h)
	}

	c = newKubeCluster(1, 1, k8sFrom)
	r = kreq(k8sTo)
	r.PauseAfterFirstWorker = true
	resumes := 0
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{Resume: func(context.Context) error { resumes++; return nil }})
	if rep.End != "" || resumes != 0 {
		t.Fatalf("end %q, %d pauses on a cluster whose only worker is the agent's", rep.End, resumes)
	}
}

// A takeover of a request whose every machine is done runs the sync again:
// it is idempotent, and the session taken over may have stopped in it.
func TestATakeoverRunsTheSyncAgain(t *testing.T) {
	c := newKubeCluster(1, 1, k8sTo)
	r := kreq(k8sTo)
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, Started: at, Ended: at},
		{Machine: "10.0.1.10", State: Done, Started: at, Ended: at},
	}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != "" || manifestsOf(rep) != "done/ 10.0.0.10" {
		t.Fatalf("end %q, %s, %v", rep.End, manifestsOf(rep), states(rep))
	}
	eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo})
}

// The check runs once, on every member, before any machine changes; a
// failed one refuses the request with its word. One that could not read is
// run again first, for up to ReadRetry.
func TestTheMinorStepRunsThePreChecks(t *testing.T) {
	for _, why := range []Reason{"", ReasonRemovedFlags, ReasonRemovedKubeletFlags, ReasonRemovedAPIs, ReasonPreCheckUnread, ReasonPath,
		ReasonManifestsOutside, ReasonManifestsUnread} {
		t.Run("word "+string(why), func(t *testing.T) {
			c := newKubeCluster(1, 2, "v1.36.5")
			c.checkWord = why
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			times := 1
			if why == ReasonPreCheckUnread || why == ReasonManifestsUnread {
				times = int(DefaultReadRetry / DefaultPoll)
			}
			eq(t, "checks", c.checks, slices.Repeat([]string{"v1.36.5->" + k8sTo + " 1+2"}, times))
			if why == "" {
				if rep.End != "" {
					t.Fatalf("end %q (%q)", rep.End, rep.Refused)
				}
				return
			}
			if rep.End != endOf(why) || !rep.End.refusal() || rep.Refused != why {
				t.Fatalf("end %q (%q)", rep.End, rep.Refused)
			}
			if len(c.tries()) != 0 || len(c.syncs) != 0 {
				t.Errorf("tries %v, syncs %v", c.tries(), c.syncs)
			}
			if got := manifestsOf(rep); got != "skipped/halted " {
				t.Errorf("manifests %s", got)
			}
		})
	}
}

// A member on a Talos line before 1.13 refuses a Kubernetes upgrade before
// any machine changes: the sync applies server-side from 1.13 on.
func TestAKubernetesUpgradeNeedsTalos113(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").version = "v1.12.9"
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndPathRefused || rep.Refused != ReasonTalosTooOld {
		t.Fatalf("end %q (%q)", rep.End, rep.Refused)
	}
	if len(c.tries()) != 0 || len(c.syncs) != 0 || len(c.checks) != 0 {
		t.Errorf("tries %v, syncs %v, checks %v", c.tries(), c.syncs, c.checks)
	}
}

// An engine without Manifests refuses a Kubernetes upgrade before any
// machine changes.
func TestNoManifestsNoKubernetesUpgrade(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	rep := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Manifests = nil }).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonBadRequest || len(c.tries()) != 0 {
		t.Fatalf("end %q (%q), tries %v", rep.End, rep.Refused, c.tries())
	}
}

// The check before any machine is bounded as reads are, by the cluster's
// size: a control plane or a pre-check that does not answer refuses the
// request in that time and changes nothing.
func TestTheCheckBeforeTheRunIsBounded(t *testing.T) {
	c := newKubeCluster(3, 2, k8sFrom)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q)", rep.End, rep.Refused)
	}
	// Three control planes, five members, two more reads: ten reads.
	if want := 10 * DefaultReadTimeout; c.checkBound <= want-time.Second || c.checkBound > want {
		t.Errorf("the check was given %v, want %v", c.checkBound, want)
	}

	c = newKubeCluster(1, 1, k8sFrom)
	e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.ReadTimeout = 20 * time.Millisecond
		cfg.Manifests = hangingCheck{fms{c}}
	})
	done := make(chan Report, 1)
	go func() { done <- e.Run(context.Background(), kreq(k8sTo), Control{}) }()
	select {
	case rep := <-done:
		if rep.End != EndRefused || rep.Refused != ReasonManifestsUnread {
			t.Errorf("end %q (%q)", rep.End, rep.Refused)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a check that does not answer held the run")
	}
	if len(c.syncs) != 0 {
		t.Errorf("synced %v", c.syncs)
	}
}

type hangingCheck struct{ fms }

func (hangingCheck) Check(ctx context.Context, _ PreCheck) ([]Finding, Reason) {
	<-ctx.Done()
	return nil, ReasonManifestsUnread
}

// A sync begun ends with the fence: its context is the run's to-the-end
// one, which the fence ends, so a sync waiting on Kubernetes stops there
// and the step ends failed.
func TestTheFenceEndsABegunSync(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	fence, lose := context.WithCancel(context.Background())
	defer lose()
	ended := make(chan bool, 1)
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Manifests = fenceInSync{fms{c}, lose, ended}
	})
	done := make(chan Report, 1)
	go func() { done <- e.Run(fence, kreq(k8sTo), Control{Fence: fence}) }()
	select {
	case rep := <-done:
		select {
		case ok := <-ended:
			if !ok {
				t.Error("the sync's context did not end with the fence")
			}
		default:
			t.Fatalf("the run ended before its sync: end %q, %v", rep.End, states(rep))
		}
		if manifestsOf(rep) != "failed/manifestsNotApplied 10.0.0.10" {
			t.Errorf("end %q, %s", rep.End, manifestsOf(rep))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fence did not end the sync")
	}
}

type fenceInSync struct {
	fms
	lose  func()
	ended chan bool
}

func (f fenceInSync) Sync(ctx context.Context, node, target string, cps []string, nodes int, _ []string) Reason {
	f.lose()
	select {
	case <-ctx.Done():
		f.ended <- true
		return ReasonManifestsNotApplied
	case <-time.After(5 * time.Second):
		f.ended <- false
		return ""
	}
}

// A request that leaves a control plane out is refused before any machine
// unless that control plane is at the target in every field the request
// would move, kube-proxy's too: only a control plane's image step brings
// its kube-proxy field to the target, and the sync at the end reads it.
// Without the refusal a request of the workers alone would change them
// and then end proxyNotOnTarget.
func TestARequestWithoutTheControlPlanesNeedsTheirKubeProxyOnTarget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proxy string
		want  End
	}{
		{"kube-proxy not set", "", EndRefused},
		{"kube-proxy at the earlier version", "registry.k8s.io/kube-proxy:" + k8sFrom, EndRefused},
		{"kube-proxy at the target", "registry.k8s.io/kube-proxy:" + k8sTo, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setK8s(c, "10.0.0.10", k8sTo)
			setField(c, "10.0.0.10", "kubeProxy", tc.proxy)
			r := kreq(k8sTo)
			r.Machines = []string{"10.0.1.10"}
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != tc.want {
				t.Fatalf("end %q (%q), %v, %s", rep.End, rep.Refused, states(rep), manifestsOf(rep))
			}
			if tc.want == EndRefused {
				if rep.Refused != ReasonCPsFirst {
					t.Errorf("refused %q, want %q", rep.Refused, ReasonCPsFirst)
				}
				if len(c.tries()) != 0 || len(c.syncs) != 0 {
					t.Errorf("a refused request changed: tries %v, syncs %v", c.tries(), c.syncs)
				}
				return
			}
			eq(t, "tries", c.tries(), []string{"10.0.1.10 kubelet"})
			eq(t, "syncs", c.syncs, []string{"10.0.0.10 " + k8sTo})
		})
	}
}
