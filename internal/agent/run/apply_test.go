package run

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) Poll(_ context.Context, epoch uint64, stream string, upgrades, takeover bool) (linkclient.ApplyOffer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("poll epoch=%d stream=%s", epoch, stream)
	if upgrades {
		s.upgradePolls++
	}
	if takeover {
		s.takeoverPolls++
	}
	if s.pollErr != nil {
		return linkclient.ApplyOffer{}, false, s.pollErr
	}
	if len(s.offers) == 0 {
		return linkclient.ApplyOffer{}, false, nil
	}
	o := s.offers[0]
	s.offers = s.offers[1:]
	if !takeover && o.Takeover {
		// As the link's client reads it for an agent that did not ask.
		return linkclient.ApplyOffer{}, false, linkclient.ErrBadAnswer
	}
	if !upgrades && (o.Upgrade != nil || o.Resume != nil) {
		// As the link's client reads it for an agent that runs none.
		return linkclient.ApplyOffer{}, false, linkclient.ErrBadAnswer
	}
	return o, true, nil
}

func (s *scripted) ReportApply(_ context.Context, epoch uint64, stream string, p linkclient.ApplyProgress) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("applied epoch=%d request=%s ended=%v machines=%d refused=%s", epoch, p.Request, p.Ended, len(p.Machines), p.Refused)
	if s.reportErr != nil {
		return false, s.reportErr
	}
	s.applied = append(s.applied, p)
	return s.stopNow || (s.stopAfter > 0 && len(s.applied) >= s.stopAfter), nil
}

func (s *scripted) ApplyWait(ctx context.Context, epoch uint64, stream string, mark uint64) (bool, uint64, error) {
	s.mu.Lock()
	s.note("wait epoch=%d stream=%s mark=%d", epoch, stream, mark)
	err, words := s.waitErr, s.words
	s.mu.Unlock()
	if err != nil {
		return false, 0, err
	}
	if mark == 0 {
		return false, 1, nil
	}
	select {
	case <-words:
		return true, mark + 1, nil
	case <-ctx.Done():
		return false, 0, ctx.Err()
	}
}

func (s *scripted) reports() []linkclient.ApplyProgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]linkclient.ApplyProgress(nil), s.applied...)
}

// engine is a fake of the manage mode's engine: it tells two machine
// steps, then waits until it is released or its context ends.
type engine struct {
	mu   sync.Mutex
	runs []string
	// chosen are the machines each run was limited to.
	chosen [][]string
	// workers counts the workers begun; pause is waited before the
	// worker is asked for; watch is how long the engine goes on after its
	// context ended (the watch of a machine under its try).
	workers int
	pause   time.Duration
	watch   time.Duration
	// before, when set, runs after the first machine ended and before the
	// worker is asked for.
	before  func()
	release chan struct{}
	ended   chan error
}

func newEngine() *engine {
	return &engine{release: make(chan struct{}), ended: make(chan error, 4)}
}

func (e *engine) Apply(ctx context.Context, in linkclient.Intent, chosen []string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	e.mu.Lock()
	e.runs = append(e.runs, in.Patches)
	e.chosen = append(e.chosen, chosen)
	e.mu.Unlock()
	cp := linkclient.MachineStep{Machine: "10.5.0.2", ControlPlane: true, State: "applying", Started: time.Now()}
	progress([]linkclient.MachineStep{cp})
	cp.State = "confirmed"
	progress([]linkclient.MachineStep{cp})
	// The worker begins only when the run may go on.
	if e.before != nil {
		e.before()
	}
	time.Sleep(e.pause)
	if err := proceed(ctx); err != nil {
		w := linkclient.MachineStep{Machine: "10.5.0.3", State: "skipped", Reason: "canceled"}
		e.ended <- err
		return []linkclient.MachineStep{cp, w}, ""
	}
	e.mu.Lock()
	e.workers++
	e.mu.Unlock()
	w := linkclient.MachineStep{Machine: "10.5.0.3", State: "applying", Started: time.Now()}
	progress([]linkclient.MachineStep{cp, w})
	select {
	case <-e.release:
		w.State = "confirmed"
		e.ended <- nil
	case <-ctx.Done():
		time.Sleep(e.watch)
		w.State, w.Reason = "rolledBack", "canceled"
		// The cause, as the engine reads it (a run left to a takeover).
		e.ended <- context.Cause(ctx)
	}
	return []linkclient.MachineStep{cp, w}, ""
}

func (e *engine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.runs)
}

const offerDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000004"

func managing(f *fixture, e *engine) {
	f.agent.cfg.Apply = e
	f.agent.cfg.ApplyPoll, f.agent.cfg.ApplyBeat = 5*time.Millisecond, 5*time.Millisecond
}

// An agent without the engine (the observe build, or the observe mode)
// says observe in every Hello and never asks for a request, also of a hub
// that takes them.
func TestAnAgentThatObservesNeverAsksForARequest(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
	f.end()
	if n := link.count("poll ") + link.count("applied "); n != 0 {
		t.Errorf("an agent that observes made %d apply calls", n)
	}
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && field(c, "manage") != "false" {
			t.Errorf("an agent that observes said: %s", c)
		}
	}
}

// An agent in the manage mode says so, asks only a hub that takes
// requests, runs an offer whose intent is the one it reads, reports its
// machines as they change and its end, and asks again afterwards.
func TestAManagingAgentRunsAnOfferAndReportsIt(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 && !p.Ended {
				return true
			}
		}
		return false
	})
	if !f.agent.Changing() {
		t.Error("an agent that applies does not say that it changes machines")
	}
	close(e.release)
	f.eventually("the end is reported", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.eventually("the agent says that it changes nothing", func() bool { return !f.agent.Changing() })
	f.eventually("another poll after the end", func() bool {
		log := strings.Join(link.log(), "\n")
		end := strings.LastIndex(log, "ended=true")
		return end > 0 && strings.Contains(log[end:], "poll ")
	})
	f.end()
	if e.count() != 1 || e.runs[0] != "machine: {}" {
		t.Errorf("the engine ran %d times: %q", e.count(), e.runs)
	}
	last := link.reports()[len(link.reports())-1]
	if last.Request != "ar-1" || len(last.Machines) != 2 || last.Machines[1].State != "confirmed" || last.Refused != "" {
		t.Errorf("the end: %+v", last)
	}
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && field(c, "manage") != "true" {
			t.Errorf("a managing agent said: %s", c)
		}
	}
}

// An offer of another intent than the one the agent reads is refused at
// once: the engine is not run.
func TestAnOfferOfAnotherIntentIsRefused(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 5, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	f.eventually("the refusal", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
	if e.count() != 0 {
		t.Error("the engine ran an offer of another intent")
	}
	if r := link.reports()[0]; !r.Ended || r.Refused != refusedIntentChanged || len(r.Machines) != 0 {
		t.Errorf("the refusal: %+v", r)
	}
}

// "stop" in an answer ends the engine's context, and the run's end is
// reported as it ended.
func TestStopEndsTheRun(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}, stopAfter: 2}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the run was not stopped; calls:\n%s", strings.Join(link.log(), "\n"))
	}
	f.eventually("the end is reported", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
	last := link.reports()[len(link.reports())-1]
	if last.Machines[1].Reason != "canceled" {
		t.Errorf("the end of a stopped run: %+v", last)
	}
}

// A term that ends (the Lease was lost, or the process ends) ends the run
// with it, and its end is reported once.
func TestTheEndOfATermEndsTheRun(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	f.end()
	if err := <-e.ended; err == nil {
		t.Error("the run outlived its term")
	}
	r := link.reports()
	if last := r[len(r)-1]; !last.Ended || last.Machines[1].Reason != "canceled" {
		t.Errorf("the last word of the term: %+v", last)
	}
	if f.agent.run != nil {
		t.Error("the run is still held after its term")
	}
}

// A hub without the calls is asked once per session; one that does not
// say it takes requests is never asked.
func TestAHubWithoutApplyRequestsIsNotAsked(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, pollErr: linkclient.ErrUnimplemented}
	f := newFixture(t, link)
	managing(f, newEngine())
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
	f.end()
	if got := link.count("poll "); got != 1 {
		t.Errorf("a hub without the calls was asked %d times in one session, want 1", got)
	}

	quiet := &scripted{has: true}
	g := newFixture(t, quiet)
	managing(g, newEngine())
	g.start()
	g.eventually("several snapshots", func() bool { return quiet.count("send ") >= 4 })
	g.end()
	if quiet.count("poll ") != 0 {
		t.Error("a hub that does not take requests was asked")
	}
}

// An end that the term could not report is reported in the next term's
// session.
func TestAnEndNotReportedIsReportedInTheNextTerm(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	// The hub does not answer from here on: the last word of the term is
	// lost.
	link.set(func(s *scripted) { s.reportErr = linkclient.ErrUnavailable })
	f.end()
	link.set(func(s *scripted) { s.reportErr = nil })
	for _, r := range link.reports() {
		if r.Ended {
			t.Fatalf("an end was reported without a session: %+v", r)
		}
	}
	if f.agent.run == nil {
		t.Fatal("the end not reported was dropped")
	}
	f.start()
	f.eventually("the end in the next term", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
	if e.count() != 1 {
		t.Errorf("the engine ran %d times", e.count())
	}
}

// A final answer of the hub (the cluster deleted at the hub, the binding
// revoked) calls the run off at once: nobody will follow it.
func TestAFinalAnswerCallsTheRunOff(t *testing.T) {
	for name, final := range map[string]error{"unknown": linkclient.ErrUnknown, "revoked": linkclient.ErrRevoked} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
				offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
			f := newFixture(t, link)
			e := newEngine()
			managing(f, e)
			f.start()
			f.eventually("the run reports two machines", func() bool {
				for _, p := range link.reports() {
					if len(p.Machines) == 2 && !p.Ended {
						return true
					}
				}
				return false
			})
			link.set(func(s *scripted) { s.reportErr = final })
			select {
			case err := <-e.ended:
				if err == nil {
					t.Error("the run ended without its context")
				}
			case <-time.After(5 * time.Second):
				t.Errorf("five seconds after the hub's final answer the engine still runs; calls:\n%s", strings.Join(link.log(), "\n"))
			}
			f.end()
		})
	}
}

// Without a report the hub takes (the session lost, Fenced, the hub away)
// no new machine begins, and after the silence the run is called off.
func TestASilentRunBeginsNoMachineAndIsCalledOff(t *testing.T) {
	for name, cut := range map[string]error{"fenced": linkclient.ErrFenced, "unavailable": linkclient.ErrUnavailable} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
				offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}, reportErr: cut}
			f := newFixture(t, link)
			e := newEngine()
			e.pause = 50 * time.Millisecond
			managing(f, e)
			f.agent.cfg.ApplySilence = 500 * time.Millisecond
			f.start()
			select {
			case err := <-e.ended:
				if err == nil {
					t.Error("the run ended without its context")
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the silent run was not called off; calls:\n%s", strings.Join(link.log(), "\n"))
			}
			f.end()
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.workers != 0 {
				t.Errorf("a machine was begun while the hub took no report: %d", e.workers)
			}
		})
	}
}

// A refused report calls the run off; a refused end is dropped after a
// few tries, and the agent asks for requests again.
func TestARefusedReportCallsTheRunOffAndARefusedEndIsDropped(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}, reportErr: linkclient.ErrReportRefused}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	select {
	case <-e.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("a refused report did not call the run off")
	}
	f.eventually("another poll after the dropped end", func() bool { return link.count("poll ") >= 2 })
	f.end()
}

// The end of a term does not wait for the engine's watch of a machine
// under its try past ApplyLastWord: the goodbye and the release of the
// Lease come first, and the next term reports the run's end.
func TestTheEndOfATermDoesNotWaitForTheWatch(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	e.watch = 2 * time.Second
	managing(f, e)
	f.agent.cfg.ApplyLastWord = 100 * time.Millisecond
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	began := time.Now()
	f.end()
	if took := time.Since(began); took > time.Second {
		t.Errorf("the term's end waited %s for the engine's watch", took)
	}
	if f.agent.run == nil {
		t.Fatal("the run still watched was dropped")
	}
	f.start()
	f.eventually("the end in the next term", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
}

// The next machine begins only after the hub took a report made after the
// machine before it ended: the hub took reports while the first machine
// ran, then stopped taking them (Fenced) before it ended, and no worker
// begins (a beat of 400 ms, a pause of 300 ms).
func TestNoMachineBeginsWithoutATakenReportOfTheOneBefore(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	e.pause = 300 * time.Millisecond
	e.before = func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			if len(link.reports()) > 0 {
				break
			}
		}
		link.set(func(s *scripted) { s.reportErr = linkclient.ErrFenced })
	}
	managing(f, e)
	f.agent.cfg.ApplyBeat = 400 * time.Millisecond
	f.agent.cfg.ApplySilence = 3 * time.Second
	f.start()
	select {
	case <-e.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the run was not called off")
	}
	f.end()
	if len(link.reports()) == 0 {
		t.Fatal("no report was taken before the cut: the test does not test what it says")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.workers != 0 {
		t.Errorf("a machine began with no report of the one before taken: %d", e.workers)
	}
}

// A run whose agent has lost its session and gets no new one is called off
// by the silence all the same: the steps without a session judge it too.
func TestARunWithoutASessionIsCalledOffBySilence(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.agent.cfg.ApplySilence = 500 * time.Millisecond
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	link.set(func(s *scripted) {
		s.reportErr = linkclient.ErrFenced
		for range 10000 {
			s.hellos = append(s.hellos, helloAnswer{err: linkclient.ErrUnavailable})
		}
	})
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("a run without a session was not called off")
	}
	f.end()
}

// quietEnd is an engine whose first machine's end is not told (its Event
// was not written): it asks proceed while the hub takes no report.
type quietEnd struct {
	link   *scripted
	result chan error
}

func (q *quietEnd) Apply(ctx context.Context, _ linkclient.Intent, _ []string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	cp := linkclient.MachineStep{Machine: "10.5.0.2", ControlPlane: true, State: "applying", Started: time.Now()}
	progress([]linkclient.MachineStep{cp})
	for {
		ok := false
		for _, p := range q.link.reports() {
			ok = ok || len(p.Machines) == 1
		}
		if ok {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// The hub goes away while the machine is under its try.
	q.link.set(func(s *scripted) { s.reportErr = linkclient.ErrUnavailable })
	time.Sleep(300 * time.Millisecond)
	// The machine ends; nothing of the end is told.
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	q.result <- proceed(pctx)
	cp.State = "confirmed"
	return []linkclient.MachineStep{cp}, ""
}

func TestProceedWaitsAfterAnUntoldEnd(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	q := &quietEnd{link: link, result: make(chan error, 1)}
	f.agent.cfg.Apply = q
	f.agent.cfg.ApplyPoll, f.agent.cfg.ApplyBeat = 5*time.Millisecond, 5*time.Millisecond
	f.agent.cfg.ApplySilence = time.Minute
	f.start()
	err := <-q.result
	f.end()
	if err == nil {
		t.Fatal("the next machine may begin although the hub took no report after the machine before ended")
	}
}

// A stopped agent (its join token refused after it lost its identity)
// calls its run off: it reports to nobody.
func TestAStoppedAgentCallsItsRunOff(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.agent.cfg.ApplySilence = time.Minute
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	link.set(func(s *scripted) {
		s.reportErr, s.has = linkclient.ErrNoIdentity, false
		s.enrolErrs = append(s.enrolErrs, linkclient.ErrJoinRefused)
	})
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("a stopped agent's run was not called off; state %+v", f.agent.Status())
	}
	f.end()
}

// An agent that cannot read its identity again judges the run's silence
// there too.
func TestARunWithoutAnIdentityIsCalledOffBySilence(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.agent.cfg.ApplySilence = 500 * time.Millisecond
	f.start()
	f.eventually("the run reports two machines", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 {
				return true
			}
		}
		return false
	})
	link.set(func(s *scripted) {
		s.reportErr, s.loadErr = linkclient.ErrNoIdentity, errors.New("the Secret cannot be read")
	})
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("a run without an identity was not called off; state %+v", f.agent.Status())
	}
	f.end()
}

// A stop that comes with the report a waiting machine needs calls the run
// off before that report counts: the next machine does not begin.
func TestStopEndsTheRunBeforeTheNextMachine(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	e.before = func() {
		// The next report taken answers stop.
		link.set(func(s *scripted) { s.stopAfter = len(s.applied) + 1 })
	}
	managing(f, e)
	f.start()
	select {
	case <-e.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the run was not stopped")
	}
	f.end()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.workers != 0 {
		t.Errorf("the next machine began with the report that said stop: %d", e.workers)
	}
}

// stopsAfterTheLook is a run's context: the hub's stop, and the report it
// came with, arrive right after the first look at it.
type stopsAfterTheLook struct {
	context.Context
	once   sync.Once
	arrive func()
}

func (c *stopsAfterTheLook) Err() error {
	err := c.Context.Err()
	c.once.Do(c.arrive)
	return err
}

// The stop comes between the two looks of a waiting machine, at the call-off
// and at the report: the machine does not begin, whenever the stop comes.
func TestAStopBetweenTheLooksEndsTheRun(t *testing.T) {
	inner, cancel := context.WithCancelCause(context.Background())
	run := &applyRun{request: "ar-1", cancel: cancel, ctx: inner}
	ctx := &stopsAfterTheLook{Context: inner, arrive: func() {
		// As reportRun has it: the call-off first, the taken report then.
		_, _, seq := run.report()
		run.stop()
		run.taken(seq)
	}}
	a := &Agent{cfg: Config{ApplyBeat: time.Millisecond}}
	if err := a.proceed(run)(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a waiting machine was let begin by the report that said stop: %v", err)
	}
	if !run.tookSince(1) {
		t.Fatal("the report did not count as taken: this test proves nothing")
	}
}
