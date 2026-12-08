package upgrade

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The randomized harness of the engine (docs/design/README-request-run.md):
// seeded scenarios of a Talos upgrade request on the fakes, each with
// faults of the machines, a session whose fence ends after a random write,
// a takeover by the next session from a report the hub may hold, the step
// mode and a call-off at a random boundary. After each scenario it checks
// the invariants of the model of the request's run, on the code:
//
//	R1 nothing is written to a machine or a node after the fence;
//	R2 a machine reboots at most once;
//	R3 within a session, a machine's reported state never goes back;
//	R5 at the request's end, a node the run cordoned is uncordoned, or the
//	   run says it stays cordoned;
//	R6 a request ends done only with every machine done or at the version;
//	R7 at a pause nothing is in flight and no node is cordoned by the run.
//
// R4 (the gates right before a reboot) and R8 (the fence's timer) are held
// by their own tests (TestACallOffRightBeforeTheRebootIsHeard,
// review_test.go, internal/agent/run's timer tests): the fakes give no
// moment between the gates and the call, and the timer is not the engine's.
//
// MINOSD_HARNESS_SEEDS sets how many seeds run (default 2000);
// MINOSD_HARNESS_SEED runs one, for a failure's replay.
func TestTheEngineUnderRandomFaults(t *testing.T) {
	first, n := uint64(1), uint64(2000)
	if v, err := strconv.ParseUint(os.Getenv("MINOSD_HARNESS_SEEDS"), 10, 64); err == nil && v > 0 {
		n = v
	}
	if v, err := strconv.ParseUint(os.Getenv("MINOSD_HARNESS_SEED"), 10, 64); err == nil {
		first, n = v, 1
	}
	failed := 0
	for seed := first; seed < first+n; seed++ {
		if msgs := harnessRun(t, seed); len(msgs) > 0 {
			failed++
			if failed <= 10 {
				t.Errorf("seed %d:\n  %s", seed, strings.Join(msgs, "\n  "))
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d seeds broke an invariant (replay one with MINOSD_HARNESS_SEED)", failed, n)
	}
}

// harnessRun runs the scenario of one seed and returns what it broke, with
// the scenario first.
func harnessRun(t *testing.T, seed uint64) []string {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 0x6d696e6f7364))
	p := func(x float64) bool { return rng.Float64() < x }
	cps := []int{1, 3}[rng.IntN(2)]
	c := newCluster(cps, 1+rng.IntN(3))
	var scen []string
	before := map[string]bool{}
	for _, m := range c.machines {
		var f []string
		switch {
		case p(0.12):
			m.rebootFails = 1 + rng.IntN(2)
			f = append(f, fmt.Sprintf("rebootFails=%d", m.rebootFails))
		case p(0.10):
			m.rebootLost = true
			f = append(f, "rebootLost")
		case p(0.05):
			m.ignoresBoot = true
			f = append(f, "ignoresBoot")
		case p(0.05):
			m.rollsBack = true
			f = append(f, "rollsBack")
		}
		switch {
		case p(0.04):
			m.drainFails = true
			f = append(f, "drainFails")
		case p(0.04):
			m.cordonFails = true
			f = append(f, "cordonFails")
		case p(0.08):
			m.cordonedYet = true
			c.cordoned[m.addr] = true
			before[m.addr] = true
			f = append(f, "cordonedYet")
		}
		if m.cp && p(0.05) {
			m.etcdSick = true
			f = append(f, "etcdSick")
		}
		if len(f) > 0 {
			scen = append(scen, m.addr+":"+strings.Join(f, ","))
		}
	}
	own := c.machines[rng.IntN(len(c.machines))].addr
	r := req()
	if p(0.3) {
		r.Pauses = PausesEachStep
	} else if p(0.3) {
		r.PauseAfterFirstWorker = true
	}
	cutAt := 0
	if p(0.7) {
		cutAt = 1 + rng.IntN(14)
	}
	same := p(0.5)
	offAt := -1
	if p(0.25) {
		offAt = rng.IntN(6)
	}
	scen = append(scen, fmt.Sprintf("cps=%d machines=%d own=%s pauses=%d afterFirstWorker=%v cutAtWrite=%d sameProcess=%v callOffAtBoundary=%d",
		cps, len(c.machines), own, r.Pauses, r.PauseAfterFirstWorker, cutAt, same, offAt))
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }

	// The hub as the engine sees it: it takes every report; a report is
	// "taken" when Taken or Proceed returns (all before it were then
	// delivered); a pause is checked when Resume is asked.
	type hub struct {
		mu      sync.Mutex
		reports []Report
		taken   int
	}
	// Each session logs on its own: what an earlier pod said is not what
	// the request's end says (that pod may be gone).
	var logs bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, nil))
	boundaries := 0
	session := func(e *Engine, ctx context.Context, rq Request, h *hub, fence context.Context) Report {
		ctl := Control{
			Report: func(rp Report) { h.mu.Lock(); h.reports = append(h.reports, rp); h.mu.Unlock() },
			Taken: func(ctx context.Context) error {
				h.mu.Lock()
				h.taken = len(h.reports)
				h.mu.Unlock()
				return ctx.Err()
			},
			Proceed: func(ctx context.Context) error {
				h.mu.Lock()
				h.taken = len(h.reports)
				h.mu.Unlock()
				boundaries++
				if boundaries-1 == offAt {
					return errors.New("called off")
				}
				return ctx.Err()
			},
			Resume: func(ctx context.Context) error {
				h.mu.Lock()
				var last Report
				if len(h.reports) > 0 {
					last = h.reports[len(h.reports)-1]
				}
				h.mu.Unlock()
				c.mu.Lock()
				for _, s := range last.Machines {
					if !s.State.final() && s.State != Pending {
						bad("R7 paused with %s %s", s.Machine, s.State)
					}
				}
				for a, on := range c.cordoned {
					if on && !before[a] && !saysCordoned(logText(&logs, &logMu), a) {
						bad("R7 paused with the node of %s cordoned by the run", a)
					}
				}
				c.mu.Unlock()
				return ctx.Err()
			},
		}
		if fence != nil {
			ctl.Fence = fence
		}
		return e.Run(ctx, rq, ctl)
	}
	withLog := func(cfg *Config) { cfg.Log = logger }

	// The first session, its fence cut after write cutAt.
	h1 := &hub{}
	fence, cut := context.WithCancel(context.Background())
	defer cut()
	cutWrites, atCut := -1, 0
	if cutAt > 0 {
		c.onWrite = func(n int) {
			if n == cutAt && cutWrites < 0 {
				cutWrites = n
				h1.mu.Lock()
				atCut = len(h1.reports)
				h1.mu.Unlock()
				cut()
			}
		}
	}
	e1 := engine(t, c, own, withLog)
	rep := session(e1, fence, r, h1, fence)
	c.mu.Lock()
	c.onWrite = nil
	if cutWrites >= 0 && len(c.writes) > cutWrites {
		bad("R1 written after the fence: %v", c.writes[cutWrites:])
	}
	c.mu.Unlock()
	checkForward(h1.reports, bad)

	// The fence ended the session: what it reported after the fence never
	// reached the hub, which holds the last report taken, or one sent after
	// it and before the fence. Unless that one ended the request, the next
	// session takes it over.
	var held Report
	h1.mu.Lock()
	if cutWrites >= 0 && atCut > 0 {
		lo := min(max(h1.taken-1, 0), atCut-1)
		held = h1.reports[lo+rng.IntN(atCut-lo)]
	}
	h1.mu.Unlock()
	if cutWrites >= 0 && held.End == "" && !allDone(held) {
		last := held.Machines
		scen = append(scen, fmt.Sprintf("takeover from %v after writes %v", states(held), c.writes))
		r2 := r
		r2.Last = last
		e2 := e1
		if !same {
			e2 = engine(t, c, own, withLog)
		}
		h2 := &hub{}
		logMu.Lock()
		logs.Reset()
		logMu.Unlock()
		rep = session(e2, context.Background(), r2, h2, nil)
		checkForward(h2.reports, bad)
	} else if cutWrites >= 0 {
		// The hub took the run's end before the fence.
		rep = held
	}

	// The request's end.
	for _, m := range c.machines {
		if reboots := m.boot - 1; reboots > 1 {
			bad("R2 %s rebooted %d times", m.addr, reboots)
		}
	}
	if rep.End == "" {
		for _, s := range rep.Machines {
			if s.State != Done && s.State != AlreadyAt {
				bad("R6 the run ended done with %s %s", s.Machine, s.State)
			}
		}
	}
	text := logText(&logs, &logMu)
	c.mu.Lock()
	for a, on := range c.cordoned {
		if on && !before[a] && !saysCordoned(text, a) {
			bad("R5 the node of %s stays cordoned and nothing says so (end %q, %v)", a, rep.End, states(rep))
		}
	}
	c.mu.Unlock()
	return errsWith(scen, errs)
}

func errsWith(scen, errs []string) []string {
	if len(errs) == 0 {
		return nil
	}
	return append(scen, errs...)
}

// allDone says whether every machine of a report is done or at the version.
func allDone(rep Report) bool {
	for _, s := range rep.Machines {
		if s.State != Done && s.State != AlreadyAt {
			return false
		}
	}
	return len(rep.Machines) > 0
}

// stateRank orders a Talos upgrade's states as a machine goes through them;
// every final state ranks last.
func stateRank(s State) int {
	switch s {
	case Pending:
		return 0
	case Installing:
		return 1
	case Installed:
		return 2
	case Cordoned:
		return 3
	case Draining:
		return 4
	case Rebooting:
		return 5
	case Checking:
		return 6
	}
	return 7
}

// checkForward holds R3 over one session's reports: a machine's state never
// goes back, and a final state never changes. One exception, by design: a
// machine a takeover finds installed, cordoned or draining and not
// rebooted is installed again, once, from its first move in the session.
func checkForward(reps []Report, bad func(string, ...any)) {
	seen := map[string]State{}
	moved := map[string]bool{}
	for i, rp := range reps {
		for _, s := range rp.Machines {
			was, ok := seen[s.Machine]
			switch {
			case !ok:
			case was.final() && s.State != was:
				bad("R3 report %d: %s went from %s to %s", i, s.Machine, was, s.State)
			case stateRank(s.State) < stateRank(was) && !(s.State == Installing && !moved[s.Machine] && stateRank(was) <= stateRank(Draining)):
				bad("R3 report %d: %s went back from %s to %s", i, s.Machine, was, s.State)
			}
			if ok && s.State != was {
				moved[s.Machine] = true
			}
			seen[s.Machine] = s.State
		}
	}
}

// saysCordoned says whether the agent's log says the node of the machine at
// addr stays cordoned.
func saysCordoned(text, addr string) bool {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "machine="+addr) && strings.Contains(line, "cordoned") &&
			(strings.Contains(line, "stays cordoned") || strings.Contains(line, "may stay cordoned")) {
			return true
		}
	}
	return false
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func logText(b *bytes.Buffer, mu *sync.Mutex) string {
	mu.Lock()
	defer mu.Unlock()
	return b.String()
}
