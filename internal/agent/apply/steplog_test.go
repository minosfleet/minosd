package apply

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// logOf is a machine's log as "step outcome [reason] [gate@host] [Ns]"
// lines.
func logOf(c *cluster, m MachineResult) []string {
	var out []string
	for _, s := range m.Steps {
		l := string(s.Kind) + " " + string(s.Outcome)
		if s.Reason != "" {
			l += " " + string(s.Reason)
		}
		if s.Gate != "" {
			at := "-"
			if n, ok := c.nodes[s.GateMachine]; ok {
				at = n.hostname
			}
			l += " " + string(s.Gate) + "@" + at
		}
		if s.Seconds > 0 {
			l += fmt.Sprintf(" %ds", s.Seconds)
		}
		out = append(out, l)
	}
	return out
}

func machineOf(t *testing.T, c *cluster, r Report, host string) MachineResult {
	t.Helper()
	for _, m := range r.Machines {
		if c.nodes[m.Machine].hostname == host {
			return m
		}
	}
	t.Fatalf("no machine %s in the report", host)
	return MachineResult{}
}

func wantLog(t *testing.T, c *cluster, r Report, host string, want ...string) {
	t.Helper()
	m := machineOf(t, c, r, host)
	if got := logOf(c, m); !slices.Equal(got, want) {
		t.Errorf("the log of %s is\n  %s\nwant\n  %s", host, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	for i := 1; i < len(m.Steps); i++ {
		if m.Steps[i].At.Before(m.Steps[i-1].At) {
			t.Errorf("step %d of %s is before the step it follows", i, host)
		}
	}
}

// A confirmed machine: every step done, in order, with the try's window,
// the wait, and the intent's paths on the built step only.
func TestTheLogOfAConfirmedMachine(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "cp", "worker")
			r, _ := run(t, c, line)
			wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed")
			for _, h := range []string{"cp-a", "worker-b"} {
				wantLog(t, c, r, h, "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
					"sentTry done 150s", "settled done 80s", "checksAfter done", "kept done")
			}
			want := map[string][]PathName{
				"1.13": {{Document: "v1alpha1", Path: `machine.nodeLabels."minosd.io/apply-test"`}},
				"1.14": {{Document: "KubeNodeConfig", Path: `labels."minosd.io/apply-test"`}},
			}[line]
			for _, s := range machineOf(t, c, r, "worker-b").Steps {
				switch {
				case s.Kind == StepBuilt && !slices.Equal(s.Paths, want):
					t.Errorf("the built step names %v, want the intent's paths %v", s.Paths, want)
				case s.Kind != StepBuilt && len(s.Paths) > 0:
					t.Errorf("the %s step names paths", s.Kind)
				}
			}
		})
	}
}

// A gate that fails after the try: the gate and the machine it read, and
// the rollback seen.
func TestTheLogOfAGateThatFailed(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	c.byHost("worker-b").sickAfterTry = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b rolledBack gatesFailed", "worker-c skipped halted")
	wantLog(t, c, r, "worker-b", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "settled done 80s", "checksAfter failed gatesFailed kubeletNotReady@worker-b", "rolledBack done gatesFailed")
	// A machine the rollout never reached has no log past its plan.
	wantLog(t, c, r, "worker-c", "planned done")
}

// A gate that fails on another machine names that machine.
func TestTheLogNamesTheMachineAGateRead(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp")
	c.byHost("cp-b").etcdDown = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "cp-a refused notHealthyBefore", "cp-b skipped halted")
	wantLog(t, c, r, "cp-a", "planned done", "checksBefore failed notHealthyBefore etcdMemberUnhealthy@cp-b")
}

// A machine refused before the try: the step that refused it, and
// nothing after it; a refusal while the rollout is judged.
func TestTheLogOfARefusal(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	c.byHost("worker-b").sickBefore = true
	r, _ := run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b refused notHealthyBefore")
	wantLog(t, c, r, "worker-b", "planned done", "checksBefore failed notHealthyBefore kubeletNotReady@worker-b")

	c = newCluster(t, "1.13", "worker", "worker")
	// Read 1 plans, read 2 is the base of the change, read 3 the read again.
	c.byHost("worker-b").changeOnRead = 3
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a confirmed", "worker-b refused changedSincePatched")
	wantLog(t, c, r, "worker-b", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain failed changedSincePatched")

	c = newCluster(t, "1.13", "worker", "worker")
	ev := &events{}
	r = c.engine(t, ev, nil).run(context.Background(), "machine:\n  install:\n    wipe: true\n")
	if r.Refused != "" || len(r.Machines) == 0 {
		t.Fatalf("the rollout was refused whole: %q", r.Refused)
	}
	why := r.Machines[0].Reason
	wantLog(t, c, r, "worker-a", "planned failed "+string(why))
	wantLog(t, c, r, "worker-b")

	// A machine that already meets the intent: planned, no change.
	c = newCluster(t, "1.13", "worker")
	n := c.byHost("worker-a")
	n.active = patched(t, n.active, labels["1.13"])
	n.stored = n.active
	r, _ = run(t, c, "1.13")
	wantOutcome(t, c, r, "worker-a refused noChange")
	wantLog(t, c, r, "worker-a", "planned done noChange")
}

// A try whose gates pass too late to be kept within its window: the kept
// step fails for the window, and the rollback is seen.
func TestTheLogOfAnExpiredWindow(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	n := c.byHost("worker-b")
	n.slowReadAt, n.slowBy = 4, DefaultWindow
	r, _ := run(t, c, "1.13")
	m := machineOf(t, c, r, "worker-b")
	if m.State != RolledBack || m.Reason != ReasonWindow {
		t.Fatalf("worker-b ended %s %s, want rolledBack windowExpired", m.State, m.Reason)
	}
	wantLog(t, c, r, "worker-b", "planned done", "checksBefore done", "readConfig done", "built done", "readAgain done",
		"sentTry done 150s", "settled done 80s", "checksAfter done", "kept failed windowExpired", "rolledBack done windowExpired")
}

// A log is bounded: past MaxSteps the newest step replaces the last one
// and the rest are counted; the step the machine ended with is there.
func TestTheLogIsBounded(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	c.byHost("worker-a").lockAnswers = 10
	r, _ := run(t, c, "1.13")
	m := machineOf(t, c, r, "worker-a")
	if m.State != Refused || m.Reason != ReasonLocked {
		t.Fatalf("worker-a ended %s %s, want refused applyLocked", m.State, m.Reason)
	}
	if len(m.Steps) != MaxSteps || m.StepsLeftOut == 0 {
		t.Fatalf("the log has %d steps and %d left out, want %d and some", len(m.Steps), m.StepsLeftOut, MaxSteps)
	}
	if last := m.Steps[len(m.Steps)-1]; last.Kind != StepSentTry || last.Reason != ReasonLocked {
		t.Errorf("the last step is %s %s, want the refusal", last.Kind, last.Reason)
	}
	// Five tries (the first and DefaultLockRetries more), each read, built,
	// read again and sent: more than the bound.
	if total := len(m.Steps) + m.StepsLeftOut; total != 2+4*(DefaultLockRetries+1) {
		t.Errorf("the log counts %d steps in all, want %d", total, 2+4*(DefaultLockRetries+1))
	}

	// Paths: at most MaxStepPaths a step, the rest counted, and at most
	// MaxPathBytes of them in a rollout.
	l := newStepLog(nil)
	many := make([]PathName, MaxStepPaths+5)
	for i := range many {
		many[i] = PathName{Document: "v1alpha1", Path: strings.Repeat("p", 1000) + fmt.Sprint(i)}
	}
	var sum, left int
	for i := 0; i < 20; i++ {
		l.add(fmt.Sprintf("10.0.0.%d", i), LogStep{Kind: StepBuilt, Outcome: OutcomeDone, At: time.Unix(1, 0), Paths: slices.Clone(many)})
		steps, _ := l.of(fmt.Sprintf("10.0.0.%d", i))
		if n := len(steps[0].Paths); n > MaxStepPaths {
			t.Fatalf("a step names %d paths", n)
		}
		for _, p := range steps[0].Paths {
			sum += len(p.Document) + len(p.Path)
		}
		left += steps[0].PathsLeftOut
		if len(steps[0].Paths)+steps[0].PathsLeftOut != len(many) {
			t.Errorf("a step names %d paths and counts %d more, of %d", len(steps[0].Paths), steps[0].PathsLeftOut, len(many))
		}
	}
	if sum > MaxPathBytes || sum < MaxPathBytes-2000 || left == 0 {
		t.Errorf("the paths of the rollout hold %d bytes (%d left out), want at most %d and close to it", sum, left, MaxPathBytes)
	}
}

// The log is told as it grows, and what it tells ends as the report's.
func TestTheLogIsToldAsItGrows(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	e := c.engine(t, &events{}, nil)
	var told [][]LogStep
	e.cfg.Steps = func(machine string, steps []LogStep, _ int) {
		if c.nodes[machine].hostname == "worker-a" {
			told = append(told, steps)
		}
	}
	r := e.run(context.Background(), labels["1.13"])
	m := machineOf(t, c, r, "worker-a")
	if len(told) != len(m.Steps) {
		t.Fatalf("the log was told %d times for %d steps", len(told), len(m.Steps))
	}
	for i, steps := range told {
		if len(steps) != i+1 {
			t.Errorf("telling %d holds %d steps", i, len(steps))
		}
	}
	if got, want := fmt.Sprint(told[len(told)-1]), fmt.Sprint(m.Steps); got != want {
		t.Errorf("the last telling is\n  %s\nthe report's\n  %s", got, want)
	}
}
