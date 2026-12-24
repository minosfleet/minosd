package apply

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// outcome is a report as "host state reason" lines in the report's order.
func outcome(c *cluster, r Report) []string {
	var out []string
	for _, m := range r.Machines {
		out = append(out, strings.TrimSpace(c.nodes[m.Machine].hostname+" "+string(m.State)+" "+string(m.Reason)))
	}
	return out
}

func wantOutcome(t *testing.T, c *cluster, r Report, want ...string) {
	t.Helper()
	if r.Refused != "" {
		t.Fatalf("the rollout was refused: %s", r.Refused)
	}
	if got := outcome(c, r); !slices.Equal(got, want) {
		t.Errorf("the rollout ended\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func wantApplies(t *testing.T, c *cluster, want ...string) {
	t.Helper()
	var got []string
	for _, a := range c.applies {
		addr, mode, _ := strings.Cut(a, " ")
		got = append(got, c.nodes[addr].hostname+" "+mode)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the applies were\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func run(t *testing.T, c *cluster, line string) (Report, *events) {
	t.Helper()
	ev := &events{}
	return c.engine(t, ev, nil).run(context.Background(), labels[line]), ev
}

// Control planes first, then workers, each one at a time: tried, gated,
// kept, read back.
func TestARolloutGoesControlPlanesFirstOneAtATime(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "worker", "cp", "worker", "cp")
			r, ev := run(t, c, line)
			wantOutcome(t, c, r, "cp-b confirmed", "cp-d confirmed", "worker-a confirmed", "worker-c confirmed")
			wantApplies(t, c, "cp-b try", "cp-b no-reboot", "cp-d try", "cp-d no-reboot",
				"worker-a try", "worker-a no-reboot", "worker-c try", "worker-c no-reboot")
			for _, n := range c.nodes {
				if !sameConfig(n.stored, n.active) || sameConfig(n.stored, genConfig(t, line, n.cp)) {
					t.Errorf("%s does not keep the new configuration", n.hostname)
				}
				if _, why := buildText(t, line, n.stored, n.tag, labels[line], nil); why != ReasonNoChange {
					t.Errorf("%s does not meet the intent afterwards: %s", n.hostname, why)
				}
			}
			var steps []string
			for _, s := range ev.steps {
				steps = append(steps, c.nodes[s.Machine].hostname+" "+string(s.State))
			}
			want := []string{"cp-b applying", "cp-b confirmed", "cp-d applying", "cp-d confirmed",
				"worker-a applying", "worker-a confirmed", "worker-c applying", "worker-c confirmed"}
			if !slices.Equal(steps, want) {
				t.Errorf("the Events were %v, want %v", steps, want)
			}
		})
	}
}

// A machine whose gates fail is not kept: Talos takes the TRY back, the
// engine sees it back and stops; the machines after it are not touched.
func TestAGateThatFailsRollsBackAndHalts(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	c.byHost("worker-b").sickAfterTry = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack gatesFailed", "worker-c skipped halted")
	wantApplies(t, c, "cp-a try", "cp-a no-reboot", "worker-b try")
	if n := c.byHost("worker-b"); !sameConfig(n.active, genConfig(t, "1.13", false)) {
		t.Error("worker-b does not hold its configuration from before")
	}
}

// A machine cut off by what was tried does not answer the gates; the
// engine reads until the window has taken it back.
func TestAMachineCutOffComesBackByItsWindow(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	c.byHost("worker-b").deafAfterTry = true
	r, _ := run(t, c, "1.14")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack gatesFailed")
	if got := c.clock.Now().Sub(c.tried); got < DefaultWindow || got > DefaultWindow+DefaultRollbackWait {
		t.Errorf("the engine saw the rollback %s after the TRY", got)
	}
}

// A TRY that is not taken back is not called rolled back.
func TestARollbackThatIsNotSeenFails(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-a")
	n.sickAfterTry, n.noRollback = true, true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a failed rollbackNotSeen", "worker-b skipped halted")
}

// A control plane passes only with etcd healthy on every member.
func TestAControlPlaneWithoutAllEtcdMembersRollsBack(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b confirmed")

	c = newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-a").etcdMissing = true
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a refused notHealthyBefore", "cp-b skipped halted")
	wantApplies(t, c)
}

// A machine that is not healthy before is not touched.
func TestAMachineThatIsNotHealthyIsNotTouched(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	c.byHost("worker-b").sickBefore = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b refused notHealthyBefore")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot")
}

// Gates that pass too late leave no time to keep the TRY: it is not kept.
func TestGatesThatPassTooLateKeepNothing(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").healthyAfter = DefaultWindow - DefaultMargin
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack gatesFailed")
	wantApplies(t, c, "worker-a try")

	// Passing in time, after a while, is enough.
	c = newCluster(t, "1.13", "worker")
	c.byHost("worker-a").healthyAfter = 40 * 1e9
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed")
}

// "Locked" is asked again a bounded number of times.
func TestALockedMachineIsAskedAgainAFewTimes(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").lockAnswers = DefaultLockRetries
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed")
	wantApplies(t, c, "worker-a try", "worker-a try", "worker-a try", "worker-a try", "worker-a no-reboot")

	c = newCluster(t, "1.13", "worker", "worker")
	c.byHost("worker-a").lockAnswers = DefaultLockRetries + 1
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused applyLocked", "worker-b skipped halted")
	wantApplies(t, c, "worker-a try", "worker-a try", "worker-a try", "worker-a try")
}

// A configuration that changed between its read and the apply is not
// overwritten.
func TestAConfigurationChangedSinceItWasPatchedIsLeft(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	// Read 1 plans, read 2 is the base of the patch, read 3 the read
	// right before the apply.
	c.byHost("worker-a").changeOnRead = 3
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused changedSincePatched")
	wantApplies(t, c)
}

// Another's write after the confirmation is seen in the read-back.
func TestAWriteOfAnotherAfterTheConfirmationIsSeen(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	// Reads: plan, base, again, before the confirmation, read-back.
	c.byHost("worker-a").overwriteRead = 5
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a failed overwritten")
}

// Talos refusing the TRY leaves the machine as it was.
func TestATryTalosRefusesChangesNothing(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-a")
	n.applyErr, n.applyErrMode = ErrApply, ModeTry
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused talosRefused", "worker-b skipped halted")

	// An answer lost after Talos took the TRY: the window decides.
	c = newCluster(t, "1.13", "worker")
	n = c.byHost("worker-a")
	n.applyErr, n.applyErrMode, n.appliedAnyway = ErrApply, ModeTry, true
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack answerLost")
}

// A confirmation that fails lets the TRY run out.
func TestAConfirmationThatFailsRollsBack(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.applyErr, n.applyErrMode = ErrApply, ModeNoReboot
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack confirmFailed")

	// Kept by Talos though its answer was lost: the engine cannot say.
	c = newCluster(t, "1.13", "worker")
	n = c.byHost("worker-a")
	n.applyErr, n.applyErrMode, n.appliedAnyway = ErrApply, ModeNoReboot, true
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a failed rollbackNotSeen")
}

// A machine that meets the intent already is passed over, and stops
// nothing.
func TestAMachineThatMeetsTheIntentIsPassedOver(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-a")
	n.active = patched(t, n.active, labels["1.13"])
	n.stored = n.active
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused noChange", "worker-b confirmed")
}

// Every machine is judged before any is changed.
func TestARefusalOfAnyMachineStopsTheRolloutBeforeItBegins(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	c.byHost("worker-c").tag = "v1.12.9"
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a skipped halted", "worker-b skipped halted", "worker-c refused lineNotManaged")
	wantApplies(t, c)
}

// No step without its Event first.
func TestNoStepWithoutItsEvent(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	ev := &events{fail: true}
	r := c.engine(t, ev, nil).run(context.Background(), labels["1.13"])
	wantOutcome(t, c, r, "worker-a refused eventNotWritten")
	wantApplies(t, c)
}

func TestTheWholeRolloutIsRefused(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.noAddr = true
	if r, _ := run(t, c, "1.13"); r.Refused != ReasonMembers || len(r.Machines) != 0 {
		t.Errorf("machines without an address: %+v", r)
	}
	c = newCluster(t, "1.13", "worker")
	c.openErr = fmt.Errorf("no credential")
	if r, _ := run(t, c, "1.13"); r.Refused != ReasonUnreachable {
		t.Errorf("no Talos API: %+v", r)
	}
	c = newCluster(t, "1.13", "worker")
	e := c.engine(t, &events{}, nil)
	e.running.Store(true)
	if r := e.run(context.Background(), labels["1.13"]); r.Refused != ReasonBusy {
		t.Errorf("a second rollout: %+v", r)
	}
	wantApplies(t, c)
}

// Called off in the middle of a TRY: nothing more is sent, the machine is
// read until its window took the try back, and the rest is not touched.
func TestARolloutCalledOffLeavesTheTryToItsWindow(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.cancelAt = cancel, 1
	var log bytes.Buffer
	r := c.engine(t, &events{}, &log).run(ctx, labels["1.13"])
	wantOutcome(t, c, r, "worker-a rolledBack canceled", "worker-b skipped canceled")
	wantApplies(t, c, "worker-a try")
	// The agent's log says, once, that the change is left to Talos's
	// window, and when that window ends.
	said := strings.Count(log.String(), `"msg":"agent: apply: the rollout was called off with a machine under its try; the agent sends it nothing more and watches whether Talos takes the change back when its window ends"`)
	if said != 1 || !strings.Contains(log.String(), `"windowEnds":"`) {
		t.Errorf("the call-off under a try was logged %d times, or without when its window ends; want once:\n%s", said, log.String())
	}
}

// One apply per machine at a time.
func TestOneApplyPerMachine(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	e := c.engine(t, &events{}, nil)
	unlock := e.lock("10.99.0.10")
	done := make(chan struct{})
	go func() {
		e.lock("10.99.0.10")()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("a second step on the machine went ahead while the first held it")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	<-done
}

// Gates that pass and fail by turns never pass three reads in a row.
func TestGatesThatFlapKeepNothing(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").flap = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack gatesFailed")
	wantApplies(t, c, "worker-a try")
}

// A read before the confirmation that ends past the margin keeps nothing:
// the window may run out under the confirmation.
func TestNoConfirmationPastTheMargin(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	// Reads: plan, base, again, before the confirmation.
	n.slowReadAt, n.slowBy = 4, DefaultWindow-DefaultMargin
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack windowExpired")
	wantApplies(t, c, "worker-a try")
}

// A machine that comes to meet the intent between the plan and its step
// is passed over there too, and stops nothing.
func TestAMachineThatCameToMeetTheIntentStopsNothing(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-a")
	n.other = patched(t, n.active, labels["1.13"])
	// Read 1 plans, read 2 is the step's base: met by then.
	n.changeOnRead = 2
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused noChange", "worker-b confirmed")
}

// A control plane whose API server's pod is not Ready does not pass.
func TestAControlPlaneApiServerNotReady(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	c.byHost("cp-a").apiNotReady = true
	r, _ := run(t, c, "1.14")
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed", "worker-b skipped halted")
}

// bogus is an intent that the API server refuses to start with: an
// argument it does not know, on the engine's list, so the static pods'
// freshness and the long try decide.
const bogus = "cluster:\n  apiServer:\n    extraArgs:\n      bogus-flag: \"1\"\n"

func runText(t *testing.T, c *cluster, text string) Report {
	t.Helper()
	return c.engine(t, &events{}, nil).run(context.Background(), text)
}

// A reading older than the try does not pass a gate: with the API
// server's status never changing after a change of its arguments, the
// control plane is not confirmed.
func TestAStaleReadingOfARestartedPodPassesNothing(t *testing.T) {
	widen(t, clusterAllowed...)
	c := newCluster(t, "1.13", "cp", "worker")
	c.byHost("cp-a").staleStatus = true
	wantOutcome(t, c, runText(t, c, bogus), "cp-a rolledBack gatesFailed", "worker-b skipped halted")

	// The same change, the pod restarted: confirmed.
	c = newCluster(t, "1.13", "cp", "worker")
	wantOutcome(t, c, runText(t, c, bogus), "cp-a confirmed", "worker-b confirmed")
}

// An API server that does not come back under the try is not confirmed.
func TestACrashingAPIServerUnderTheTryRollsBack(t *testing.T) {
	widen(t, clusterAllowed...)
	c := newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-a").apiNotReady = true
	wantOutcome(t, c, runText(t, c, bogus), "cp-a rolledBack gatesFailed", "cp-b skipped halted")
}

// Every etcd member is asked, not the target's own view: a member that
// goes down under the try of another control plane fails its gates.
func TestAnEtcdMemberDownElsewhereFailsTheGates(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-b").etcdDownTry = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed", "cp-b skipped halted")
}

// Before each control plane, and after the last, every control plane is
// gated again, also those already confirmed.
func TestEveryControlPlaneIsGatedAgain(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-a").sickAfterKeep = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b refused notHealthyBefore", "worker-c skipped halted")

	c = newCluster(t, "1.13", "cp", "worker")
	c.byHost("cp-a").sickAfterKeep = true
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b skipped controlPlanesUnhealthy")
}

// A machine running a try it does not keep, the owner's, is not touched,
// and stops the rollout before it begins: the owner's first try after a
// boot, when the machine has no kept configuration resource at all, and a
// try over a kept configuration.
func TestTheOwnersPendingTryIsRefused(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-b")
	n.active = patched(t, n.active, "machine:\n  nodeAnnotations:\n    owners-try: \"1\"\n")
	n.keptRes, n.activeVersion = false, 2 // the try, the first apply since the boot
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a skipped halted", "worker-b refused tryPending")
	wantApplies(t, c)

	c = newCluster(t, "1.13", "worker", "worker")
	n = c.byHost("worker-b")
	n.keptRes, n.activeVersion = true, 5
	n.active = patched(t, n.active, "machine:\n  nodeAnnotations:\n    owners-try: \"1\"\n")
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a skipped halted", "worker-b refused tryPending")
}

// After a try's rollback, with no kept configuration resource, nothing
// shows that the machine runs what it keeps: it is refused until an apply
// that keeps, or a boot.
func TestATryThatRolledBackSinceTheBootStillRefuses(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.keptRes, n.activeVersion = false, 3
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused tryPending")
	wantApplies(t, c)

	// A machine that kept an apply since its boot is judged by it.
	c = newCluster(t, "1.13", "worker")
	n = c.byHost("worker-a")
	n.keptRes, n.activeVersion = true, 7
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed")
}

// Before a worker is kept, the worker confirmed before it passes its gates
// again, after this one's settling time: harm that shows a minute after a
// confirmation is caught before the next worker keeps the same change.
func TestThePreviousWorkerIsGatedAgain(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker")
	n := c.byHost("worker-a")
	n.sickAfterKeep, n.sickKeepAfter = true, time.Minute
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b rolledBack previousUnhealthy", "worker-c skipped halted")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot", "worker-b try")
}

// A change after which the Kubernetes API refuses the agent's own account
// is not kept.
func TestTheAgentsOwnRequestIsAGate(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.apiDown = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack gatesFailed")
}

// A change after which the agent no longer lists every machine of the
// cluster, or cannot list them, is not kept: the hub would show the
// cluster offline and could not repair it.
func TestTheAgentsOwnSightIsAGate(t *testing.T) {
	for name, set := range map[string]func(c *cluster){
		"lists less":  func(c *cluster) { c.blind = true },
		"cannot list": func(c *cluster) { c.blindErr = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker", "worker")
			set(c)
			r, _ := run(t, c, "1.13")
			wantOutcome(t, c, r, "worker-a rolledBack gatesFailed", "worker-b skipped halted")
			if !strings.Contains(fmt.Sprint(r.Machines[0].Steps), string(GateMachinesNotListed)) {
				t.Errorf("the log does not name the gate: %+v", r.Machines[0].Steps)
			}
		})
	}
}

// A machine that kept nothing since its boot first keeps what it runs, so
// that a try called off, or one whose gates fail, does not shut it for the
// rollouts after it.
func TestATryTakenBackAfterABootLeavesTheMachineOpen(t *testing.T) {
	for name, c := range map[string]struct {
		cp   bool
		stop func(c *cluster, cancel func())
		want string
	}{
		"called off":             {stop: func(c *cluster, cancel func()) { c.cancel, c.cancelAt = cancel, 2 }, want: "rolledBack canceled"},
		"its gates fail":         {stop: func(c *cluster, _ func()) { c.apiDown = true }, want: "rolledBack gatesFailed"},
		"a control plane's gate": {cp: true, stop: func(c *cluster, _ func()) { c.apiDown = true }, want: "rolledBack gatesFailed"},
	} {
		t.Run(name, func(t *testing.T) {
			kind, host := "worker", "worker-a"
			if c.cp {
				kind, host = "cp", "cp-a"
			}
			cl := newCluster(t, "1.13", kind)
			n := cl.byHost(host)
			n.booted()
			was := n.active
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.stop(cl, cancel)
			r := cl.engine(t, &events{}, nil).run(ctx, labels["1.13"])
			wantOutcome(t, cl, r, host+" "+c.want)
			if !n.keptRes || !bytes.Equal(n.stored, was) {
				t.Error("the machine does not keep what it ran before the try")
			}
			cl.cancelAt, cl.apiDown = 0, false
			r, _ = run(t, cl, "1.13")
			wantOutcome(t, cl, r, host+" confirmed")
			wantApplies(t, cl, host+" no-reboot", host+" try", host+" try", host+" no-reboot")
		})
	}
}

// What a machine runs is kept before its first try after a boot only when
// it is known that nothing is pending and nothing changed; one that cannot
// take it is tried as before.
func TestAMachineKeepsWhatItRunsOnlyWhenNothingIsPending(t *testing.T) {
	for name, c := range map[string]struct {
		set     func(c *cluster, n *fnode)
		want    string
		applies []string
	}{
		"Talos is busy once": {func(_ *cluster, n *fnode) { n.lockAnswers = 1 }, "confirmed",
			[]string{"no-reboot", "no-reboot", "try", "no-reboot"}},
		"Talos stays busy": {func(_ *cluster, n *fnode) { n.lockAnswers = 100 }, "refused applyLocked",
			[]string{"no-reboot", "no-reboot", "no-reboot", "no-reboot"}},
		"the owner's try begins while Talos is busy": {func(c *cluster, n *fnode) {
			n.lockAnswers = 1
			c.clock.onSleep = func() { n.active, n.activeVersion = n.other, 2 }
		}, "refused tryPending", []string{"no-reboot"}},
		"Talos refuses what the machine runs, and what is tried": {func(c *cluster, n *fnode) {
			n.applyErr, n.applyErrMode = c.talosErr(), ModeNoReboot
		}, "rolledBack confirmFailed", []string{"no-reboot", "try", "no-reboot"}},
		"its answer is lost": {func(c *cluster, n *fnode) {
			n.applyErr, n.applyErrMode, n.appliedAnyway = c.talosErr(), ModeNoReboot, true
		}, "failed rollbackNotSeen", []string{"no-reboot", "try", "no-reboot"}},
		// Reads: plan, base, again, before it is kept, after it.
		"another's configuration right after": {func(_ *cluster, n *fnode) { n.changeOnRead = 5 }, "refused changedSincePatched",
			[]string{"no-reboot"}},
		// The keep whose answer was lost lands before the try, never after
		// it: there it would take the change back unseen.
		"its answer is lost and it lands late": {func(_ *cluster, n *fnode) { n.lateKeep = 10 * time.Second }, "confirmed",
			[]string{"no-reboot", "try", "no-reboot"}},
		// The version reads: the plan, the machine's step, and right before
		// it is kept. What another does after the last one is still seen.
		"another's change after the last look for a try": {func(_ *cluster, n *fnode) {
			n.onRead = map[string]func(){"version 3": func() { n.active, n.activeVersion = n.other, 2 }}
		}, "refused changedSincePatched", nil},
		"the owner stages a configuration meanwhile": {func(_ *cluster, n *fnode) {
			n.onRead = map[string]func(){"version 2": func() { n.stored, n.keptRes = n.other, true }}
		}, "refused tryPending", nil},
		"the owner stages one while its answer is awaited": {func(c *cluster, n *fnode) {
			n.applyErr, n.applyErrMode = c.talosErr(), ModeNoReboot
			c.clock.onSleep = func() { n.stored, n.keptRes = n.other, true }
		}, "refused tryPending", []string{"no-reboot"}},
		"called off while Talos is busy": {func(c *cluster, n *fnode) {
			n.lockAnswers, c.cancelAt = 100, 1
		}, "refused canceled", []string{"no-reboot"}},
	} {
		t.Run(name, func(t *testing.T) {
			cl := newCluster(t, "1.13", "worker")
			n := cl.byHost("worker-a")
			n.booted()
			c.set(cl, n)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cl.cancel = cancel
			r := cl.engine(t, &events{}, nil).run(ctx, labels["1.13"])
			wantOutcome(t, cl, r, "worker-a "+c.want)
			want := make([]string, 0, len(c.applies))
			for _, a := range c.applies {
				want = append(want, "worker-a "+a)
			}
			wantApplies(t, cl, want...)
		})
	}
}

// After a lock answer the configuration is read and built again: a machine
// changed meanwhile is refused, not overwritten by the bytes built before.
func TestALockAnswerReadsAndBuildsAgain(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.lockAnswers = 1
	// Reads: plan, base, again, (locked), base again.
	n.changeOnRead = 4
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused changedSinceCompared")
	if !strings.Contains(string(n.stored), "by-another") || strings.Contains(string(n.stored), "minosd.io/apply-test") {
		t.Error("the change made during the lock was overwritten")
	}
}

// The machine must still run what was tried when it is confirmed; a write
// of another between the gates and the confirmation is not kept over.
func TestAWriteOfAnotherBeforeTheConfirmationIsNotOverwritten(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	// Reads: plan, base, again, before the confirmation.
	c.byHost("worker-a").overwriteRead = 4
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a failed overwritten")
	wantApplies(t, c, "worker-a try")
}

// A panic in a step is contained, its value never printed: in the plan
// the rollout stops before it begins; under a try the machine is failed.
func TestAPanicIsContainedAndNotPrinted(t *testing.T) {
	for _, c := range []struct {
		read int
		want []string
	}{
		{1, []string{"worker-a refused unexpected", "worker-b skipped halted"}},
		// Reads: plan a, plan b, base, again, before the confirmation.
		{5, []string{"worker-a failed unexpected", "worker-b skipped halted"}},
	} {
		cl := newCluster(t, "1.13", "worker", "worker")
		n := cl.byHost("worker-a")
		n.panicOnRead = c.read
		var log bytes.Buffer
		r := cl.engine(t, &events{}, &log).run(context.Background(), labels["1.13"])
		wantOutcome(t, cl, r, c.want...)
		if strings.Contains(log.String(), "machine configuration") || strings.Contains(log.String(), "BEGIN") {
			t.Error("the panic's value was logged")
		}
	}
}

// What the machine keeps is read back too, not only what it runs.
func TestWhatTheMachineKeepsIsReadBack(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptByOther = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a failed overwritten")
}

// A try whose answer was lost and that Talos runs a moment later is not
// taken for a refusal: the engine reads for an apply's time first.
func TestALateTryIsNotTakenForARefusal(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.applyErr, n.applyErrMode, n.appliedAnyway, n.lateTry = ErrApply, ModeTry, true, true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a rolledBack answerLost")
}

// The gates start past Talos's and the kubelet's polls (the kubelet reads
// static pod files every 20 seconds, Talos's static pod status every 15,
// etcd's health every 20), and the defaults fit the window.
func TestTheGatesStartPastThePolls(t *testing.T) {
	if DefaultGrace < 50*time.Second || GraceMargin < 30*time.Second || DefaultMonitorPeriod < 5*time.Second || DefaultSettle < 80*time.Second {
		t.Errorf("the gates start %s after the try; at least 80 s, 30 s past Kubernetes' default node-monitor grace period of 50 s", DefaultSettle)
	}
	if _, err := New(Config{Open: (&cluster{}).open, Events: &events{}, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), APIAnswers: (&cluster{}).apiAnswers, APIServer: &cluster{}, Roles: &cluster{}}); err != nil {
		t.Errorf("the defaults do not fit the window: %v", err)
	}
	if _, err := New(Config{Open: (&cluster{}).open, Events: &events{}, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), APIAnswers: (&cluster{}).apiAnswers, APIServer: &cluster{}, Roles: &cluster{}, Settle: 110 * time.Second}); err == nil {
		t.Error("a settling time past the margin is taken")
	}
}

// A change that restarts a control plane's static pod gets the long try;
// any other change, and the same change on a worker, which runs no such
// pod, the short one.
func TestTheWindowFollowsWhatTheChangeRestarts(t *testing.T) {
	widen(t, clusterAllowed...)
	c := newCluster(t, "1.13", "cp", "worker")
	wantOutcome(t, c, runText(t, c, bogus), "cp-a confirmed", "worker-b confirmed")
	if want := []time.Duration{DefaultRestartWindow, DefaultWindow}; !slices.Equal(c.windows, want) {
		t.Errorf("the tries had the windows %v, want %v", c.windows, want)
	}
	c = newCluster(t, "1.13", "cp", "worker")
	run(t, c, "1.13")
	if want := []time.Duration{DefaultWindow, DefaultWindow}; !slices.Equal(c.windows, want) {
		t.Errorf("a label's tries had the windows %v, want %v", c.windows, want)
	}
}

// An API server that is Ready only after the short window's gates would
// end is confirmed under the long try, and is rolled back when even that
// is too short.
func TestARestartGetsTheLongTry(t *testing.T) {
	widen(t, clusterAllowed...)
	c := newCluster(t, "1.13", "cp")
	c.byHost("cp-a").healthyAfter = 150 * time.Second
	wantOutcome(t, c, runText(t, c, bogus), "cp-a confirmed")

	c = newCluster(t, "1.13", "cp")
	c.byHost("cp-a").healthyAfter = DefaultRestartWindow - DefaultRestartMargin
	wantOutcome(t, c, runText(t, c, bogus), "cp-a rolledBack gatesFailed")
	if got := c.clock.Now().Sub(c.tried); got < DefaultRestartWindow {
		t.Errorf("the rollback was seen %s after the try, before the long window ended", got)
	}

	// A label with the same slow node keeps the short try, and rolls back.
	c = newCluster(t, "1.13", "cp")
	c.byHost("cp-a").healthyAfter = 150 * time.Second
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed")
}

// The settling time follows the controller manager's
// node-monitor-grace-period, read from every control plane's
// configuration, and the window grows with it: a node's Ready condition
// read sooner after the try than the grace period can predate the try.
func TestTheSettleFollowsTheGracePeriod(t *testing.T) {
	const grace = "cluster:\n  controllerManager:\n    extraArgs:\n      node-monitor-grace-period: 2m\n"
	stretch := 2*time.Minute + GraceMargin - DefaultSettle
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			// Set for the second control plane alone: it counts for the
			// first one and for the worker too.
			c := newCluster(t, line, "cp", "cp", "worker")
			cp := c.byHost("cp-b")
			cp.active = patched(t, cp.active, grace)
			cp.stored = cp.active
			var log bytes.Buffer
			r := c.engine(t, &events{}, &log).rollout(context.Background(), withMachine(t, line, labels[line], cp.addr, grace), nil, Batch{}, nil)
			wantOutcome(t, c, r, "cp-a confirmed", "cp-b confirmed", "worker-c confirmed")
			w := DefaultWindow + stretch
			if want := []time.Duration{w, w, w}; !slices.Equal(c.windows, want) {
				t.Errorf("the tries had the windows %v, want %v", c.windows, want)
			}
			if !strings.Contains(log.String(), `"settle":150000000000`) {
				t.Errorf("the settling time of 2m30s is not said:\n%s", log.String())
			}
		})
	}
	// Set by the intent itself on a control plane: its own try counts it
	// (the controller manager restarts with either value).
	widen(t, clusterAllowed...)
	c := newCluster(t, "1.13", "cp", "worker")
	wantOutcome(t, c, runText(t, c, grace), "cp-a confirmed", "worker-b confirmed")
	long := DefaultRestartWindow + 2*time.Minute + GraceMargin - DefaultRestartSettle
	if want := []time.Duration{long, DefaultWindow + stretch}; !slices.Equal(c.windows, want) {
		t.Errorf("an intent that sets the grace period had the windows %v, want %v", c.windows, want)
	}
	// A shorter grace period never shortens the default.
	c = newCluster(t, "1.13", "cp", "worker")
	wantOutcome(t, c, runText(t, c, strings.ReplaceAll(grace, "2m", "10s")), "cp-a confirmed", "worker-b confirmed")
	if want := []time.Duration{DefaultRestartWindow, DefaultWindow}; !slices.Equal(c.windows, want) {
		t.Errorf("a shorter grace period had the windows %v, want %v", c.windows, want)
	}
}

// nodeMonitor reads both flags from both places Talos keeps the controller
// manager's arguments, with "_" for "-", takes the longest of several
// values, reads nothing from a value that does not parse, and knows
// nothing of a configuration that does not load.
func TestNodeMonitor(t *testing.T) {
	cp := genConfig(t, "1.13", true)
	args := func(a string) []byte {
		return patched(t, cp, "cluster:\n  controllerManager:\n    extraArgs:\n"+a)
	}
	unknownKind := []byte("---\napiVersion: v1alpha1\nkind: NoSuchDocument\nname: x\n")
	for i, c := range []struct {
		raw           []byte
		grace, period time.Duration
		ok            bool
	}{
		{cp, 0, 0, true},
		{genConfig(t, "1.13", false), 0, 0, true},
		{args("      node-monitor-grace-period: 1m30s\n"), 90 * time.Second, 0, true},
		{args("      node-monitor-grace-period: [40s, 3m]\n"), 3 * time.Minute, 0, true},
		{args("      node-monitor-grace-period: soon\n"), 0, 0, true},
		{args("      node_monitor_grace_period: 5m\n      node_monitor_period: 20s\n"), 5 * time.Minute, 20 * time.Second, true},
		{args("      node-monitor-period: 1m\n"), 0, time.Minute, true},
		// The controller manager's own document (Talos 1.14).
		{append(slices.Clone(genConfig(t, "1.14", true)), []byte("---\napiVersion: v1alpha1\nkind: KubeControllerManagerConfig\nimage: registry.k8s.io/kube-controller-manager:v1.35.0\nextraArgs:\n  node-monitor-grace-period: 2m10s\n")...), 130 * time.Second, 0, true},
		// A configuration that does not load says nothing, also when it
		// names a grace period.
		{append(slices.Clone(args("      node-monitor-grace-period: 5m\n")), unknownKind...), 0, 0, false},
		{[]byte("not: [a config"), 0, 0, false},
	} {
		g, p, ok := nodeMonitor(c.raw)
		if g != c.grace || p != c.period || ok != c.ok {
			t.Errorf("case %d: nodeMonitor = %s, %s, %v; want %s, %s, %v", i, g, p, ok, c.grace, c.period, c.ok)
		}
	}
}

// A control plane whose configuration does not load refuses the machine
// before its try: nothing is known of its grace period. In a rollout
// limited to a worker nothing else reads the control planes' configurations.
func TestAControlPlaneThatDoesNotLoadRefusesTheMachine(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	cp := c.byHost("cp-a")
	cp.active = append(slices.Clone(cp.active), []byte("---\napiVersion: v1alpha1\nkind: NoSuchDocument\nname: x\n")...)
	cp.stored = cp.active
	r := c.engine(t, &events{}, nil).runChosen(context.Background(), labels["1.13"], []string{c.byHost("worker-b").addr}, nil)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b refused configUnreadable")
	if len(c.windows) != 0 {
		t.Errorf("a try was sent: %v", c.windows)
	}
}

// A grace or monitor period past MaxGrace refuses the machine before its
// try, also one so long that adding the margin would overflow; the period
// beyond the default lengthens the settling time.
func TestTheNodeMonitorBounds(t *testing.T) {
	for _, v := range []string{"node-monitor-grace-period: 11m", "node-monitor-grace-period: 2562047h47m16s", "node-monitor-period: 11m"} {
		c := newCluster(t, "1.13", "cp", "worker")
		cp := c.byHost("cp-a")
		cp.active = patched(t, cp.active, "cluster:\n  controllerManager:\n    extraArgs:\n      "+v+"\n")
		cp.stored = cp.active
		r, _ := run(t, c, "1.13")
		wantOutcome(t, c, r, "cp-a refused gracePeriodTooLong", "worker-b skipped halted")
		if len(c.windows) != 0 {
			t.Errorf("%s: a try was sent: %v", v, c.windows)
		}
	}
	c := newCluster(t, "1.13", "cp", "worker")
	cp := c.byHost("cp-a")
	const period = "cluster:\n  controllerManager:\n    extraArgs:\n      node_monitor_period: 20s\n"
	cp.active = patched(t, cp.active, period)
	cp.stored = cp.active
	r := c.engine(t, &events{}, nil).rollout(context.Background(), withMachine(t, "1.13", labels["1.13"], cp.addr, period), nil, Batch{}, nil)
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed")
	if w := DefaultWindow + 15*time.Second; !slices.Equal(c.windows, []time.Duration{w, w}) {
		t.Errorf("a monitor period of 20 s had the windows %v, want %s each", c.windows, w)
	}
}

// A control plane whose configuration cannot be read when the grace period
// is read refuses the machine before its try.
func TestAnUnreadableControlPlaneRefusesBeforeTheTry(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	// cp-b answers the plan's read and the reads of cp-a's own step, then
	// no more: the first read of the grace period on its behalf fails.
	c.byHost("cp-b").failReadsFrom = 2
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a refused unreachable", "cp-b skipped halted", "worker-c skipped halted")
	if len(c.windows) != 0 {
		t.Errorf("a try was sent: %v", c.windows)
	}
}

// Each window must hold its settling time, its gates and its margin.
func TestEachWindowMustFit(t *testing.T) {
	log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	for _, cfg := range []Config{
		{RestartSettle: 5 * time.Minute},
		{RestartMargin: 5 * time.Minute},
		{RestartWindow: 90 * time.Second},
	} {
		cfg.Open, cfg.Events, cfg.Log, cfg.APIAnswers, cfg.APIServer, cfg.Roles = (&cluster{}).open, &events{}, log, (&cluster{}).apiAnswers, &cluster{}, &cluster{}
		if _, err := New(cfg); err == nil {
			t.Errorf("a long try that does not fit is taken: %+v", cfg)
		}
	}
	if DefaultRestartWindow != 5*time.Minute || DefaultRestartSettle < DefaultSettle || DefaultRestartMargin < 2*DefaultMargin {
		t.Error("the long try is not five minutes with a settle and margin no shorter than the short one's")
	}
}

// A change the engine cannot read restarts every static pod it knows.
func TestRestartsFailsClosed(t *testing.T) {
	want := []string{restartedBy["apiServer"], restartedBy["controllerManager"], restartedBy["scheduler"]}
	for _, c := range [][2][]byte{{[]byte("not: [a config"), genConfig(t, "1.13", true)}, {genConfig(t, "1.13", true), nil}} {
		got := restarts(c[0], c[1])
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("restarts of an unreadable change: %v, want %v", got, want)
		}
	}
	if got := restarts(genConfig(t, "1.13", true), patched(t, genConfig(t, "1.13", true), labels["1.13"])); len(got) != 0 {
		t.Errorf("a label restarts %v", got)
	}
}

// Called off while the try's answer was lost, and the try lands late: the
// machine is not called rolled back on its first old read; the late try is
// seen and watched until its window took it back.
func TestACallOffWithALostAnswerWaitsForALateTry(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.applyErr, n.applyErrMode, n.appliedAnyway, n.lateTry = ErrApply, ModeTry, true, true
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.cancelAt = cancel, 1
	start := c.clock.Now()
	r := c.engine(t, &events{}, nil).run(ctx, labels["1.13"])
	wantOutcome(t, c, r, "worker-a rolledBack canceled")
	if took := c.clock.Now().Sub(start); took < DefaultWindow {
		t.Errorf("the machine was called rolled back %s after the try; the late try's window is %s", took, DefaultWindow)
	}
}

// proceed is asked before each machine; an error calls the rollout off
// there, and the machine is not touched.
func TestProceedHoldsTheNextMachine(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	asked := 0
	proceed := func(context.Context) error {
		if asked++; asked == 2 {
			return errors.New("the hub does not follow the run")
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).runChosen(context.Background(), labels["1.13"], nil, proceed)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b skipped canceled")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot")
}

// Called off as the confirmation was kept: the machine is read back all
// the same, and ends confirmed, not failed for a read the call-off ended.
func TestACallOffAtTheConfirmationStillReadsBack(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.cancelAt = cancel, 2
	r := c.engine(t, &events{}, nil).run(ctx, labels["1.13"])
	wantOutcome(t, c, r, "worker-a confirmed")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot")
}

// A control plane's change after which the agent lists less is not kept
// either, and the rollout stops there.
func TestAControlPlanesChangeIsHeldToTheAgentsSight(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	c.blind = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed", "worker-b skipped halted")
}
