package apply

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A second Apply while one runs is refused busy before it touches the
// relay: the first run's progress still reaches its own caller.
func TestASecondApplyDoesNotTakeTheFirstsProgress(t *testing.T) {
	r := &Requests{relay: &relay{inner: &events{}, now: time.Now}}
	first := 0
	r.relay.begin(func([]linkclient.MachineStep) { first++ })
	r.one.Lock()
	machines, refused := r.Apply(context.Background(), linkclient.Intent{Patches: "machine: {}"}, nil, func([]linkclient.MachineStep) { t.Error("the second run's progress was told") }, nil)
	r.one.Unlock()
	if refused != string(ReasonBusy) || machines != nil {
		t.Errorf("a second Apply: %v %q", machines, refused)
	}
	if err := r.relay.Record(context.Background(), Step{Machine: "10.0.0.2", State: Applying}); err != nil {
		t.Fatal(err)
	}
	if first != 1 {
		t.Errorf("the first run's progress was told %d times", first)
	}
}

// A step whose Event was not written is told to the run all the same, so
// that a machine's end reaches the hub; a try the failed Event keeps from
// being sent is not told.
func TestTheRunIsToldAStepWhoseEventFailed(t *testing.T) {
	r := &relay{inner: &events{fail: true}, now: time.Now}
	var told []linkclient.MachineStep
	r.begin(func(ms []linkclient.MachineStep) { told = ms })
	if err := r.Record(context.Background(), Step{Machine: "10.0.0.2", State: Applying}); err == nil {
		t.Fatal("the failed Event was not said")
	}
	if told != nil {
		t.Errorf("a try that is not sent was told: %+v", told)
	}
	if err := r.Record(context.Background(), Step{Machine: "10.0.0.2", State: Confirmed}); err == nil {
		t.Fatal("the failed Event was not said")
	}
	if len(told) != 1 || told[0].State != string(Confirmed) {
		t.Errorf("the end of a machine whose Event failed was not told: %+v", told)
	}
}
