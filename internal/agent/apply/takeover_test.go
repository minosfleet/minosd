package apply

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// abandonedAt runs the sysctl change on c and leaves the run to a
// takeover at the apply numbered at; it returns the run's report and the
// last report a hub would hold of it: the machine under the try applying,
// with the steps the run had logged.
func abandonedAt(t *testing.T, c *cluster, at int) (Report, []MachineResult) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, at
	ev := &events{}
	r := c.engineWith(t, ev, long).RunBatched(ctx, []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{}, nil)
	c.abandon, c.cancelAt = nil, 0
	last := make([]MachineResult, 0, len(r.Machines))
	for _, m := range r.Machines {
		if m.State == Failed && m.Reason == ReasonCanceled {
			m.State, m.Reason, m.Ended = Applying, "", time.Time{}
		}
		if m.State == Skipped {
			m.State, m.Reason, m.Steps = Pending, "", nil
		}
		last = append(last, m)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	for _, s := range ev.steps {
		if s.Reason == ReasonCanceled {
			t.Errorf("an abandoned run wrote an Event of its end: %+v", s)
		}
	}
	return r, last
}

func takenOver(t *testing.T, c *cluster, last []MachineResult) Report {
	t.Helper()
	return batched(t, c, Batch{Last: last}, nil)
}

// A run left to a takeover under a try sends nothing more and writes no
// end; the next session keeps the try it left (no second try), then runs
// the rest.
func TestATakeoverKeepsThePendingTryOfTheRequest(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	r, last := abandonedAt(t, c, 1)
	wantOutcome(t, c, r, "worker-a failed canceled", "worker-b skipped canceled")
	wantApplies(t, c, "worker-a try")
	if at, w := lastTry(last[0].Steps); at.IsZero() || w <= 0 {
		t.Fatalf("the last report has no time for the try: %+v", last[0].Steps)
	}
	r = takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot", "worker-b try", "worker-b no-reboot")
	if c.byHost("worker-a").stored == nil || !sameConfig(c.byHost("worker-a").stored, c.byHost("worker-a").active) {
		t.Error("worker-a does not keep what it runs")
	}
}

// The run kept the change before its term ended: the takeover confirms
// it and sends nothing to that machine.
func TestATakeoverConfirmsAMachineThatKeepsTheChange(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	_, last := abandonedAt(t, c, 2)
	wantApplies(t, c, "worker-a try", "worker-a no-reboot")
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot")
}

// The try went back before the takeover: the machine is run again.
func TestATakeoverRunsAgainAMachineWhoseTryWentBack(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed")
	wantApplies(t, c, "worker-a try", "worker-a try", "worker-a no-reboot")
}

// A pending try that is not what the request builds is another's: the
// machine fails as overwritten and nothing is sent.
func TestATakeoverLeavesAnothersTry(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	n := c.byHost("worker-a")
	n.active = n.other
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a failed overwritten")
	wantApplies(t, c, "worker-a try")
}

// Without the try's time the window decides: nothing is sent until the
// try went back, then the machine runs again.
func TestATakeoverWithoutTheTrysTimeWaitsForItsWindow(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	last[0].Steps = nil
	start := c.clock.Now()
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed")
	wantApplies(t, c, "worker-a try", "worker-a try", "worker-a no-reboot")
	if c.clock.Now().Sub(start) < time.Hour-time.Minute {
		t.Errorf("the second try went before the first one's window: %s after the takeover", c.clock.Now().Sub(start))
	}
}

// Without a kept configuration a try that went back since the boot reads
// as pending: the takeover runs the machine as any rollout does, and that
// refuses it.
func TestATakeoverOfATryGoneBackSinceTheBootRefusesAsAnyRollout(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	_, last := abandonedAt(t, c, 1)
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a refused tryPending")
	wantApplies(t, c, "worker-a try")
}

// A last report that shows a machine ended otherwise (the run taken over
// had stopped) runs nothing new: the machine under a try is judged, not
// run again, and the rest stays.
func TestATakeoverOfAStoppedRunRunsNothingNew(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker")
	_, last := abandonedAt(t, c, 1)
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	last[2].State, last[2].Reason = Failed, ReasonGates
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a rolledBack windowExpired", "worker-b skipped halted", "worker-c failed gatesFailed")
	wantApplies(t, c, "worker-a try")
}

// What the last report says ended stays as it said, and is not run again.
func TestATakeoverKeepsWhatEnded(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	r := batched(t, c, Batch{}, nil)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed")
	last := r.Machines
	last[1].State, last[1].Reason = Pending, ""
	c.byHost("worker-b").active = c.byHost("worker-b").other
	c.byHost("worker-b").stored = c.byHost("worker-b").other
	r = takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed")
	wantApplies(t, c, "worker-a try", "worker-a no-reboot", "worker-b try", "worker-b no-reboot", "worker-b try", "worker-b no-reboot")
}

// A change on the only control plane, whose term ends under the try. The
// next session keeps the try with no second one.
func TestATakeoverKeepsTheTryOfTheOnlyControlPlane(t *testing.T) {
	c := newCluster(t, "1.13", "cp")
	_, last := abandonedAt(t, c, 1)
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "cp-a confirmed")
	wantApplies(t, c, "cp-a try", "cp-a no-reboot")
}

// The takeover keeps the steps the earlier session logged, then adds its
// own.
func TestATakeoverKeepsTheEarlierSteps(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	_, last := abandonedAt(t, c, 1)
	r := takenOver(t, c, last)
	got := r.Machines[0].Steps
	if len(got) <= len(last[0].Steps) {
		t.Fatalf("the takeover's log has %d steps, the earlier one had %d", len(got), len(last[0].Steps))
	}
	for i, s := range last[0].Steps {
		if got[i].Kind != s.Kind || got[i].Outcome != s.Outcome {
			t.Errorf("step %d is %s %s, the earlier session logged %s %s", i, got[i].Kind, got[i].Outcome, s.Kind, s.Outcome)
		}
	}
	if k := got[len(got)-1].Kind; k != StepKept {
		t.Errorf("the last step is %s", k)
	}
}

// Through the requests' own wiring: the run taken over tells the hub the
// machines as the last report left them, their logs included, then goes
// on from there; what the earlier session logged is not lost.
func TestARequestTakenOverGoesOnFromItsLastReport(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	cfg := Config{
		Open: c.open, Events: &events{}, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		APIAnswers: c.apiAnswers, APIServer: c, Roles: c,
		Now: c.clock.Now, Sleep: c.clock.Sleep,
	}
	long(&cfg)
	r, err := NewRequests(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, 1
	var last []linkclient.MachineStep
	r.ApplyBatched(ctx, linkclient.Intent{Patches: sysctl}, nil, 0, 0, nil, nil, nil, func(ms []linkclient.MachineStep) { last = ms }, nil)
	c.abandon, c.cancelAt = nil, 0
	if len(last) != 2 || last[0].State != string(Applying) || len(last[0].Steps) == 0 {
		t.Fatalf("the last report the hub took: %+v", last)
	}
	var first []linkclient.MachineStep
	ms, refused := r.ApplyTakeover(context.Background(), linkclient.Intent{Patches: sysctl}, nil, 0, 0, nil, nil, nil, last, func(ms []linkclient.MachineStep) {
		if first == nil {
			first = ms
		}
	}, nil)
	if refused != "" || len(ms) != 2 || ms[0].State != string(Confirmed) || ms[1].State != string(Confirmed) {
		t.Fatalf("the run taken over: %q %+v", refused, ms)
	}
	if len(first) != 2 || first[0].State != string(Applying) || len(first[0].Steps) < len(last[0].Steps) {
		t.Errorf("the first progress of the takeover: %+v", first)
	}
	if len(ms[0].Steps) <= len(last[0].Steps) || ms[0].Steps[0].Step != last[0].Steps[0].Step {
		t.Errorf("the log of the machine taken over: %+v, the earlier one %+v", ms[0].Steps, last[0].Steps)
	}
	wantApplies(t, c, "worker-a try", "worker-a no-reboot", "worker-b try", "worker-b no-reboot")
}

// A machine already run again once at a takeover is not run a third time:
// a try that costs the term each time would be sent without end.
func TestATakeoverRunsAMachineAgainOnlyOnce(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	last[0].Steps = append(last[0].Steps, last[0].Steps...)
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a rolledBack windowExpired")
	wantApplies(t, c, "worker-a try")
}

// A try's time the hub could not have from the agent (a window longer
// than any the engine sends, or a time ahead of now) is no time: nothing
// is kept until the window took the try back.
func TestATakeoverTakesNoTryTimeOutOfBounds(t *testing.T) {
	for name, edit := range map[string]func(*LogStep, time.Time){
		"a window too long": func(s *LogStep, _ time.Time) { s.Seconds = int((48 * time.Hour).Seconds()) },
		"a time ahead":      func(s *LogStep, now time.Time) { s.At = now.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker")
			c.byHost("worker-a").keptRes = true
			_, last := abandonedAt(t, c, 1)
			for i := range last[0].Steps {
				if last[0].Steps[i].Kind == StepSentTry {
					edit(&last[0].Steps[i], c.clock.Now())
				}
			}
			start := c.clock.Now()
			r := takenOver(t, c, last)
			wantOutcome(t, c, r, "worker-a confirmed")
			wantApplies(t, c, "worker-a try", "worker-a try", "worker-a no-reboot")
			if c.clock.Now().Sub(start) < time.Hour-time.Minute {
				t.Errorf("the try was kept or sent again before its window: %s after the takeover", c.clock.Now().Sub(start))
			}
		})
	}
}

// The settling time of an adopted try follows the controller manager's
// grace period, as the run's own does: a Ready condition read sooner could
// predate the try.
func TestATakeoverSettlesAsLongAsTheGracePeriod(t *testing.T) {
	const grace = "cluster:\n  controllerManager:\n    extraArgs:\n      node-monitor-grace-period: 2m\n"
	c := newCluster(t, "1.13", "cp", "worker")
	cp := c.byHost("cp-a")
	cp.active = patched(t, cp.active, grace)
	cp.stored = cp.active
	r, last := abandonedAt(t, c, 3)
	_ = r
	r = takenOver(t, c, last)
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed")
	var settled int
	for _, s := range r.Machines[1].Steps {
		if s.Kind == StepSettled && s.Outcome == OutcomeDone {
			settled = s.Seconds
		}
	}
	if want := int((2*time.Minute + GraceMargin).Seconds()); settled != want {
		t.Errorf("the adopted worker settled %d s, want %d", settled, want)
	}
}

// A takeover under a try that blinded the agent holds the cluster to the
// machines the run's last report names, not to what the agent lists now:
// the change is not kept.
func TestATakeoverHoldsTheSightOfTheRunItTakesOver(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	_, last := abandonedAt(t, c, 1)
	c.blind = true
	r := takenOver(t, c, last)
	for _, m := range r.Machines {
		if m.State == Confirmed {
			t.Errorf("%s keeps a change after which the agent lists it alone", m.Machine)
		}
	}
	if !strings.Contains(fmt.Sprint(r.Machines), string(GateMachinesNotListed)) {
		t.Errorf("no machine's log names the gate %s", GateMachinesNotListed)
	}
}

// A takeover refused whole still returns what the last report said of the
// machines: a machine it confirmed keeps the change.
func TestATakeoverRefusedWholeReturnsTheLastReport(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	cfg := Config{
		Open: c.open, Events: &events{}, Log: slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		APIAnswers: c.apiAnswers, APIServer: c, Roles: c,
		Now: c.clock.Now, Sleep: c.clock.Sleep,
	}
	long(&cfg)
	r, err := NewRequests(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in := linkclient.Intent{Patches: sysctl}
	last, refused := r.ApplyBatched(context.Background(), in, nil, 0, 0, nil, nil, nil, nil, nil)
	if refused != "" || len(last) != 2 || last[0].State != string(Confirmed) {
		t.Fatalf("the first run: %q %+v", refused, last)
	}
	last[1] = linkclient.MachineStep{Machine: last[1].Machine, State: string(Pending)}
	c.openErr = errors.New("the Talos API does not answer yet")
	for name, in := range map[string]linkclient.Intent{"unreachable": in, refusedIntentUnreadable: {Patches: "machine: ["}} {
		got, refused := r.ApplyTakeover(context.Background(), in, nil, 0, 0, nil, nil, nil, last, nil, nil)
		if refused != name || len(got) != 2 || got[0].State != string(Confirmed) || len(got[0].Steps) != len(last[0].Steps) {
			t.Errorf("refused %q with %+v, want %q with the last report", refused, got, name)
		}
	}
}
