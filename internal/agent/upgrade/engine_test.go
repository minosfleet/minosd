package upgrade

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"testing"
	"time"
)

// A whole run: control planes one at a time, the first worker alone, the
// workers in batches, the agent's own machine last; each machine installed
// by the verified digest, cordoned, drained, rebooted, checked and
// uncordoned, in that order.
func TestTheOrderOfARun(t *testing.T) {
	c := newCluster(3, 6)
	own := "10.0.1.11" // the second worker
	r := &reports{}
	rep := engine(t, c, own).Run(context.Background(), Request{ToVersion: target, Drain: true, DrainTimeout: time.Hour, BatchCount: 2}, Control{Report: r.add})
	if rep.End != "" || rep.Phase != PhaseEnded {
		t.Fatalf("the run ended %q (%v): %v", rep.End, rep.Phase, states(rep))
	}
	installs := c.written("install")
	if len(installs) != 9 {
		t.Fatalf("installs: %v", installs)
	}
	eq(t, "control planes, one at a time, first", installs[:3], []string{"10.0.0.10", "10.0.0.11", "10.0.0.12"})
	eq(t, "the first worker alone", installs[3:4], []string{"10.0.1.10"})
	// The batches of two go at once: their order inside a batch is not
	// fixed.
	b1, b2 := slices.Clone(installs[4:6]), slices.Clone(installs[6:8])
	sort.Strings(b1)
	sort.Strings(b2)
	eq(t, "the first batch", b1, []string{"10.0.1.12", "10.0.1.13"})
	eq(t, "the second batch", b2, []string{"10.0.1.14", "10.0.1.15"})
	eq(t, "the agent's own machine last", installs[8:], []string{own})
	// Each machine in order: pull, install, cordon, drain, reboot, uncordon.
	for _, m := range c.machines {
		var mine []string
		for _, w := range c.writes {
			if containsAddr(w, m.addr) {
				mine = append(mine, kindOf(w))
			}
		}
		eq(t, m.addr+"'s steps", mine, []string{"pull", "install", "cordon", "drain", "reboot", "uncordon"})
		if m.version != target {
			t.Errorf("%s runs %s", m.addr, m.version)
		}
	}
	// Only the verified digest is pulled and installed.
	for _, w := range c.writes {
		if k := kindOf(w); (k == "pull" || k == "install") && !regexp.MustCompile(`@`+regexp.QuoteMeta(digest)+`$`).MatchString(w) {
			t.Errorf("not by the verified digest: %s", w)
		}
		if k := kindOf(w); k == "pull" && !regexp.MustCompile(` factory\.talos\.dev/metal-installer/`+empty+`@`).MatchString(w) {
			t.Errorf("not the machine's own installer: %s", w)
		}
	}
	// The report: the run's order, each done, with its from-version and
	// the digest installed.
	var order []string
	for _, m := range rep.Machines {
		order = append(order, m.Machine)
		if m.State != Done || m.FromVersion != from || m.InstalledDigest != digest || m.Started.IsZero() || m.Ended.IsZero() {
			t.Errorf("%s: %+v", m.Machine, m)
		}
	}
	if order[len(order)-1] != own || order[0] != "10.0.0.10" {
		t.Errorf("the report's order: %v", order)
	}
	if c.resolves != 1 {
		t.Errorf("one installer resolved %d times", c.resolves)
	}
}

func kindOf(w string) string {
	k, _, _ := cut(w)
	return k
}

func containsAddr(w, addr string) bool {
	_, a, _ := cut(w)
	return a == addr
}

func cut(w string) (kind, addr, rest string) {
	parts := regexp.MustCompile(` `).Split(w, 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2]
}

// The agent's own machine goes last also when it is a control plane: after
// every worker.
func TestTheOwnControlPlaneGoesLast(t *testing.T) {
	c := newCluster(3, 2)
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if rep.End != "" {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.11", "10.0.0.12", "10.0.1.10", "10.0.1.11", "10.0.0.10"})
}

// A run limited to chosen machines changes no other; a machine at the
// target already is passed.
func TestChosenAndAlreadyAt(t *testing.T) {
	c := newCluster(3, 3)
	c.m("10.0.1.11").version = target
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), Request{ToVersion: target, Machines: []string{"10.0.0.11", "10.0.1.11", "10.0.1.12"}}, Control{})
	if rep.End != "" {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.11", "10.0.1.12"})
	got := states(rep)
	for addr, want := range map[string]string{"10.0.0.10": "notChosen/", "10.0.0.12": "notChosen/", "10.0.1.10": "notChosen/", "10.0.1.11": "alreadyAt/", "10.0.1.12": "done/", "10.0.0.11": "done/"} {
		if got[addr] != want {
			t.Errorf("%s: %s, want %s", addr, got[addr], want)
		}
	}
	// Without drain, no node is touched.
	if n := len(c.written("cordon")) + len(c.written("drain")) + len(c.written("uncordon")); n != 0 {
		t.Errorf("%d node writes without drain", n)
	}
}

// refused runs a request that must be refused before any machine changes,
// and holds the run to that: nothing written, the reason said, the
// machines skipped or as they were.
func refused(t *testing.T, c *cluster, r Request, own string, end End, why Reason, edit ...func(*Config)) Report {
	t.Helper()
	rep := engine(t, c, own, edit...).Run(context.Background(), r, Control{})
	if len(c.writes) != 0 {
		t.Errorf("written before a refusal: %v", c.writes)
	}
	if rep.End != end || rep.Refused != why {
		t.Errorf("ended %q, %q; want %q, %q (%v)", rep.End, rep.Refused, end, why, states(rep))
	}
	for _, m := range rep.Machines {
		switch m.State {
		case Skipped, NotChosen, AlreadyAt, Pending:
		default:
			t.Errorf("%s: %s in a refusal", m.Machine, m.State)
		}
	}
	return rep
}

// Every refusal of the plan, before any machine changes. The two rows of a
// target of 1.15 or later are asked of an agent Talos runs: of one in a
// Deployment, the form refuses them first (TestADeploymentIsNeverTakenTo115).
func TestTheRefusalsBeforeAnyChange(t *testing.T) {
	container := map[string]bool{"a target the machinery's tables do not know": true, "a target of a line not supported yet, which the machinery's tables know": true}
	for _, tc := range []struct {
		name  string
		setup func(c *cluster, r *Request)
		own   string
		end   End
		why   Reason
	}{
		{"a target the machinery's tables do not know", func(_ *cluster, r *Request) { r.ToVersion = "v1.16.0" }, "", EndPathRefused, ReasonPath},
		{"a target of a line not supported yet, which the machinery's tables know", func(_ *cluster, r *Request) { r.ToVersion = "v1.15.0" }, "", EndPathRefused, ReasonPath},
		{"a version two minors back with no lifecycle API", func(c *cluster, _ *Request) { c.m("10.0.1.11").version = "v1.11.6" }, "", EndPathRefused, ReasonTalosTooOld},
		{"a machine past the target", func(c *cluster, _ *Request) { c.m("10.0.1.11").version = "v1.14.100" }, "", EndPathRefused, ReasonNotNewer},
		{"an older target", func(_ *cluster, r *Request) { r.ToVersion = "v1.13.12" }, "", EndPathRefused, ReasonNotNewer},
		{"a Talos without the lifecycle API", func(c *cluster, r *Request) {
			for _, m := range c.machines {
				m.version = "v1.12.9"
			}
			r.ToVersion = "v1.13.13"
		}, "", EndPathRefused, ReasonTalosTooOld},
		{"a version that is not one", func(c *cluster, _ *Request) { c.m("10.0.1.11").version = "1.13" }, "", EndRefused, ReasonVersionUnknown},
		{"a kubelet the target does not support", func(c *cluster, _ *Request) { c.m("10.0.1.11").kubelet = "ghcr.io/siderolabs/kubelet:v1.31.4" }, "", EndPathRefused, ReasonK8sNotSupported},
		{"an API server the target does not support", func(c *cluster, _ *Request) { c.m("10.0.0.12").apiserver = "registry.k8s.io/kube-apiserver:v1.31.4" }, "", EndPathRefused, ReasonK8sNotSupported},
		{"a kubelet not read", func(c *cluster, _ *Request) { c.m("10.0.1.11").kubelet = "" }, "", EndRefused, ReasonK8sUnknown},
		{"two control planes", func(c *cluster, _ *Request) { c.machines = slices.Delete(c.machines, 2, 3) }, "", EndRefused, ReasonTwoCPs},
		{"no schematic", func(c *cluster, _ *Request) { c.m("10.0.1.11").src.Schematic = "" }, "", EndRefused, ReasonSchematic},
		{"another factory", func(c *cluster, _ *Request) { c.m("10.0.1.11").src.Factory = "https://factory.example.test" }, "", EndRefused, ReasonNotFactory},
		{"secure boot", func(c *cluster, _ *Request) { c.m("10.0.1.11").src.SecureBoot = true }, "", EndRefused, ReasonSecureBoot},
		{"a platform not of its form", func(c *cluster, _ *Request) { c.m("10.0.1.11").src.Platform = "../x" }, "", EndRefused, ReasonPlatform},
		{"the source not read", func(c *cluster, _ *Request) { c.m("10.0.1.11").sourceFails = true }, "", EndRefused, ReasonUnreachable},
		{"the registry not reached", func(c *cluster, _ *Request) { c.unreachable = true }, "", EndRefused, ReasonRegistry},
		{"no installer of the version", func(c *cluster, _ *Request) { c.notFound = true }, "", EndRefused, ReasonNoInstaller},
		{"a digest not of its form", func(c *cluster, _ *Request) { c.resolved = "sha256:ABC" }, "", EndRefused, ReasonRegistry},
		{"no signature", func(c *cluster, _ *Request) { c.noSig = true }, "", EndSignatureRefused, ReasonSigMissing},
		{"a signature refused", func(c *cluster, _ *Request) { c.refuse = "signerNotFactory" }, "", EndSignatureRefused, ReasonSigner},
		{"a signature of another digest", func(c *cluster, _ *Request) { c.bundles = [][]byte{[]byte("signed sha256:" + fmt.Sprintf("%064d", 0))} }, "", EndSignatureRefused, ReasonOtherDigest},
		{"a chosen machine not a member", func(_ *cluster, r *Request) { r.Machines = []string{"10.0.1.99"} }, "", EndRefused, ReasonChosenGone},
		{"the agent's machine not a member", nil, "10.9.9.9", EndRefused, ReasonOwnUnknown},
		{"a request not of its form", func(_ *cluster, r *Request) { r.BatchCount, r.BatchPercent = 2, 10 }, "", EndRefused, ReasonBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 3)
			r := req()
			if tc.setup != nil {
				tc.setup(c, &r)
			}
			own := tc.own
			if own == "" {
				own = "10.0.0.10"
			}
			var edit []func(*Config)
			if container[tc.name] {
				edit = append(edit, containerForm)
			}
			refused(t, c, r, own, tc.end, tc.why, edit...)
		})
	}
}

// A request on two control planes runs when it allows them.
func TestTwoControlPlanesWhenAllowed(t *testing.T) {
	c := newCluster(2, 1)
	r := req()
	r.AllowTwoControlPlanes = true
	if rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{}); rep.End != "" {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
}

// Of several signatures, one that passes is enough; the first refusal is
// said when none does.
func TestOneSignatureOfSeveralPasses(t *testing.T) {
	c := newCluster(1, 1)
	c.bundles = [][]byte{[]byte("not it"), []byte("signed " + digest)}
	if rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{}); rep.End != "" {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
}

// The etcd gate before a control plane: a learner, or a member without a
// leader, and the control plane is not begun; the run stops gateFailed.
func TestTheEtcdGate(t *testing.T) {
	for name, set := range map[string]func(m *fm){
		"a learner":            func(m *fm) { m.learner = true },
		"a member not healthy": func(m *fm) { m.etcdSick = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(3, 1)
			set(c.m("10.0.0.12"))
			rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
			if rep.End != EndGateFailed || len(c.writes) != 0 {
				t.Fatalf("ended %q, wrote %v", rep.End, c.writes)
			}
			if got := states(rep)["10.0.0.10"]; got != "skipped/etcdUnhealthy" {
				t.Errorf("the first control plane: %s", got)
			}
		})
	}
	// A member that falls ill after the first control plane stops the
	// second before anything of it is written.
	c := newCluster(3, 1)
	e := engine(t, c, "10.0.1.10")
	n := 0
	rep := e.Run(context.Background(), req(), Control{Proceed: func(context.Context) error {
		if n++; n == 2 {
			c.m("10.0.0.10").etcdSick = true
		}
		return nil
	}})
	if rep.End != EndGateFailed || states(rep)["10.0.0.11"] != "skipped/etcdUnhealthy" {
		t.Errorf("ended %q: %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10"})
}

// Before a batch of workers every control plane passes its gates.
func TestWorkersWaitForHealthyControlPlanes(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.0.10").sick = true
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if rep.End != EndGateFailed || len(c.writes) != 0 || states(rep)["10.0.1.10"] != "skipped/notHealthyBefore" {
		t.Errorf("ended %q, %v, wrote %v", rep.End, states(rep), c.writes)
	}
}

// Each failure of a machine's step: the machine's state and reason, the
// run's end, what was written of it, and the machines after it skipped.
func TestAMachinesFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		set    func(m *fm)
		state  string
		end    End
		writes []string
	}{
		{"the pull fails", func(m *fm) { m.pullFails = true }, "failed/pullFailed", EndMachineFailed, []string{"pull"}},
		{"the installer fails", func(m *fm) { m.installExit = 1 }, "failed/installFailed", EndMachineFailed, []string{"pull", "install"}},
		{"the installer's end is lost", func(m *fm) { m.installLost = true }, "failed/installNotAnswered", EndMachineFailed, []string{"pull", "install"}},
		// Given up before its reboot: the node the run cordoned is uncordoned again.
		{"the drain times out", func(m *fm) { m.drainTimeout = true }, "installedNotRebooted/drainBlocked", EndDrainBlocked, []string{"pull", "install", "cordon", "drain", "uncordon"}},
		{"the drain fails", func(m *fm) { m.drainFails = true }, "installedNotRebooted/drainFailed", EndMachineFailed, []string{"pull", "install", "cordon", "drain", "uncordon"}},
		// The first reason stays; the node stays cordoned, and the log says so.
		{"the drain fails and so does the uncordon", func(m *fm) { m.drainFails, m.uncordonFails = true, true }, "installedNotRebooted/drainFailed", EndMachineFailed, []string{"pull", "install", "cordon", "drain", "uncordon", "uncordon", "uncordon", "uncordon", "uncordon"}},
		{"the machine does not reboot", func(m *fm) { m.ignoresBoot = true }, "installedNotRebooted/rebootNotSeen", EndMachineFailed, []string{"pull", "install", "cordon", "drain", "reboot"}},
		{"the machine does not come back", func(m *fm) { m.neverBack = true }, "failed/machineNotBack", EndMachineFailed, []string{"pull", "install", "cordon", "drain", "reboot"}},
		{"Talos rolls the machine back", func(m *fm) { m.rollsBack = true }, "rolledBackByTalos/rolledBackByTalos", EndRolledBack, []string{"pull", "install", "cordon", "drain", "reboot"}},
		{"the gates fail after the boot", func(m *fm) { m.sickAfter = true }, "failed/gatesFailed", EndGateFailed, []string{"pull", "install", "cordon", "drain", "reboot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 3)
			tc.set(c.m("10.0.1.10"))
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
			got := states(rep)
			if got["10.0.1.10"] != tc.state || rep.End != tc.end {
				t.Errorf("the worker: %s, ended %q; want %s, %q", got["10.0.1.10"], rep.End, tc.state, tc.end)
			}
			var mine []string
			for _, w := range c.writes {
				if containsAddr(w, "10.0.1.10") {
					mine = append(mine, kindOf(w))
				}
			}
			eq(t, "its writes", mine, tc.writes)
			// The node of a machine that did not end done stays cordoned,
			// unless the run gave it back before the reboot.
			if c.cordoned["10.0.1.10"] != (slices.Contains(tc.writes, "cordon") && (!slices.Contains(tc.writes, "uncordon") || c.m("10.0.1.10").uncordonFails)) {
				t.Errorf("cordoned: %v", c.cordoned["10.0.1.10"])
			}
			for _, a := range []string{"10.0.1.11", "10.0.1.12", "10.0.0.10"} {
				if got[a] != "skipped/halted" {
					t.Errorf("%s after the failure: %s", a, got[a])
				}
			}
		})
	}
}

// A node cordoned before the run is drained and left cordoned.
func TestANodeCordonedBeforeStaysCordoned(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").cordonedYet = true
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{}); rep.End != "" {
		t.Fatalf("ended %q", rep.End)
	}
	eq(t, "uncordoned", c.written("uncordon"), []string{"10.0.0.10"})
}

// A stop asked through Proceed ends the run before the next machine: the
// machine on its way ends, the rest are skipped, the run ends canceled.
func TestAStopBetweenMachines(t *testing.T) {
	c := newCluster(3, 2)
	n := 0
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), req(), Control{Proceed: func(context.Context) error {
		if n++; n == 2 {
			return errors.New("stop")
		}
		return nil
	}})
	if rep.End != EndCanceled {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10"})
	got := states(rep)
	if got["10.0.0.10"] != "done/" || got["10.0.0.11"] != "skipped/canceled" || got["10.0.1.11"] != "skipped/canceled" {
		t.Errorf("states: %v", got)
	}
}

// A run called off from its context ends the same way.
func TestACallOff(t *testing.T) {
	c := newCluster(1, 2)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	rep := engine(t, c, "10.0.1.11").Run(ctx, req(), Control{Proceed: func(context.Context) error {
		if n++; n == 2 {
			cancel()
		}
		return nil
	}})
	if rep.End != EndCanceled || len(c.written("install")) != 1 {
		t.Errorf("ended %q, installs %v", rep.End, c.written("install"))
	}
}

// The pause after the first worker: the run says it is paused, waits for
// Resume, and goes on; a Resume that refuses ends it canceled.
func TestThePauseAfterTheFirstWorker(t *testing.T) {
	c := newCluster(1, 3)
	r := req()
	r.PauseAfterFirstWorker = true
	reps := &reports{}
	installsAtPause := -1
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
		installsAtPause = len(c.written("install"))
		return nil
	}})
	if rep.End != "" || installsAtPause != 2 {
		t.Fatalf("ended %q; installs at the pause %d", rep.End, installsAtPause)
	}
	ph := reps.phases()
	if !slices.Contains(ph, PhasePaused) || ph[len(ph)-1] != PhaseEnded {
		t.Errorf("phases %v", ph)
	}

	c = newCluster(1, 3)
	rep = engine(t, c, "10.0.1.12").Run(context.Background(), r, Control{Resume: func(context.Context) error { return errors.New("canceled") }})
	if rep.End != EndCanceled || len(c.written("install")) != 2 || states(rep)["10.0.1.11"] != "skipped/canceled" {
		t.Errorf("ended %q, installs %v, %v", rep.End, c.written("install"), states(rep))
	}
	// A resumed run does not pause again.
	c = newCluster(1, 3)
	r.Resumed = true
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{}); rep.End != "" {
		t.Errorf("a resumed run ended %q", rep.End)
	}
}

// A run taken over from another session goes on from each machine's last
// state: done is passed; rebooting is judged by its version (the target:
// its gates and its node; the old one: rolled back, and nothing more is
// done); installed, cordoned or draining is installed again and goes on.
func TestATakeover(t *testing.T) {
	c := newCluster(3, 2)
	c.m("10.0.0.10").version = target
	c.m("10.0.0.11").version = target // rebooted into the target before the takeover
	c.cordoned["10.0.0.11"] = true
	c.cordoned["10.0.0.12"] = true // cordoned by the session taken over
	began := c.clock.Add(-10 * time.Minute)
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.0.11", ControlPlane: true, State: Rebooting, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, Started: began, NodeUID: c.m("10.0.0.11").uid()},
		{Machine: "10.0.0.12", ControlPlane: true, State: Draining, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, NodeUID: c.m("10.0.0.12").uid()},
	}
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), r, Control{})
	if rep.End != "" {
		t.Fatalf("ended %q: %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.12", "10.0.1.10", "10.0.1.11"})
	eq(t, "reboots", c.written("reboot"), []string{"10.0.0.12", "10.0.1.10", "10.0.1.11"})
	// The node the session taken over cordoned is uncordoned, also the one
	// that cordons again and finds it so.
	for _, a := range []string{"10.0.0.11", "10.0.0.12"} {
		if c.cordoned[a] {
			t.Errorf("%s stays cordoned", a)
		}
	}

	// Rebooting, back on the old version, booted since the step began:
	// rolled back, nothing done.
	c = newCluster(3, 1)
	c.m("10.0.0.10").bootAt = c.clock.Add(-time.Minute)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Checking, FromVersion: from, Started: c.clock.Add(-10 * time.Minute)}}
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != EndRolledBack || len(c.writes) != 0 || states(rep)["10.0.0.10"] != "rolledBackByTalos/rolledBackByTalos" {
		t.Errorf("ended %q, wrote %v, %v", rep.End, c.writes, states(rep))
	}

	// Rebooting, on the old version, and no boot since the step began: the
	// reboot has not come; none in BootWait is a reboot not seen.
	c = newCluster(3, 1)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Rebooting, FromVersion: from, Started: c.clock.Add(-10 * time.Minute)}}
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != EndMachineFailed || len(c.writes) != 0 || states(rep)["10.0.0.10"] != "installedNotRebooted/rebootNotSeen" {
		t.Errorf("ended %q, wrote %v, %v", rep.End, c.writes, states(rep))
	}

	// A run that had ended on a machine ends so again, with nothing done.
	c = newCluster(3, 1)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: InstalledNotRebooted, Reason: ReasonDrainBlocked}}
	if rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{}); rep.End != EndDrainBlocked || len(c.writes) != 0 {
		t.Errorf("ended %q, wrote %v", rep.End, c.writes)
	}

	// A run taken over after its first worker pauses before the next one,
	// unless it was resumed.
	c = newCluster(1, 3)
	c.m("10.0.0.10").version, c.m("10.0.1.10").version = target, target
	r = req()
	r.PauseAfterFirstWorker = true
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done}, {Machine: "10.0.1.10", State: Done}}
	paused := false
	rep = engine(t, c, "10.0.1.12").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		paused = len(c.writes) == 0
		return nil
	}})
	if !paused || rep.End != "" {
		t.Errorf("paused before any write %v; ended %q", paused, rep.End)
	}

	// A refused takeover leaves no machine in a step: one the session
	// taken over left installed ends installed and not rebooted.
	c = newCluster(3, 1)
	c.unreachable = true
	r = req()
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Cordoned, FromVersion: from}}
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/halted" || rep.End != EndMachineFailed {
		t.Errorf("ended %q, the machine left cordoned: %s", rep.End, got)
	}

	// A refusal after machines were changed is not said as a refusal.
	c = newCluster(3, 1)
	c.m("10.0.0.10").version = target
	c.unreachable = true
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done}}
	if rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{}); rep.End != EndMachineFailed || rep.Refused != ReasonRegistry {
		t.Errorf("ended %q, %q", rep.End, rep.Refused)
	}
}

// One run at a time.
func TestOneRunAtATime(t *testing.T) {
	c := newCluster(1, 1)
	e := engine(t, c, "10.0.0.10")
	var inner Report
	rep := e.Run(context.Background(), req(), Control{Proceed: func(context.Context) error {
		if inner.Phase == 0 {
			inner = e.Run(context.Background(), req(), Control{})
		}
		return nil
	}})
	if inner.Refused != ReasonBusy || inner.End != EndRefused || rep.End != "" {
		t.Errorf("the second run: %q %q; the first ended %q", inner.Refused, inner.End, rep.End)
	}
}

// A machine on a build that is not a release is reported without a
// from-version: the hub takes only release versions.
func TestTheFromVersionIsAReleaseOrNothing(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").version = "v1.13.13-dirty"
	c.m("10.0.1.11").version = "v1.13.12-alpha.1-4-g1234abc"
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	for _, m := range rep.Machines {
		want := from
		if m.Machine != "10.0.0.10" {
			want = ""
		}
		if m.FromVersion != want {
			t.Errorf("%s: from %q, want %q", m.Machine, m.FromVersion, want)
		}
	}
	for _, v := range []string{"v1.13.13", "v1.14.0-beta.1", "v1.15.0-rc.0"} {
		if reportedVersion(v) != v {
			t.Errorf("%s not reported", v)
		}
	}
	for _, v := range []string{"v1.13.13-dirty", "1.13.13", "v1.13.1234", "v1.13.0-alpha.2-45-g1234abc", "v01.13.0"} {
		if reportedVersion(v) != "" {
			t.Errorf("%s reported", v)
		}
	}
}

// New refuses a configuration it cannot run with.
func TestNewRefusesAnIncompleteConfiguration(t *testing.T) {
	c := newCluster(1, 1)
	for name, edit := range map[string]func(*Config){
		"no nodes":             func(cfg *Config) { cfg.Nodes = nil },
		"no verifier":          func(cfg *Config) { cfg.Verifier = nil },
		"no registry":          func(cfg *Config) { cfg.Registry = nil },
		"no own":               func(cfg *Config) { cfg.Own = "" },
		"an own name":          func(cfg *Config) { cfg.Own = "node-1" },
		"no API servers' read": func(cfg *Config) { cfg.APIServer = nil },
	} {
		cfg := Config{Open: func(context.Context) (Talos, error) { return ft{c}, nil }, Nodes: fn{c}, Registry: fr{c}, Verifier: fv{c},
			APIAnswers: func(context.Context) error { return nil }, APIServer: fa{c}, Own: "10.0.0.10", Log: engine(t, c, "10.0.0.10").cfg.Log}
		edit(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// A call-off during the installer's pull ends the machine skipped and
// canceled, as one right after it: nothing of its boot changed.
func TestACallOffDuringThePullIsACancel(t *testing.T) {
	c := newCluster(1, 1)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c.onPull = stop
	rep := engine(t, c, "10.0.1.10").Run(ctx, req(), Control{})
	if got := states(rep)["10.0.0.10"]; got != "skipped/"+string(ReasonCanceled) {
		t.Errorf("the control plane called off in its pull: %s, want skipped/canceled (%v)", got, states(rep))
	}
	if len(c.written("install")) != 0 {
		t.Errorf("installed %v", c.written("install"))
	}
	if rep.End != EndCanceled || states(rep)["10.0.1.10"] != "skipped/"+string(ReasonHalted) {
		t.Errorf("ended %q, %v; want canceled with the worker halted", rep.End, states(rep))
	}
}

// A call-off during the cordon, after the install, ends the machine
// installedNotRebooted and canceled, not cordonFailed; nothing reboots.
func TestACallOffDuringTheCordonIsACancel(t *testing.T) {
	c := newCluster(1, 1)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c.onCordon = stop
	rep := engine(t, c, "10.0.1.10").Run(ctx, req(), Control{})
	if got := states(rep)["10.0.0.10"]; got != string(InstalledNotRebooted)+"/"+string(ReasonCanceled) {
		t.Errorf("the control plane called off in its cordon: %s (%v)", got, states(rep))
	}
	if rep.End != EndCanceled || len(c.written("reboot")) != 0 {
		t.Errorf("ended %q, reboots %v", rep.End, c.written("reboot"))
	}
}
