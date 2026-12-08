package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A machine's node is cordoned only once the hub took the report that says
// cordoning: a session whose fence ends between the two leaves a report from
// which the next one knows the cordon may be the run's (seen by the model of
// the request's run, docs/design/request_run.tla).
func TestTheCordonWaitsForItsReportToBeTaken(t *testing.T) {
	c := newCluster(1, 1)
	var mu sync.Mutex
	var last Report
	var atTaken []string
	ctl := Control{
		Report: func(rp Report) { mu.Lock(); last = rp; mu.Unlock() },
		Taken: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			for _, s := range last.Machines {
				if s.State == Cordoned && s.Reason == ReasonCordoning {
					atTaken = append(atTaken, fmt.Sprintf("%s cordons:%d", s.Machine, len(c.written("cordon"))))
				}
			}
			return nil
		},
	}
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), ctl)
	if rep.End != "" {
		t.Fatalf("end %q: %v", rep.End, states(rep))
	}
	eq(t, "cordons written when the cordoning report was waited for", atTaken, []string{"10.0.0.10 cordons:0", "10.0.1.10 cordons:1"})
}

// A report of cordoning that is not taken: the node is not cordoned, and
// the machine ends canceled.
func TestNoCordonWithoutItsReportTaken(t *testing.T) {
	c := newCluster(1, 1)
	ctl := Control{Taken: func(context.Context) error { return errors.New("the hub took nothing") }}
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), ctl)
	if got := c.written("cordon"); len(got) != 0 {
		t.Fatalf("cordoned: %v", got)
	}
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/canceled" {
		t.Errorf("the control plane: %s", got)
	}
}

// A takeover of a machine the session before said cordoning (its cordon's
// answer not heard), called off before this run's own cordon: the node is
// not uncordoned, and the run's end says it stays cordoned.
func TestACordoningTakenOverAndCalledOffIsSaidKept(t *testing.T) {
	c := newCluster(1, 1)
	c.cordoned["10.0.0.10"] = true
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Cordoned, Reason: ReasonCordoning, FromVersion: from},
		{Machine: "10.0.1.10", State: Pending},
	}
	var log bytes.Buffer
	e := engine(t, c, "10.0.1.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) })
	e.Run(context.Background(), r, Control{Proceed: func(context.Context) error { return errors.New("called off") }})
	if got := c.written("uncordon"); len(got) != 0 {
		t.Errorf("uncordoned: %v", got)
	}
	if !c.cordoned["10.0.0.10"] {
		t.Error("the node is no longer cordoned")
	}
	if s := log.String(); !strings.Contains(s, "stays cordoned") || !strings.Contains(s, "10.0.0.10") {
		t.Errorf("the log does not say the cordon stays:\n%s", s)
	}
}

// A machine asked to reboot that did not end done keeps its node cordoned,
// and the run's end says so with the command, in a Talos upgrade as in a
// Kubernetes one (found by TestTheEngineUnderRandomFaults).
func TestARebootAskedAndNotDoneSaysTheCordon(t *testing.T) {
	for name, set := range map[string]func(*fm){
		"did not reboot": func(m *fm) { m.ignoresBoot = true },
		"rolled back":    func(m *fm) { m.rollsBack = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(1, 1)
			set(c.m("10.0.0.10"))
			var log bytes.Buffer
			e := engine(t, c, "10.0.1.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) })
			rep := e.Run(context.Background(), req(), Control{})
			if rep.End == "" || !c.cordoned["10.0.0.10"] {
				t.Fatalf("end %q, cordoned %v: %v", rep.End, c.cordoned, states(rep))
			}
			if s := log.String(); !strings.Contains(s, "asked to reboot and the machine did not end done; its node stays cordoned") || !strings.Contains(s, "kubectl uncordon cp-1") {
				t.Errorf("the log does not say the cordon:\n%s", s)
			}
		})
	}
}

// A takeover from a cordon the session before did not hear: this run finds
// the node cordoned, keeps it (not its own), asks the reboot, and the
// machine rolls back: the cordon is said at the run's end (found by
// TestTheEngineUnderRandomFaults, seed 247).
func TestAKeptCordonOfAMachineAskedToRebootIsSaid(t *testing.T) {
	c := newCluster(1, 1)
	c.cordoned["10.0.0.10"] = true
	c.m("10.0.0.10").rollsBack = true
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Cordoned, Reason: ReasonCordoning, FromVersion: from},
		{Machine: "10.0.1.10", State: Pending},
	}
	var log bytes.Buffer
	e := engine(t, c, "10.0.1.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) })
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.0.10"]; !strings.HasPrefix(got, "rolledBackByTalos") {
		t.Fatalf("the control plane: %s", got)
	}
	if len(c.written("uncordon")) != 0 {
		t.Errorf("uncordoned: %v", c.written("uncordon"))
	}
	if s := log.String(); !strings.Contains(s, "the machine's node stays cordoned") || !strings.Contains(s, "machine=10.0.0.10") {
		t.Errorf("the log does not say the kept cordon:\n%s", s)
	}
}

// A takeover from a cordoning whose cordon never reached the node: this
// run cordons it as its own, is called off, and gives it back; its log
// says the node was uncordoned and never that it stays cordoned.
func TestACordoningTakenOverThenCordonedByThisRunIsNotSaidKept(t *testing.T) {
	c := newCluster(1, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.onWrite = func(int) {
		if w := c.writes[len(c.writes)-1]; strings.HasPrefix(w, "cordon ") {
			cancel()
		}
	}
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Cordoned, Reason: ReasonCordoning, FromVersion: from},
		{Machine: "10.0.1.10", State: Pending},
	}
	var log bytes.Buffer
	e := engine(t, c, "10.0.1.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) })
	e.Run(ctx, r, Control{})
	if len(c.written("cordon")) != 1 || c.cordoned["10.0.0.10"] {
		t.Fatalf("cordon %v uncordon %v, cordoned %v", c.written("cordon"), c.written("uncordon"), c.cordoned)
	}
	if s := log.String(); strings.Contains(s, "stays cordoned") {
		t.Errorf("the log says a cordon stays on an uncordoned node:\n%s", s)
	}
}

// The call-off, the fence and the deadline are read again after the wait
// before a cordon: a wait that answers after any of them ended writes no
// cordon.
func TestNoCordonAfterItsWaitIfTheRunEnded(t *testing.T) {
	for _, how := range []string{"called off", "fenced", "past the deadline"} {
		t.Run(how, func(t *testing.T) {
			c := newCluster(1, 1)
			fence, cut := context.WithCancel(context.Background())
			defer cut()
			ctx, cancel := context.WithCancel(fence)
			defer cancel()
			var live atomic.Bool
			live.Store(true)
			ctl := Control{Fence: fence, Live: live.Load, Taken: func(context.Context) error {
				switch how {
				case "called off":
					cancel()
				case "fenced":
					cut()
				default:
					live.Store(false)
				}
				return nil
			}}
			engine(t, c, "10.0.1.10").Run(ctx, req(), ctl)
			if got := c.written("cordon"); len(got) != 0 {
				t.Errorf("cordoned after the run ended: %v", got)
			}
		})
	}
}
