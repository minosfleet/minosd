package apply

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A control plane that fails one read of the gate before the workers, as
// a loaded machine can, and passes the reads after it within the settling
// time, lets the workers go.
func TestTheGateBeforeTheWorkersReadsAgainWithinTheSettle(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "cp", "worker", "worker")
	c.byHost("cp-c").sickReadsAfterKeep = 1
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b confirmed", "cp-c confirmed", "worker-d confirmed", "worker-e confirmed")
	if n := c.byHost("cp-c"); n.sickReadsAfterKeep != 0 {
		t.Errorf("cp-c's failing read was never taken: %d left", n.sickReadsAfterKeep)
	}
}

// A control plane unhealthy for the whole settling time still stops the
// workers, with the same reason, after reading it afresh every poll
// within that time and no longer.
func TestAControlPlaneUnhealthyForTheWholeSettleStopsTheWorkers(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	cp := c.byHost("cp-a")
	cp.sickBefore = true
	began := c.clock.Now()
	r := chosenRun(t, c, c.byHost("worker-b").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b skipped controlPlanesUnhealthy")
	wantApplies(t, c)
	took := c.clock.Now().Sub(began)
	if took < DefaultSettle-DefaultPoll || took > DefaultSettle {
		t.Errorf("the gate waited %s, want within the settling time %s and close to it", took, DefaultSettle)
	}
	if want := int(DefaultSettle/DefaultPoll) - 1; cp.statusReads < want {
		t.Errorf("cp-a's status was read %d times, want a fresh read every poll (%d or more)", cp.statusReads, want)
	}
}

// A run called off while the gate before the workers waits ends at once:
// the workers are skipped canceled and the wait goes no further.
func TestTheGateBeforeTheWorkersEndsWhenTheRunIsCalledOff(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	c.byHost("cp-a").sickBefore = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := c.clock.Now()
	e := c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			cancel()
			return c.clock.Sleep(ctx, d)
		}
	})
	r := e.RunGated(ctx, leaves(t, labels["1.13"]), []string{c.byHost("worker-b").addr}, nil)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b skipped canceled")
	wantApplies(t, c)
	if took := c.clock.Now().Sub(began); took != 0 {
		t.Errorf("the gate went on for %s after the call-off", took)
	}
}

// The run's term asked again after a waited gate can itself take minutes:
// every control plane is read afresh after it, right before the batch,
// and one that fails then stops the workers.
func TestTheControlPlanesAreReadAfterTheTermIsAskedAgain(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	cp := c.byHost("cp-a")
	cp.sickPattern = "xooooooooooooooooooooooooooooo"
	asked := 0
	proceed := func(context.Context) error {
		asked++
		if asked == 2 {
			cp.sickPattern, cp.sickBefore = "", true
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).RunGated(context.Background(), leaves(t, labels["1.13"]), []string{c.byHost("worker-b").addr}, proceed)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b skipped controlPlanesUnhealthy")
	wantApplies(t, c)
	if asked != 2 {
		t.Errorf("the term was asked %d times, want 2: before the gate and after its wait", asked)
	}
}

// A term lost during the gate's wait stops the batch: the workers are
// skipped canceled and nothing is applied.
func TestATermLostDuringTheGatesWaitStopsTheWorkers(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	c.byHost("cp-a").sickPattern = "xooooooooooooooooooooooooooooo"
	asked := 0
	proceed := func(context.Context) error {
		asked++
		if asked == 2 {
			return errors.New("the term is another session's")
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).RunGated(context.Background(), leaves(t, labels["1.13"]), []string{c.byHost("worker-b").addr}, proceed)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b skipped canceled")
	wantApplies(t, c)
}

// After a failed read, one passing read is not enough: a control plane
// that never passes Stable reads in a row within the settling time stops
// the workers.
func TestAFlappingControlPlaneStopsTheWorkers(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	c.byHost("cp-a").sickPattern = "xoo"
	began := c.clock.Now()
	r := chosenRun(t, c, c.byHost("worker-b").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b skipped controlPlanesUnhealthy")
	wantApplies(t, c)
	// It gave up at the bound, never passing: two good reads are not
	// three.
	if took := c.clock.Now().Sub(began); took < DefaultSettle-DefaultPoll {
		t.Errorf("the gate ended after %s, want the whole settling time %s", took, DefaultSettle)
	}
}

// At a control plane's turn too, one passing read after a failed one is
// not enough: a control plane that never passes Stable reads in a row
// within the settling time refuses the turn, and nothing is applied.
func TestAFlappingControlPlaneRefusesAControlPlanesTurn(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-b").sickPattern = "xoo"
	began := c.clock.Now()
	r := chosenRun(t, c, c.byHost("cp-a").addr)
	wantOutcome(t, c, r, "cp-a refused notHealthyBefore", "cp-b notChosen")
	wantApplies(t, c)
	if took := c.clock.Now().Sub(began); took < DefaultSettle-DefaultPoll {
		t.Errorf("the gate ended after %s, want the whole settling time %s", took, DefaultSettle)
	}
}

// resultOf is the result of the machine of this host name.
func resultOf(t *testing.T, c *cluster, r Report, host string) MachineResult {
	t.Helper()
	for _, m := range r.Machines {
		if c.nodes[m.Machine].hostname == host {
			return m
		}
	}
	t.Fatalf("%s is not in the rollout", host)
	return MachineResult{}
}

// A control plane confirmed before that fails one read of the gate at the
// next control plane's turn, as a loaded machine can, and passes the reads
// after it within the settling time, lets that control plane go on.
func TestTheGateAtAControlPlanesTurnReadsAgainWithinTheSettle(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-a").sickReadsAfterKeep = 1
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b confirmed", "worker-c confirmed")
	if n := c.byHost("cp-a"); n.sickReadsAfterKeep != 0 {
		t.Errorf("cp-a's failing read was never taken: %d left", n.sickReadsAfterKeep)
	}
}

// A control plane unhealthy for the whole settling time at the next
// control plane's turn refuses it, with the gate and the machine named,
// after reading afresh within that time and no longer.
func TestAControlPlaneUnhealthyForTheWholeSettleRefusesTheNext(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-a").sickAfterKeep = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b refused notHealthyBefore", "worker-c skipped halted")
	wantApplies(t, c, "cp-a try", "cp-a no-reboot")
	m := resultOf(t, c, r, "cp-b")
	if len(m.Steps) == 0 {
		t.Fatalf("cp-b has no log")
	}
	last := m.Steps[len(m.Steps)-1]
	if last.Kind != StepChecksBefore || last.Gate != GateKubeletNotReady || last.GateMachine != c.byHost("cp-a").addr {
		t.Errorf("cp-b's last step: %+v, want the checks before refused by %s of cp-a", last, GateKubeletNotReady)
	}
	if took := last.At.Sub(m.Started); took < DefaultSettle-DefaultPoll || took > DefaultSettle {
		t.Errorf("the gate waited %s, want within the settling time %s and close to it", took, DefaultSettle)
	}
}

// A run called off while the gate at a control plane's turn waits ends
// at once: the control plane is refused canceled and nothing is applied.
func TestTheGateAtAControlPlanesTurnEndsWhenTheRunIsCalledOff(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-a").sickBefore = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := c.clock.Now()
	e := c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			cancel()
			return c.clock.Sleep(ctx, d)
		}
	})
	r := e.RunGated(ctx, leaves(t, labels["1.13"]), []string{c.byHost("cp-b").addr}, nil)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b refused canceled")
	wantApplies(t, c)
	if took := c.clock.Now().Sub(began); took != 0 {
		t.Errorf("the gate went on for %s after the call-off", took)
	}
}

// After a waited gate at a control plane's turn the run's term is asked
// again, and every control plane is read afresh after it: one that fails
// then refuses the control plane.
func TestAtAControlPlanesTurnTheControlPlanesAreReadAfterTheTerm(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	cp := c.byHost("cp-a")
	cp.sickPattern = "xooooooooooooooooooooooooooooo"
	asked := 0
	proceed := func(context.Context) error {
		asked++
		if asked == 2 {
			cp.sickPattern, cp.sickBefore = "", true
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).RunGated(context.Background(), leaves(t, labels["1.13"]), []string{c.byHost("cp-b").addr}, proceed)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b refused notHealthyBefore")
	wantApplies(t, c)
	if asked != 2 {
		t.Errorf("the term was asked %d times, want 2: before the machine and after its gate's wait", asked)
	}
}

// A term lost during the wait of the gate at a control plane's turn
// refuses it canceled and stops the rest as canceled; nothing more is
// applied.
func TestATermLostAtAControlPlanesTurnStopsTheRollout(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-a").sickReadsAfterKeep = 1
	asked := 0
	proceed := func(context.Context) error {
		asked++
		// Before cp-a, before cp-b, then after cp-b's gate waited.
		if asked == 3 {
			return errors.New("the term is another session's")
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).RunGated(context.Background(), leaves(t, labels["1.13"]), nil, proceed)
	wantOutcome(t, c, r, "cp-a confirmed", "cp-b refused canceled", "worker-c skipped canceled")
	wantApplies(t, c, "cp-a try", "cp-a no-reboot")
}

// A machine that misses one read of its own gates before its change is
// read again and changed; one that stays sick is refused at the end of the
// settling time, with its gate named.
func TestAMachinesOwnGateReadsAgainWithinTheSettle(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	c.byHost("worker-b").sickReads = 1
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed", "worker-c confirmed")
	if n := c.byHost("worker-b").sickReads; n != 0 {
		t.Errorf("worker-b's failing read was never taken: %d left", n)
	}

	c = newCluster(t, "1.13", "cp", "worker")
	c.byHost("worker-b").sickBefore = true
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b refused notHealthyBefore")
	m := resultOf(t, c, r, "worker-b")
	last := m.Steps[len(m.Steps)-1]
	if last.Kind != StepChecksBefore || last.Gate != GateKubeletNotReady || last.GateMachine != c.byHost("worker-b").addr {
		t.Errorf("worker-b's last step: %+v", last)
	}
	if took := last.At.Sub(m.Started); took < DefaultSettle-DefaultPoll || took > DefaultSettle {
		t.Errorf("the gate waited %s, want within %s and close to it", took, DefaultSettle)
	}
}

// After a wait for a machine's own gates the run's term is asked again,
// also for a worker: a term lost meanwhile changes nothing on it.
func TestATermLostWhileAMachinesOwnGateWaitedChangesNothing(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	c.byHost("worker-b").sickReads = 1
	asked := 0
	proceed := func(context.Context) error {
		asked++
		if c.byHost("worker-b").sickReads == 0 {
			return errors.New("the term is another session's")
		}
		return nil
	}
	r := c.engine(t, &events{}, nil).RunGated(context.Background(), leaves(t, labels["1.13"]), []string{c.byHost("worker-b").addr}, proceed)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b refused canceled")
	wantApplies(t, c)
	if asked != 2 {
		t.Errorf("the term was asked %d times, want 2: before the machine and after its gate's wait", asked)
	}
}
