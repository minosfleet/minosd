package apply

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// abandonedAt runs the sysctl change on c and leaves the run to a
// takeover at the apply numbered at; it returns the run's report and the
// last report a hub would hold of it: the machine under the try applying,
// with the steps the run had logged.
func abandonedAt(t *testing.T, c *cluster, at int) (Report, []MachineResult) {
	t.Helper()
	return abandonedWith(t, c, at, sysctl)
}

func abandonedWith(t *testing.T, c *cluster, at int, text string) (Report, []MachineResult) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, at
	ev := &events{}
	r := c.engineWith(t, ev, long).rollout(ctx, parts(t, "1.13", text), nil, Batch{}, nil)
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
	if at, _, w := lastTry(last[0], DefaultApplyTimeout); at.IsZero() || w <= 0 {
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

// Without a kept configuration (the run taken over was of an agent that did
// not keep one before its try) a try that went back since the boot reads as
// pending: the takeover runs the machine as any rollout does, and that
// refuses it.
func TestATakeoverOfATryGoneBackSinceTheBootRefusesAsAnyRollout(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	_, last := abandonedAt(t, c, 1)
	c.byHost("worker-a").keptRes = false
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a rolledBack tryPending")
	wantApplies(t, c, "worker-a try")
}

// A run lost at any point after a boot is taken over to its end: the
// machine keeps what it ran before the first try.
func TestATakeoverAfterABoot(t *testing.T) {
	for at, want := range map[int][]string{
		1: {"worker-a no-reboot", "worker-a try", "worker-a no-reboot"},
		2: {"worker-a no-reboot", "worker-a try", "worker-a try", "worker-a no-reboot"},
	} {
		c := newCluster(t, "1.13", "worker")
		c.byHost("worker-a").booted()
		_, last := abandonedAt(t, c, at)
		if last[0].State == Refused && last[0].Reason == ReasonCanceled {
			// Lost before its try: the hub's last report still says pending.
			last[0] = MachineResult{Machine: last[0].Machine, State: Pending}
		}
		c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
		r := takenOver(t, c, last)
		wantOutcome(t, c, r, "worker-a confirmed")
		wantApplies(t, c, want...)
	}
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
	b := c.byHost("worker-b")
	b.active, b.stored = c.was[b.addr], c.was[b.addr]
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

// chosenOf are the machines of a report the request chose.
func chosenOf(ms []linkclient.MachineStep) []linkclient.MachineStep {
	return slices.DeleteFunc(slices.Clone(ms), func(m linkclient.MachineStep) bool { return m.State == string(NotChosen) })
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
	r.ApplyBatched(ctx, linkclient.Intent{Contract: "1.13", Patches: sysctl}, c.listed(), 0, 0, nil, c.shownFirst(parts(t, "1.13", sysctl)), nil, func(ms []linkclient.MachineStep) { last = chosenOf(ms) }, nil)
	c.abandon, c.cancelAt = nil, 0
	if len(last) != 2 || last[0].State != string(Applying) || len(last[0].Steps) == 0 {
		t.Fatalf("the last report the hub took: %+v", last)
	}
	var first []linkclient.MachineStep
	ms, refused := r.ApplyTakeover(context.Background(), linkclient.Intent{Contract: "1.13", Patches: sysctl}, c.listed(), 0, 0, nil, c.shownFirst(parts(t, "1.13", sysctl)), nil, last, func(ms []linkclient.MachineStep) {
		if first == nil {
			first = chosenOf(ms)
		}
	}, nil)
	ms = chosenOf(ms)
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
	text := sysctl + grace
	_, last := abandonedWith(t, c, 3, text)
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Key = hubKey })
	r := e.rollout(context.Background(), parts(t, "1.13", text), nil, Batch{Last: last, Values: c.valuesOf(t, text)}, nil)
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

// A takeover under a try that blinded the agent keeps nothing: a request
// whose other machines are gone from the agent's list is refused whole, and
// one of the machine under the try alone is held to the machines the run's
// last report names, not to what the agent lists now.
func TestATakeoverHoldsTheSightOfTheRunItTakesOver(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	_, last := abandonedAt(t, c, 1)
	c.blind = true
	r := takenOver(t, c, last)
	if r.Refused != ReasonChosenGone || len(r.Machines) != 0 {
		t.Errorf("refused %q with %v, want %s", r.Refused, outcome(c, r), ReasonChosenGone)
	}
	alone := c.byHost("worker-a").addr
	r = c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Key = hubKey }).rollout(context.Background(), parts(t, "1.13", sysctl), []string{alone},
		Batch{Last: last, Values: c.sysctlValues(t)}, nil)
	wantOutcome(t, c, r, "worker-a failed notJudged")
	wantApplies(t, c, "worker-a try")
}

// lagging makes the last report one the hub took before the word of the
// host's end reached it: the machine is still applying there.
func lagging(c *cluster, last []MachineResult, host string) {
	for i := range last {
		if c.nodes[last[i].Machine].hostname == host {
			last[i].State, last[i].Reason, last[i].Ended = Applying, "", time.Time{}
		}
	}
}

// A takeover that stops before a machine's turn never says of a machine it
// was left under a try that nothing was done to it: one that keeps the
// change is confirmed, whatever stopped the rollout, with nothing sent.
func TestATakeoverThatStopsEarlyJudgesTheMachineItWasLeft(t *testing.T) {
	kept := []string{"cp-a try", "cp-a no-reboot", "worker-b try", "worker-b no-reboot"}
	for name, tc := range map[string]struct {
		stop func(c *cluster)
		ask  func(context.Context) error
		want []string
	}{
		"another machine cannot be read": {
			stop: func(c *cluster) { c.byHost("worker-c").failReadsFrom = c.byHost("worker-c").reads + 1 },
			want: []string{"cp-a confirmed", "worker-b confirmed", "worker-c refused unreachable"},
		},
		"a control plane is not healthy": {
			stop: func(c *cluster) { c.byHost("cp-a").sickBefore = true },
			want: []string{"cp-a confirmed", "worker-b confirmed", "worker-c skipped controlPlanesUnhealthy"},
		},
		"the run is called off": {
			ask:  func(context.Context) error { return context.Canceled },
			want: []string{"cp-a confirmed", "worker-b confirmed", "worker-c skipped canceled"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "worker", "worker")
			_, last := abandonedAt(t, c, 4)
			wantApplies(t, c, kept...)
			lagging(c, last, "worker-b")
			if tc.stop != nil {
				tc.stop(c)
			}
			r := batched(t, c, Batch{Last: last}, tc.ask)
			wantOutcome(t, c, r, tc.want...)
			wantApplies(t, c, kept...)
		})
	}
}

// The same stops with the try still pending: nothing more is kept once the
// run is called off or a control plane is not healthy, the machine is read
// until Talos took the try back, and it is said so.
func TestATakeoverThatStopsEarlyKeepsNoTry(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx  context.Context
		stop func(c *cluster)
		ask  func(context.Context) error
		why  string
	}{
		"called off before it began":     {ctx: canceled, why: "canceled"},
		"called off at the ask":          {ask: func(context.Context) error { return context.Canceled }, why: "canceled"},
		"a control plane is not healthy": {stop: func(c *cluster) { c.byHost("cp-a").sickBefore = true }, why: "controlPlanesUnhealthy"},
		"neither is another machine read": {stop: func(c *cluster) {
			c.byHost("cp-a").sickBefore = true
			c.byHost("worker-c").failReadsFrom = c.byHost("worker-c").reads + 1
		}, why: "controlPlanesUnhealthy"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "worker", "worker")
			c.byHost("worker-b").keptRes = true
			_, last := abandonedAt(t, c, 3)
			tried := []string{"cp-a try", "cp-a no-reboot", "worker-b try"}
			wantApplies(t, c, tried...)
			if tc.stop != nil {
				tc.stop(c)
			}
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			r := c.engineWith(t, &events{}, long).rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last}, tc.ask)
			if got := outcome(c, r)[1]; got != "worker-b rolledBack "+tc.why {
				t.Errorf("the machine under the try ended %q", got)
			}
			wantApplies(t, c, tried...)
			if n := c.byHost("worker-b"); !sameConfig(n.active, n.stored) {
				t.Error("the machine still runs the try")
			}
		})
	}
}

// A takeover that is itself left to the next one, before the turn of the
// machine under the try, sends nothing and writes no Event of an end.
func TestATakeoverLeftToAnotherWritesNoEnd(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	_, last := abandonedAt(t, c, 1)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ev := &events{}
	c.engineWith(t, ev, long).rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last}, func(ctx context.Context) error {
		cancel(ErrAbandoned)
		return ctx.Err()
	})
	wantApplies(t, c, "worker-a try")
	for _, s := range ev.steps {
		t.Errorf("an Event was written: %+v", s)
	}
}

// Several workers of a batch were left under their tries and the first one
// judged is not healthy: the others are judged too, not skipped.
func TestATakeoverJudgesTheWholeBatchItWasLeft(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker")
	r := batched(t, c, Batch{Count: 2}, nil)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed", "worker-c confirmed")
	last := r.Machines
	lagging(c, last, "worker-b")
	lagging(c, last, "worker-c")
	c.byHost("worker-b").failReadsFrom = c.byHost("worker-b").reads + 1
	n := len(c.applies)
	r = batched(t, c, Batch{Count: 2, Last: last}, nil)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b failed unreachable", "worker-c confirmed")
	if len(c.applies) != n {
		t.Errorf("sent %v", c.applies[n:])
	}
}

// labelsRun runs a text and a layer that selects by a label on c.
func labelsRun(t *testing.T, c *cluster, last []MachineResult) Report {
	t.Helper()
	ps, err := compare.Parts(linkclient.Intent{Contract: "1.13", Patches: sysctl, Version: 5, Layers: []linkclient.Layer{
		{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"minosd.io/pool": "a"}, Patches: set("minosd.io/layer", "pool")}}})
	if err != nil {
		t.Fatal(err)
	}
	return c.engineWith(t, &events{}, long).rollout(context.Background(), ps, nil, Batch{Last: last}, nil)
}

func failLabels(c *cluster, host string) {
	labelsMu.Lock()
	defer labelsMu.Unlock()
	labelsFail[c.byHost(host).addr] = true
}

// A machine the last report says confirmed stays confirmed when its labels
// cannot be read at the takeover, and the rest goes on.
func TestATakeoverAsksNothingOfAMachineThatEnded(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "worker", "worker")
	last := labelsRun(t, c, nil).Machines
	last[1].State, last[1].Reason, last[1].Steps = Pending, "", nil
	failLabels(c, "worker-a")
	r := labelsRun(t, c, last)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b refused noChange")
}

// When the labels of a machine cannot be read at a takeover, no other one
// begins, and a machine left under a try is still judged on its own
// labels. Its own unread, nobody can say what it is to hold: it failed, it
// was not refused.
func TestATakeoverWithoutTheLabelsOfAMachine(t *testing.T) {
	for host, want := range map[string][]string{
		"worker-a": {"worker-a refused labelsUnknown", "worker-b confirmed", "worker-c skipped halted"},
		"worker-b": {"worker-a skipped halted", "worker-b failed labelsUnknown", "worker-c skipped halted"},
		"worker-c": {"worker-a skipped halted", "worker-b confirmed", "worker-c refused labelsUnknown"},
	} {
		t.Run(host, func(t *testing.T) {
			resetLabels(t)
			c := newCluster(t, "1.13", "worker", "worker", "worker")
			last := labelsRun(t, c, nil).Machines
			lagging(c, last, "worker-b")
			for _, i := range []int{0, 2} {
				last[i].State, last[i].Reason, last[i].Steps = Pending, "", nil
			}
			failLabels(c, host)
			wantOutcome(t, c, labelsRun(t, c, last), want...)
		})
	}
}

// A takeover refused whole still returns what the last report said of the
// machines: a machine it confirmed keeps the change. The agent's run gives
// the end the form the hub takes.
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
	in := linkclient.Intent{Contract: "1.13", Patches: sysctl}
	last, refused := r.ApplyBatched(context.Background(), in, c.listed(), 0, 0, nil, c.shownFirst(parts(t, "1.13", sysctl)), nil, nil, nil)
	last = chosenOf(last)
	if refused != "" || len(last) != 2 || last[0].State != string(Confirmed) {
		t.Fatalf("the first run: %q %+v", refused, last)
	}
	last[1] = linkclient.MachineStep{Machine: last[1].Machine, State: string(Pending)}
	c.openErr = errors.New("the Talos API does not answer yet")
	for name, in := range map[string]linkclient.Intent{"unreachable": in, refusedIntentUnreadable: {Contract: "1.13", Patches: "machine: ["}} {
		got, refused := r.ApplyTakeover(context.Background(), in, c.listed(), 0, 0, nil, c.shownFirst(parts(t, "1.13", sysctl)), nil, last, nil, nil)
		got = chosenOf(got)
		if refused != name || len(got) != 2 || got[0].State != string(Confirmed) || len(got[0].Steps) != len(last[0].Steps) {
			t.Errorf("refused %q with %+v, want %q with the last report", refused, got, name)
		}
	}
}

// The session ended after the try was sent and before the hub took a word
// of it: the last report shows the machine waiting. The try is the
// request's own all the same: it is left to its window, for nobody knows
// when it was sent, and the machine is then run again.
func TestATakeoverKnowsATryTheLastReportDoesNotTellOf(t *testing.T) {
	left := func(t *testing.T) (*cluster, *fnode, []MachineResult) {
		c := newCluster(t, "1.13", "worker", "worker")
		_, last := abandonedAt(t, c, 1)
		last[0].State, last[0].Steps = Pending, nil
		return c, c.byHost("worker-a"), last
	}
	t.Run("the request's own", func(t *testing.T) {
		c, _, last := left(t)
		until := c.byHost("worker-a").tryUntil
		wantOutcome(t, c, takenOver(t, c, last), "worker-a confirmed", "worker-b confirmed")
		wantApplies(t, c, "worker-a try", "worker-a try", "worker-a no-reboot", "worker-b try", "worker-b no-reboot")
		if until.IsZero() || c.tries[1].Before(until) {
			t.Errorf("the second try was sent at %s, the first one's window ended at %s", c.tries[1], until)
		}
	})
	t.Run("another's", func(t *testing.T) {
		c, n, last := left(t)
		n.active = n.other
		wantOutcome(t, c, takenOver(t, c, last), "worker-a refused tryPending", "worker-b skipped halted")
		wantApplies(t, c, "worker-a try")
	})
	t.Run("in a run that is none's successor", func(t *testing.T) {
		c, _, _ := left(t)
		wantOutcome(t, c, batched(t, c, Batch{}, nil), "worker-a refused tryPending", "worker-b skipped halted")
		wantApplies(t, c, "worker-a try")
	})
}

// leftControlPlane runs text on a cluster of one control plane and leaves
// it to a takeover at its first try; next is that takeover.
func leftControlPlane(t *testing.T, text string) (c *cluster, last []MachineResult, next func() Report) {
	t.Helper()
	c = newCluster(t, "1.13", "cp")
	parts := parts(t, "1.13", text)
	values := c.valuesOf(t, text)
	set := func(cfg *Config) { long(cfg); cfg.Key = hubKey }
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, 1
	last = c.engineWith(t, &events{}, set).rollout(ctx, parts, nil, Batch{Values: values}, nil).Machines
	c.abandon, c.cancelAt = nil, 0
	lagging(c, last, "cp-a")
	return c, last, func() Report {
		return c.engineWith(t, &events{}, set).rollout(context.Background(), parts, nil, Batch{Values: values, Last: last}, nil)
	}
}

// A change that restarts a control plane's pods is not tried again by a
// takeover that cannot keep its try, whether the try went back before the
// takeover or during it: a session lost with the API server would be lost
// again, for a second window. Any other change is.
func TestATakeoverDoesNotTryAControlPlanesPodsTwice(t *testing.T) {
	widen(t, clusterAllowed...)
	for name, left := range map[string]func(c *cluster, last []MachineResult){
		"went back before": func(c *cluster, _ []MachineResult) {
			c.clock.Sleep(context.Background(), 3*time.Hour) //nolint:errcheck // the test's clock
		},
		"pending, its time not known": func(_ *cluster, last []MachineResult) {
			last[0].Steps = []LogStep{{Kind: StepReadAgain, Outcome: OutcomeDone}}
		},
		"pending, the last report before it": func(_ *cluster, last []MachineResult) { last[0].State, last[0].Steps = Pending, nil },
	} {
		for text, want := range map[string]string{bogus: "cp-a rolledBack windowExpired", sysctl: "cp-a confirmed"} {
			t.Run(name+", "+want, func(t *testing.T) {
				c, last, next := leftControlPlane(t, text)
				left(c, last)
				wantOutcome(t, c, next(), want)
				if text == bogus {
					wantApplies(t, c, "cp-a try")
				}
			})
		}
	}
	t.Run("pending, what it held before not known", func(t *testing.T) {
		// Of a change that restarts nothing too: nobody can tell.
		c, last, next := leftControlPlane(t, sysctl)
		last[0].Steps = []LogStep{{Kind: StepReadAgain, Outcome: OutcomeDone}}
		c.byHost("cp-a").keptRes = false
		wantOutcome(t, c, next(), "cp-a rolledBack windowExpired")
		wantApplies(t, c, "cp-a try")
	})
	t.Run("nothing kept since the boot", func(t *testing.T) {
		c, _, next := leftControlPlane(t, bogus)
		c.clock.Sleep(context.Background(), 3*time.Hour) //nolint:errcheck // the test's clock
		c.byHost("cp-a").keptRes = false
		wantOutcome(t, c, next(), "cp-a rolledBack windowExpired")
		wantApplies(t, c, "cp-a try")
	})
}

// A machine whose try went back, before the takeover or during it, and that
// may then not be tried again, was sent something: it is rolled back, not
// refused.
func TestATakeoverSaysRolledBackOfAMachineItMayNotTryAgain(t *testing.T) {
	for name, left := range map[string]func(c *cluster, last []MachineResult){
		"went back before": func(c *cluster, _ []MachineResult) {
			c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
		},
		"pending, its time not known": func(_ *cluster, last []MachineResult) {
			last[0].Steps = []LogStep{{Kind: StepReadAgain, Outcome: OutcomeDone}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker")
			_, last := abandonedAt(t, c, 1)
			left(c, last)
			c.byHost("worker-a").sickBefore = true
			wantOutcome(t, c, takenOver(t, c, last), "worker-a rolledBack notHealthyBefore")
			wantApplies(t, c, "worker-a try")
		})
	}
}

// A machine whose try went back and that holds the intent by the time it is
// looked at again needs nothing: no change, not rolled back, which would
// fail the request.
func TestAMachineThatHoldsTheIntentAfterItsTryIsNoChange(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	e := c.engineWith(t, &events{}, long)
	m := MachineResult{Machine: c.byHost("worker-a").addr}
	for why, want := range map[Reason]State{ReasonNoChange: Refused, ReasonNotHealthy: RolledBack} {
		if r := e.refused(context.Background(), m, target{wentBack: true}, why); r.State != want || r.Reason != why {
			t.Errorf("%s: ended %s %s, want %s", why, r.State, r.Reason, want)
		}
	}
}

// A machine is told of as applying before its try is sent. When the session
// ended in between, nothing was sent: the machine is judged as one never
// tried, refused where it may not be, and a control plane gets its first try.
func TestATakeoverOfAMachineNothingWasSentTo(t *testing.T) {
	widen(t, clusterAllowed...)
	last := func(n *fnode) []MachineResult {
		return []MachineResult{{Machine: n.addr, ControlPlane: n.cp, State: Applying, Steps: []LogStep{
			{Kind: StepPlanned, Outcome: OutcomeDone, At: time.Unix(1, 0)}, {Kind: StepReadConfig, Outcome: OutcomeDone, At: time.Unix(2, 0)}}}}
	}
	for name, tc := range map[string]struct {
		set  func(n *fnode)
		want string
	}{
		"ill":                         {set: func(n *fnode) { n.sickBefore = true }, want: "worker-a refused notHealthyBefore"},
		"nothing kept since the boot": {set: func(n *fnode) { n.keptRes = false }, want: "worker-a refused tryPending"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker")
			n := c.byHost("worker-a")
			tc.set(n)
			wantOutcome(t, c, takenOver(t, c, last(n)), tc.want)
			wantApplies(t, c)
		})
	}
	t.Run("a control plane's pods", func(t *testing.T) {
		c := newCluster(t, "1.13", "cp")
		set := func(cfg *Config) { long(cfg); cfg.Key = hubKey }
		c.engineWith(t, &events{}, set).rollout(context.Background(), parts(t, "1.13", bogus), nil,
			Batch{Values: c.valuesOf(t, bogus), Last: last(c.byHost("cp-a"))}, nil)
		if len(c.applies) == 0 {
			t.Error("the change was not tried")
		}
	})
}

// A try no report told of counts: when the session that ran the machine
// again is gone too, a third one does not try it once more.
func TestATryTheReportsDidNotTellOfCounts(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	_, last := abandonedAt(t, c, 1)
	last[0].State, last[0].Steps = Pending, nil
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, 2
	last = c.engineWith(t, &events{}, long).rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last}, nil).Machines
	c.abandon, c.cancelAt = nil, 0
	lagging(c, last, "worker-a")
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	wantOutcome(t, c, takenOver(t, c, last), "worker-a rolledBack windowExpired")
	wantApplies(t, c, "worker-a try", "worker-a try")
}

// With the engine's own times: the session gone right after an ordinary
// change's try, the machine healthy all along. The next one there soon
// after keeps the try. One that comes too late to judge it in its window
// does not call the machine unhealthy: the try goes back, only then the
// machine is run again, and the rollout goes on.
func TestATakeoverConfirmsAHealthyMachineWithTheDefaultTimes(t *testing.T) {
	kept := []string{"worker-a try", "worker-a no-reboot", "worker-b try", "worker-b no-reboot"}
	again := append([]string{"worker-a try"}, kept...)
	for gone, want := range map[time.Duration][]string{
		0: kept, 5 * time.Second: kept, 15 * time.Second: kept,
		20 * time.Second: again, 25 * time.Second: again, 60 * time.Second: again, 120 * time.Second: again, 145 * time.Second: again, 160 * time.Second: again,
	} {
		t.Run(gone.String(), func(t *testing.T) {
			c := newCluster(t, "1.13", "worker", "worker")
			c.byHost("worker-a").keptRes = true
			last, began := leftWithDefaults(t, c, 0)
			c.clock.Sleep(context.Background(), gone) //nolint:errcheck // the test's clock
			r := defaults(t, c, context.Background(), last)
			wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed")
			wantApplies(t, c, want...)
			if len(want) == len(again) && len(c.tries) > 1 && c.tries[1].Before(began.Add(DefaultWindow)) {
				t.Errorf("the second try was sent %s after the first, whose window is %s", c.tries[1].Sub(began), DefaultWindow)
			}
		})
	}
}

// lateTakeover is a run whose machine under the try cannot be judged in
// what is left of its window; ctx is the takeover's, ask answers for its
// term, and slept, when not nil, is called after each of its waits.
func lateTakeover(t *testing.T, ctx context.Context, ev *events, ask func(*cluster) error, slept func(*cluster)) (*cluster, Report) {
	t.Helper()
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	c.byHost("worker-b").keptRes = true
	actx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt = cancel, 3
	last := defaults(t, c, actx, nil).Machines
	c.abandon, c.cancelAt = nil, 0
	lagging(c, last, "worker-b")
	last[2].State, last[2].Reason, last[2].Steps = Pending, "", nil
	c.clock.Sleep(context.Background(), time.Minute) //nolint:errcheck // the test's clock
	e := c.engineWith(t, ev, func(cfg *Config) {
		cfg.Key = hubKey
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			err := c.clock.Sleep(ctx, d)
			if slept != nil {
				slept(c)
			}
			return err
		}
	})
	r := e.rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last, Values: c.sysctlValues(t)}, func(context.Context) error { return ask(c) })
	return c, r
}

// After the wait for a try to go back, a machine is run again only as any
// machine begins: with the run's term, and a worker with healthy control
// planes. Otherwise it ends rolled back, with nothing sent.
func TestATakeoverAsksAgainBeforeItRunsAMachineAgain(t *testing.T) {
	tried := []string{"cp-a try", "cp-a no-reboot", "worker-b try"}
	t.Run("the term is lost", func(t *testing.T) {
		c, r := lateTakeover(t, context.Background(), &events{}, func(c *cluster) error {
			if c.byHost("worker-b").tryUntil.After(c.clock.Now()) {
				return nil
			}
			return context.Canceled
		}, nil)
		wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack canceled", "worker-c skipped halted")
		wantApplies(t, c, tried...)
	})
	t.Run("a control plane is not healthy", func(t *testing.T) {
		c, r := lateTakeover(t, context.Background(), &events{}, func(c *cluster) error {
			c.byHost("cp-a").sickBefore = !c.byHost("worker-b").tryUntil.After(c.clock.Now())
			return nil
		}, nil)
		wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack controlPlanesUnhealthy", "worker-c skipped halted")
		wantApplies(t, c, tried...)
	})
}

// Called off while it waits for a try to go back, a takeover still reads
// the machine until it did, and says so; left to the next session, it
// writes nothing.
func TestATakeoverCalledOffWhileATryGoesBack(t *testing.T) {
	for name, tc := range map[string]struct {
		cause error
		want  string
	}{
		"called off":              {nil, "worker-b rolledBack canceled"},
		"left to another session": {ErrAbandoned, "worker-b failed canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			ev := &events{}
			c, r := lateTakeover(t, ctx, ev, func(*cluster) error { return nil }, func(c *cluster) {
				if c.clock.Now().Sub(c.tried) > 100*time.Second {
					cancel(tc.cause)
				}
			})
			if got := outcome(c, r)[1]; got != tc.want {
				t.Errorf("the machine under the try ended %q, want %q", got, tc.want)
			}
			wantApplies(t, c, "cp-a try", "cp-a no-reboot", "worker-b try")
			if tc.cause != nil && len(ev.steps) != 0 {
				t.Errorf("Events were written: %+v", ev.steps)
			}
		})
	}
}

// However many sessions take a rollout over, a machine is run again once:
// the second session is gone while it waits for the try to go back, the
// third right after it tried again, and the fourth comes too late to judge
// that try.
func TestAChainOfTakeoversTriesAMachineTwiceAtMost(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c, r := lateTakeover(t, ctx, &events{}, func(*cluster) error { return nil }, func(c *cluster) {
		if c.clock.Now().Sub(c.tried) > 100*time.Second {
			cancel(ErrAbandoned)
		}
	})
	left := func(r Report) []MachineResult {
		last := r.Machines
		lagging(c, last, "worker-b")
		last[2].State, last[2].Reason, last[2].Steps = Pending, "", nil
		return last
	}
	third, gone := context.WithCancelCause(context.Background())
	defer gone(nil)
	c.abandon, c.cancelAt = gone, len(c.applies)+1
	r = defaults(t, c, third, left(r))
	c.abandon, c.cancelAt = nil, 0
	twice := []string{"cp-a try", "cp-a no-reboot", "worker-b try", "worker-b try"}
	wantApplies(t, c, twice...)
	c.clock.Sleep(context.Background(), time.Minute) //nolint:errcheck // the test's clock
	r = defaults(t, c, context.Background(), left(r))
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack windowExpired", "worker-c skipped halted")
	wantApplies(t, c, twice...)
}

// A machine that is not run again after the wait is said to be back only
// when it holds what it held before the try. Someone else's configuration,
// kept during the wait, is said to be that, also when nothing was kept
// since the machine's boot and what it held before cannot be read.
func TestATakeoverSaysOfAMachineChangedInTheWaitThatItIs(t *testing.T) {
	for name, tc := range map[string]struct {
		booted, changed bool
		want            string
	}{
		"changed by someone else":                                 {changed: true, want: "worker-b failed overwritten"},
		"nothing kept since the boot, taken back":                 {booted: true, want: "worker-b rolledBack canceled"},
		"nothing kept since the boot and changed by someone else": {booted: true, changed: true, want: "worker-b failed overwritten"},
	} {
		t.Run(name, func(t *testing.T) {
			waited := false
			c, r := lateTakeover(t, context.Background(), &events{}, func(c *cluster) error {
				if waited {
					return context.Canceled // the term is lost: not run again
				}
				c.byHost("worker-b").keptRes = !tc.booted
				return nil
			}, func(c *cluster) {
				if n := c.byHost("worker-b"); !waited && tc.changed {
					n.active, n.stored, n.keptRes, n.tryUntil = n.other, n.other, true, time.Time{}
					n.activeVersion++
				}
				waited = true
			})
			if got := outcome(c, r)[1]; got != tc.want {
				t.Errorf("the machine under the try ended %q, want %q", got, tc.want)
			}
			wantApplies(t, c, "cp-a try", "cp-a no-reboot", "worker-b try")
		})
	}
}

// Workers of one batch left under their tries: the first one's settling
// time uses up what the others had left. They are run again, and none is
// called unhealthy.
func TestATakeoverConfirmsABatchLeftUnderItsTries(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker", "worker")
	for _, n := range c.nodes {
		n.keptRes = true
	}
	parts := parts(t, "1.13", sysctl)
	run := func(ctx context.Context, last []MachineResult) Report {
		return c.engineWith(t, &events{}, func(*Config) {}).rollout(ctx, parts, nil, Batch{Count: 2, Last: last}, nil)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	// The two tries of the batch are held until both were sent; the session
	// is gone then.
	c.x = newExt()
	c.x.groups = []int{1, 2}
	c.abandon, c.cancelAt = cancel, 4
	last := run(ctx, nil).Machines
	c.abandon, c.cancelAt = nil, 0
	lagging(c, last, "worker-b")
	lagging(c, last, "worker-c")
	for _, h := range []string{"worker-b", "worker-c"} {
		if c.byHost(h).tryUntil.IsZero() {
			t.Fatalf("%s is not under a try: %v", h, c.applies)
		}
	}
	r := run(context.Background(), last)
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b confirmed", "worker-c confirmed")
	// One of the two is judged in its window, the other is run again.
	if n := len(c.tries); n != 4 {
		t.Errorf("%d tries were sent, want 4: %v", n, c.applies)
	}
}

func defaults(t *testing.T, c *cluster, ctx context.Context, last []MachineResult) Report {
	t.Helper()
	b := Batch{Last: last}
	if last != nil {
		b.Values = c.sysctlValues(t)
	}
	return c.engineWith(t, &events{}, func(cfg *Config) { cfg.Key = hubKey }).rollout(ctx, parts(t, "1.13", sysctl), nil, b, nil)
}

// leftWithDefaults leaves a run with the engine's own times under its
// first try, whose answer took slow, and returns the last report and the
// time Talos began the try's window.
func leftWithDefaults(t *testing.T, c *cluster, slow time.Duration) ([]MachineResult, time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	c.abandon, c.cancelAt, c.slowTry = cancel, 1, slow
	last := defaults(t, c, ctx, nil).Machines
	c.abandon, c.cancelAt, c.slowTry = nil, 0, 0
	lagging(c, last, "worker-a")
	for i := 1; i < len(last); i++ {
		last[i].State, last[i].Reason, last[i].Steps = Pending, "", nil
	}
	return last, c.tried
}

// A try whose answer came late began its window long before the answer.
// Whenever the next session comes, with the earlier pod's clock ahead by
// up to clockSkew, and also from a report whose log lacks the step before
// the try, the try is kept only with the window's margin left.
func TestATakeoverNeverKeepsALateAnsweredTryPastItsWindow(t *testing.T) {
	if neverKeptPastItsWindow(t, 15*time.Second) == 0 {
		t.Error("no try was kept: nothing was shown")
	}
}

// The same of a try answered at once.
func TestATakeoverNeverKeepsATryAnsweredAtOncePastItsWindow(t *testing.T) {
	if neverKeptPastItsWindow(t, 0) == 0 {
		t.Error("no try was kept: nothing was shown")
	}
}

// A try answered at the last moment the engine waits for is not kept by a
// takeover at all. Of its window of 150 s the answer took 30 and the margin
// is 30: at best 90 s are left, when the earlier pod's clock was ahead by
// what the takeover takes off for it. The settling time of 80 s and three
// reads, 5 s apart, take 95.
func TestATakeoverKeepsNoTryAnsweredAtTheLast(t *testing.T) {
	if n := neverKeptPastItsWindow(t, DefaultApplyTimeout); n > 0 {
		t.Errorf("%d tries were kept, with too little of their window left to judge them", n)
	}
}

// neverKeptPastItsWindow holds the rule for one delay of the answer, and
// returns how many tries were kept. Each delay is a test of its own: in one
// they were the longest of the package, which CI's shards split by test.
func neverKeptPastItsWindow(t *testing.T, slow time.Duration) int {
	t.Helper()
	keeps := 0
	for _, skew := range []time.Duration{0, clockSkew} {
		for _, whole := range []bool{true, false} {
			for gone := time.Duration(0); gone <= 42*time.Second; gone += 3 * time.Second {
				c := newCluster(t, "1.13", "worker")
				c.byHost("worker-a").keptRes = true
				last, began := leftWithDefaults(t, c, slow)
				var steps []LogStep
				for _, s := range last[0].Steps {
					s.At = s.At.Add(skew)
					if whole || s.Kind == StepSentTry {
						steps = append(steps, s)
					}
				}
				last[0].Steps = steps
				c.clock.Sleep(context.Background(), gone) //nolint:errcheck // the test's clock
				c.keeps = nil
				defaults(t, c, context.Background(), last)
				for i, at := range c.keeps {
					if i > 0 || len(c.applies) > 2 {
						break // of a second try, after the first went back
					}
					keeps++
					if late := at.Sub(began.Add(DefaultWindow - DefaultMargin)); late > 0 {
						t.Errorf("answer after %s, the clock %s ahead, the step before %v, gone %s: kept %s into the margin of the try's window", slow, skew, whole, gone, late)
					}
				}
			}
		}
	}
	return keeps
}

// The step before the try is noted before Talos is asked: the takeover's
// count of the window rests on it.
func TestTheStepBeforeATryIsNotedBeforeItIsSent(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	last, began := leftWithDefaults(t, c, 20*time.Second)
	at, begun, window := lastTry(last[0], DefaultApplyTimeout)
	if begun.IsZero() || begun.After(began) || began.Sub(begun) > time.Second || !at.After(began) || window != DefaultWindow {
		t.Errorf("the try began at %s; its log gives %s, answered %s, window %s", began, begun, at, window)
	}
}

// A run called off after a machine may begin and before it is judged:
// its try went back, and it is not run again.
func TestATakeoverCalledOffAtAMachineSendsNoNewTry(t *testing.T) {
	c := newCluster(t, "1.13", "cp")
	c.byHost("cp-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	c.clock.Sleep(context.Background(), 3*time.Hour) //nolint:errcheck // the test's clock
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := c.engineWith(t, &events{}, long).rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last}, func(context.Context) error {
		cancel()
		return nil
	})
	wantOutcome(t, c, r, "cp-a rolledBack windowExpired")
	wantApplies(t, c, "cp-a try")
}

// A rollout halted before any machine began asks for its term before it
// keeps a try it was left, as before any machine: once, and refused it
// keeps none.
func TestAHaltedTakeoverAsksBeforeItKeepsATry(t *testing.T) {
	for name, tc := range map[string]struct {
		answer error
		want   string
	}{
		"the term holds":   {nil, "worker-b confirmed"},
		"the term is lost": {context.Canceled, "worker-b rolledBack canceled"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "worker", "worker")
			c.byHost("worker-b").keptRes = true
			_, last := abandonedAt(t, c, 3)
			lagging(c, last, "cp-a") // two machines to judge
			c.byHost("worker-c").failReadsFrom = c.byHost("worker-c").reads + 1
			asked := 0
			r := batched(t, c, Batch{Last: last}, func(context.Context) error { asked++; return tc.answer })
			if got := outcome(c, r)[1]; got != tc.want || asked != 1 {
				t.Errorf("asked %d times, the machine under the try ended %q, want %q", asked, got, tc.want)
			}
		})
	}
}

// A machine that kept nothing since its boot, left to the window of its
// try: taken back by Talos it is rolled back, and changed by someone else it
// is overwritten, never the other way round.
func TestATryLeftToItsWindowOnAMachineThatKeptNothingSinceItsBoot(t *testing.T) {
	for name, tc := range map[string]struct {
		changed, unread bool
		want            string
	}{
		"taken back by Talos":                    {want: "worker-a rolledBack canceled"},
		"changed by someone else":                {changed: true, want: "worker-a failed overwritten"},
		"what it keeps is not read":              {unread: true, want: "worker-a failed rollbackNotSeen"},
		"changed, and what it keeps is not read": {changed: true, unread: true, want: "worker-a failed rollbackNotSeen"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker")
			_, last := abandonedAt(t, c, 1)
			n := c.byHost("worker-a")
			n.keptRes = false // an agent before keepRunning, after a boot
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			e := c.engineWith(t, &events{}, func(cfg *Config) {
				long(cfg)
				cfg.Sleep = func(_ context.Context, d time.Duration) error {
					err := c.clock.Sleep(context.Background(), d)
					if tc.changed && !n.keptRes {
						c.mu.Lock()
						n.active, n.stored, n.keptRes, n.tryUntil = n.other, n.other, true, time.Time{}
						n.activeVersion++
						c.mu.Unlock()
					}
					return err
				}
				if tc.unread {
					// The first stored read is the takeover's own.
					open, reads := cfg.Open, 0
					cfg.Open = func(ctx context.Context) (Talos, error) {
						tl, err := open(ctx)
						return storedUnread{tl, &reads}, err
					}
				}
			})
			r := e.rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last}, nil)
			wantOutcome(t, c, r, tc.want)
			wantApplies(t, c, "worker-a try")
		})
	}
}

// A machine under a try whose layer does not reach it any more at the
// takeover (its label went meanwhile) was sent something: it is never said
// to be refused for no change, and the try, which is not what the intent
// gives it now, is not kept.
func TestATakeoverOfAMachineItsLayerDoesNotReachNow(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "worker", "worker")
	_, last := abandonedAt(t, c, 1)
	ps, err := compare.Parts(linkclient.Intent{Contract: "1.13", Version: 5, Layers: []linkclient.Layer{
		{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"minosd.io/pool": "gone"}, Patches: sysctl}}})
	if err != nil {
		t.Fatal(err)
	}
	r := c.engineWith(t, &events{}, long).rollout(context.Background(), ps, nil, Batch{Last: last}, nil)
	wantOutcome(t, c, r, "worker-a failed overwritten", "worker-b refused noChange")
	wantApplies(t, c, "worker-a try")
}

// The time of the pending try is the last one's only: a later try whose
// answer the report does not say leaves the time unknown, and counts.
func TestTheTimeOfATryIsTheLastOnes(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	about := LogStep{Kind: StepReadAgain, Outcome: OutcomeDone, At: at}
	sent := LogStep{Kind: StepSentTry, Outcome: OutcomeDone, At: at.Add(time.Second), Seconds: 150}
	early := LogStep{Kind: StepBuilt, Outcome: OutcomeDone, At: at.Add(-time.Hour)}
	read := LogStep{Kind: StepReadConfig, Outcome: OutcomeDone, At: at}
	back := LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, At: at.Add(3 * time.Minute)}
	failed := func(why Reason) LogStep {
		return LogStep{Kind: StepSentTry, Outcome: OutcomeFailed, Reason: why, At: at.Add(5 * time.Minute), Seconds: 150}
	}
	for name, tc := range map[string]struct {
		steps   []LogStep
		leftOut int
		known   bool
		tries   int
		begun   time.Duration // before the answer
	}{
		"answered":                         {[]LogStep{about, sent}, 0, true, 1, time.Second},
		"judged by a takeover since":       {[]LogStep{about, sent, read}, 0, true, 1, time.Second},
		"about to be sent":                 {[]LogStep{about}, 0, false, 1, 0},
		"a second one about to be sent":    {[]LogStep{about, sent, back, about}, 0, false, 2, 0},
		"the first one never answered":     {[]LogStep{about, read, about, sent}, 0, true, 2, time.Second},
		"neither answered":                 {[]LogStep{about, read, about}, 0, false, 2, 0},
		"the second one's answer lost":     {[]LogStep{about, sent, back, about, failed(ReasonAnswerLost)}, 0, false, 2, 0},
		"an answer lost, its start unsaid": {[]LogStep{about, sent, back, failed(ReasonAnswerLost)}, 0, false, 2, 0},
		"called off at the second one":     {[]LogStep{about, sent, back, about, failed(ReasonCanceled)}, 0, false, 2, 0},
		"Talos was busy, and then took it": {[]LogStep{about, failed(ReasonLocked), about, sent}, 0, true, 1, time.Second},
		"steps left out since":             {[]LogStep{about, sent, back}, 3, false, 2, 0},
		"steps left out before it":         {[]LogStep{early, sent}, 3, true, 2, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			got, begun, window := lastTry(MachineResult{Steps: tc.steps, StepsLeftOut: tc.leftOut}, 30*time.Second)
			if !got.IsZero() != tc.known || tc.known && (!begun.Equal(got.Add(-tc.begun)) || window != 150*time.Second) {
				t.Errorf("the try's time: %v begun %v window %v", got, begun, window)
			}
			if n := tryTimes(MachineResult{Steps: tc.steps, StepsLeftOut: tc.leftOut}); n != tc.tries {
				t.Errorf("%d tries, want %d", n, tc.tries)
			}
		})
	}
}

// storedUnread is a machine whose kept configuration is read once and then
// no more.
type storedUnread struct {
	Talos
	reads *int
}

func (s storedUnread) StoredConfig(ctx context.Context, a string) (agentdocs.Machine, bool, error) {
	if *s.reads++; *s.reads > 1 {
		return agentdocs.Machine{}, false, errors.New("the fake does not answer")
	}
	return s.Talos.StoredConfig(ctx, a)
}

// The same machine judged and found well, its try gone right before it is
// kept: a reboot took it back, or someone else kept another configuration.
func TestAKeepOnAMachineThatKeptNothingSinceItsBoot(t *testing.T) {
	for name, tc := range map[string]struct {
		changed bool
		want    string
	}{
		"rebooted":                {want: "worker-a rolledBack windowExpired"},
		"changed by someone else": {changed: true, want: "worker-a failed overwritten"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker")
			n := c.byHost("worker-a")
			was := n.active
			_, last := abandonedAt(t, c, 1)
			n.keptRes = false // an agent before keepRunning, after a boot
			gone := false
			e := c.engineWith(t, &events{}, func(cfg *Config) {
				long(cfg)
				cfg.Key = hubKey
				cfg.Sleep = func(ctx context.Context, d time.Duration) error {
					err := c.clock.Sleep(ctx, d)
					if !gone {
						gone = true
						c.mu.Lock()
						n.active, n.tryUntil, n.activeVersion = was, time.Time{}, 1
						if tc.changed {
							n.active, n.stored, n.keptRes = n.other, n.other, true
						}
						c.mu.Unlock()
					}
					return err
				}
			})
			r := e.rollout(context.Background(), parts(t, "1.13", sysctl), nil, Batch{Last: last, Values: c.sysctlValues(t)}, nil)
			wantOutcome(t, c, r, tc.want)
			wantApplies(t, c, "worker-a try")
		})
	}
}

// A try whose session was gone before its answer counts for every later
// session: a machine is tried twice at most, whoever takes the run over.
func TestATryNeverAnsweredCountsForTheThirdSession(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").keptRes = true
	_, last := abandonedAt(t, c, 1)
	i := slices.IndexFunc(last[0].Steps, func(s LogStep) bool { return s.Kind == StepReadAgain && s.Outcome == OutcomeDone })
	last[0].Steps = last[0].Steps[:i+1]
	ctx, gone := context.WithCancelCause(context.Background())
	defer gone(nil)
	c.abandon, c.cancelAt = gone, len(c.applies)+1
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Key = hubKey })
	last = e.rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Last: last, Values: c.sysctlValues(t)}, nil).Machines
	c.abandon, c.cancelAt = nil, 0
	wantApplies(t, c, "worker-a try", "worker-a try")
	lagging(c, last, "worker-a")
	c.clock.Sleep(context.Background(), 3*time.Hour) //nolint:errcheck // the test's clock
	r := takenOver(t, c, last)
	wantOutcome(t, c, r, "worker-a rolledBack windowExpired")
	wantApplies(t, c, "worker-a try", "worker-a try")
}
