package apply

import (
	"context"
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
