package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) ReportUpgrade(_ context.Context, epoch uint64, stream string, p linkclient.UpgradeProgress) (bool, linkclient.UpgradePauses, error) {
	s.mu.Lock()
	answer, pauses := s.upgradeAnswer, s.upgradePauses
	s.note("upgraded epoch=%d request=%s phase=%d machines=%d reason=%s", epoch, p.Request, p.Phase, len(p.Machines), p.Reason)
	s.mu.Unlock()
	stop, err := false, error(nil)
	if answer != nil {
		stop, err = answer(p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.upgraded = append(s.upgraded, p)
		return stop, pauses, nil
	}
	return stop, linkclient.PausesUnsaid, err
}

func (s *scripted) upgradeReports() []linkclient.UpgradeProgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]linkclient.UpgradeProgress(nil), s.upgraded...)
}

const upRequest = "up-000000000000000000000001"

// upgrader is a fake of the manage build's Upgrader: Ready answers ready;
// each run calls body, which drives the control as an engine would.
type upgrader struct {
	mu     sync.Mutex
	ready  error
	readys int
	runs   []linkclient.UpgradeOffer
	body   func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress
}

func (u *upgrader) Ready(context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.readys++
	return u.ready
}

func (u *upgrader) Upgrade(ctx context.Context, offer linkclient.UpgradeOffer, ctl UpgradeControl) linkclient.UpgradeProgress {
	u.mu.Lock()
	u.runs = append(u.runs, offer)
	body := u.body
	u.mu.Unlock()
	if body == nil {
		return linkclient.UpgradeProgress{Request: offer.Request, Phase: linkclient.UpgradeEnded}
	}
	return body(ctx, ctl)
}

func (u *upgrader) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.runs)
}

func upOffer() linkclient.ApplyOffer {
	return linkclient.ApplyOffer{Upgrade: &linkclient.UpgradeOffer{Request: upRequest, ToVersion: "v1.14.7", Drain: true, DrainTimeout: 10 * time.Minute}}
}

func step(state string) linkclient.UpgradeProgress {
	return linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeRunning,
		Machines: []linkclient.UpgradeMachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: state}}}
}

func upgrading(f *fixture, u *upgrader) {
	managing(f, newEngine())
	f.agent.cfg.Upgrade = u
}

// The agent says in its Hello that it runs upgrade requests only when it
// runs the manage build in the manage mode and its Upgrader is ready now;
// otherwise it says nothing of them, logs why once, and asks for none.
func TestTheHelloSaysUpgradeRequestsOnlyWhenReady(t *testing.T) {
	said := func(link *scripted) (yes, no int) {
		for _, c := range link.log() {
			if !strings.HasPrefix(c, "hello ") {
				continue
			}
			if strings.Contains(c, " upgrades=true") {
				yes++
			} else {
				no++
			}
		}
		return yes, no
	}
	t.Run("ready", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true}
		f := newFixture(t, link)
		upgrading(f, &upgrader{})
		f.start()
		f.eventually("an upgrade poll", func() bool { return upgradePolls(link) > 0 })
		f.end()
		if yes, no := said(link); yes == 0 || no != 0 {
			t.Errorf("Hellos with upgrades %d, without %d", yes, no)
		}
	})
	t.Run("not ready", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true, hellos: []helloAnswer{{err: linkclient.ErrBusy}, {err: linkclient.ErrBusy}}}
		f := newFixture(t, link)
		u := &upgrader{ready: errors.New("the agent's account lacks a right")}
		upgrading(f, u)
		f.start()
		f.eventually("three Hellos and polls", func() bool { return link.count("hello ") >= 3 && link.count("poll ") > 0 })
		f.end()
		if yes, _ := said(link); yes != 0 {
			t.Errorf("an agent not ready said it runs upgrade requests %d times", yes)
		}
		if n := upgradePolls(link); n != 0 {
			t.Errorf("an agent not ready asked for upgrade requests %d times", n)
		}
		if n := strings.Count(f.logs.String(), "does not say that it runs upgrade requests"); n != 1 {
			t.Errorf("why was logged %d times:\n%s", n, f.logs)
		}
	})
	t.Run("observe mode", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true}
		f := newFixture(t, link)
		u := &upgrader{}
		f.agent.cfg.Upgrade = u // without the apply engine: the observe mode
		f.start()
		f.eventually("several snapshots", func() bool { return link.count("send ") >= 3 })
		f.end()
		if yes, _ := said(link); yes != 0 || u.readys != 0 {
			t.Errorf("an agent that observes said upgrades %d times, asked ready %d times", yes, u.readys)
		}
	})
	t.Run("after an agent update", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true}
		f := newFixture(t, link)
		upgrading(f, &upgrader{})
		f.agent.updated = true
		f.start()
		// A process that took an update serves no more: its term ends
		// with no offer asked for.
		select {
		case <-f.ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the term of a process that took an update did not end")
		}
		if !f.agent.Retired() {
			t.Error("the process that took an update does not say it retired")
		}
		if n := upgradePolls(link); n != 0 {
			t.Errorf("an agent that took an update asked for upgrades %d times", n)
		}
		if yes, _ := said(link); yes != 0 {
			t.Errorf("an agent that took an update said upgrades %d times", yes)
		}
	})
}

func upgradePolls(link *scripted) int {
	link.mu.Lock()
	defer link.mu.Unlock()
	return link.upgradePolls
}

// An offer starts one run; the same request given again while it runs
// (the answer that took it may have been lost) is the same run, never a
// second one; another offer while it runs is not taken.
func TestAnOfferStartsOneRun(t *testing.T) {
	again := upOffer()
	other := upOffer()
	other.Upgrade = &linkclient.UpgradeOffer{Request: "up-000000000000000000000002", ToVersion: "v1.14.7"}
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true,
		offers: []linkclient.ApplyOffer{upOffer(), again, other, {Request: "ar-000000000000000000000001", IntentVersion: 1, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	release := make(chan struct{})
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("installing"))
		select {
		case <-release:
		case <-ctx.Done():
		}
		return step("done")
	}}
	upgrading(f, u)
	f.start()
	f.eventually("every offer polled", func() bool {
		link.mu.Lock()
		defer link.mu.Unlock()
		return len(link.offers) == 0
	})
	f.eventually("a report", func() bool { return len(link.upgradeReports()) > 0 })
	close(release)
	f.eventually("the end", func() bool {
		r := link.upgradeReports()
		return len(r) > 0 && r[len(r)-1].Phase == linkclient.UpgradeEnded
	})
	f.end()
	if n := u.count(); n != 1 {
		t.Errorf("%d runs", n)
	}
	if n := link.count("applied "); n != 0 {
		t.Errorf("an apply request was run beside the upgrade: %d reports", n)
	}
	for _, p := range link.upgradeReports() {
		if p.Request != upRequest {
			t.Errorf("a report of %s", p.Request)
		}
	}
}

// Every change of the run is reported, and the last report is repeated
// while nothing changes; Proceed and Taken return only once a report made
// after them was taken, the first report included.
func TestProceedWaitsForATakenReport(t *testing.T) {
	var mu sync.Mutex
	hold := true
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	link.upgradeAnswer = func(linkclient.UpgradeProgress) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if hold {
			return false, errors.New("the hub did not answer")
		}
		return false, nil
	}
	f := newFixture(t, link)
	proceeded := make(chan time.Time, 2)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		if err := ctl.Proceed(ctx); err != nil {
			return step("skipped")
		}
		proceeded <- time.Now()
		ctl.Report(step("rebooting"))
		if err := ctl.Taken(ctx); err != nil {
			return step("installedNotRebooted")
		}
		proceeded <- time.Now()
		<-ctx.Done()
		return step("done")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.start()
	f.eventually("reports tried", func() bool { return link.count("upgraded ") >= 3 })
	select {
	case <-proceeded:
		t.Fatal("Proceed returned while no report was taken")
	default:
	}
	mu.Lock()
	hold = false
	mu.Unlock()
	var first time.Time
	select {
	case first = <-proceeded:
	case <-time.After(10 * time.Second):
		t.Fatal("Proceed did not return after a report was taken")
	}
	select {
	case at := <-proceeded:
		// Taken returned after a report that says rebooting was taken.
		var rebooting bool
		for _, p := range link.upgradeReports() {
			rebooting = rebooting || (len(p.Machines) == 1 && p.Machines[0].State == "rebooting")
		}
		if !rebooting || at.Before(first) {
			t.Errorf("Taken returned without the report of rebooting taken: %v", link.upgradeReports())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Taken did not return")
	}
	// Nothing changes now; the last report is repeated.
	n := len(link.upgradeReports())
	f.eventually("the report repeated", func() bool { return len(link.upgradeReports()) >= n+3 })
	f.end()
}

// A report answered "stop" calls the run off before it counts as taken:
// a Proceed waiting for it returns the call-off, never a taken report.
func TestStopEndsTheUpgradeRun(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	link.upgradeAnswer = func(p linkclient.UpgradeProgress) (bool, error) { return p.Phase != linkclient.UpgradeEnded, nil }
	f := newFixture(t, link)
	got := make(chan error, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		err := ctl.Proceed(ctx)
		got <- err
		if err != nil {
			return linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeEnded, Reason: "canceled",
				Machines: []linkclient.UpgradeMachineStep{{Machine: "10.5.0.2", State: "skipped", Reason: "canceled"}}}
		}
		return step("done")
	}}
	upgrading(f, u)
	f.start()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("Proceed passed a stop")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Proceed did not return")
	}
	f.eventually("the end reported", func() bool {
		r := link.upgradeReports()
		return len(r) > 0 && r[len(r)-1].Phase == linkclient.UpgradeEnded && r[len(r)-1].Reason == "canceled"
	})
	f.end()
}

// The resume of the pause comes in the reply of a poll. One that comes
// before the hub took the report of the pause is of an earlier pause (the
// hub gives a resume on each poll until it takes a report that shows the
// run went on): it is dropped, and the copy the hub gives after it took
// the pause ends it.
func TestAResumeBeforeThePauseWasTakenIsDropped(t *testing.T) {
	resume := linkclient.ApplyOffer{Resume: &linkclient.UpgradeResume{Request: upRequest}}
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer(), resume}}
	f := newFixture(t, link)
	resumed := make(chan error, 2)
	paused := func() bool {
		for _, p := range link.upgradeReports() {
			if p.Phase == linkclient.UpgradePaused {
				return true
			}
		}
		return false
	}
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("done"))
		// The pause is reached only after the resume was polled.
		for {
			link.mu.Lock()
			n := len(link.offers)
			link.mu.Unlock()
			if n == 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		ctl.Report(linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Machines: step("done").Machines})
		rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		resumed <- ctl.Resume(rctx)
		cancel()
		for !paused() {
			time.Sleep(time.Millisecond)
		}
		// The hub gives the resume on each poll, as it does until the run
		// reports that it went on.
		done := make(chan error, 1)
		go func() { done <- ctl.Resume(ctx) }()
		for {
			link.mu.Lock()
			if len(link.offers) == 0 {
				link.offers = append(link.offers, resume)
			}
			link.mu.Unlock()
			select {
			case err := <-done:
				resumed <- err
				return step("done")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}}
	upgrading(f, u)
	f.start()
	for i, want := range []bool{false, true} {
		select {
		case err := <-resumed:
			if (err == nil) != want {
				t.Errorf("resume %d: %v, want resumed %v", i+1, err, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("resume %d: no answer", i+1)
		}
	}
	f.end()
	// A resume of another request is not this run's.
	link = &scripted{has: true, applyRequests: true, upgradeRequests: true,
		offers: []linkclient.ApplyOffer{upOffer(), {Resume: &linkclient.UpgradeResume{Request: "up-000000000000000000000009"}}}}
	f = newFixture(t, link)
	u = &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Machines: step("done").Machines})
		rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		resumed <- ctl.Resume(rctx)
		return step("done")
	}}
	upgrading(f, u)
	f.start()
	select {
	case err := <-resumed:
		if err == nil {
			t.Error("a resume of another request resumed the run")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
	f.end()
}

// The Lease's holder is told that a request changes machines from the
// request's start to its end, and not while it waits for the owner's resume.
func TestARunSaysThatItChangesUnlessItIsPaused(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	said := make(chan bool, 3)
	pausing, resumed := make(chan struct{}), make(chan struct{})
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		said <- f.agent.Changing()
		ctl.Report(linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Machines: step("done").Machines})
		go func() {
			time.Sleep(100 * time.Millisecond)
			said <- f.agent.Changing()
			close(pausing)
		}()
		rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		_ = ctl.Resume(rctx)
		<-pausing
		said <- f.agent.Changing()
		close(resumed)
		return step("done")
	}}
	upgrading(f, u)
	if f.agent != nil && f.agent.Changing() {
		t.Error("an agent that runs nothing says that it changes machines")
	}
	f.start()
	select {
	case <-resumed:
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not end")
	}
	for i, want := range []bool{true, false, true} {
		if got := <-said; got != want {
			t.Errorf("%s: changing %v, want %v", []string{"at the start", "paused", "after the pause"}[i], got, want)
		}
	}
	f.eventually("the end of the run is the end of the change", func() bool { return !f.agent.Changing() })
	f.end()
}

// The run is fenced, and changes no machine, when the hub has taken none
// of its reports for UpgradeFence counted from when the last taken one was
// sent; and at once when the term ends (the Lease is lost).
func TestTheFenceEndsWithinItsTime(t *testing.T) {
	const fence = 300 * time.Millisecond
	t.Run("silence", func(t *testing.T) {
		var mu sync.Mutex
		var lastTaken time.Time
		quiet := false
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
		link.upgradeAnswer = func(linkclient.UpgradeProgress) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if quiet {
				return false, errors.New("the hub did not answer")
			}
			lastTaken = time.Now()
			return false, nil
		}
		f := newFixture(t, link)
		fenced := make(chan time.Time, 1)
		u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
			ctl.Report(step("installing"))
			<-ctl.Fence.Done()
			at := time.Now()
			// The run's context is a child of the fence: Go closes the
			// fence's Done before it cancels its children, so the run's
			// context ends just after, not at the same instant. It is
			// waited for before the test goes on and ends the agent.
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Error("the run's context outlived the fence")
			}
			fenced <- at
			return step("failed")
		}}
		upgrading(f, u)
		f.agent.cfg.UpgradeFence = fence
		f.start()
		f.eventually("reports taken", func() bool { return len(link.upgradeReports()) >= 3 })
		mu.Lock()
		quiet = true
		mu.Unlock()
		select {
		case at := <-fenced:
			mu.Lock()
			last := lastTaken
			mu.Unlock()
			// The last taken report was sent before it was taken: the fence
			// is at most UpgradeFence after the take.
			if d := at.Sub(last); d > fence+50*time.Millisecond {
				t.Errorf("fenced %v after the last report taken, want at most %v", d, fence)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the run was never fenced")
		}
		f.end()
	})
	t.Run("the Lease is lost", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
		f := newFixture(t, link)
		fenced := make(chan struct{})
		u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
			ctl.Report(step("installing"))
			<-ctl.Fence.Done()
			close(fenced)
			return step("failed")
		}}
		upgrading(f, u)
		f.agent.cfg.UpgradeFence = time.Hour
		f.start()
		f.eventually("a report taken", func() bool { return len(link.upgradeReports()) >= 1 })
		f.end()
		select {
		case <-fenced:
		case <-time.After(time.Second):
			t.Fatal("the run outlived the term")
		}
		// Its end is not reported: the next session takes the run over.
		for _, p := range link.upgradeReports() {
			if p.Phase == linkclient.UpgradeEnded {
				t.Errorf("the end was reported after the term: %+v", p)
			}
		}
	})
	t.Run("the session is over", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
		var mu sync.Mutex
		fencedOnce := false
		link.upgradeAnswer = func(linkclient.UpgradeProgress) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if !fencedOnce {
				fencedOnce = true
				return false, linkclient.ErrFenced
			}
			return false, nil
		}
		f := newFixture(t, link)
		fenced := make(chan error, 1)
		u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
			ctl.Report(step("installing"))
			<-ctl.Fence.Done()
			fenced <- context.Cause(ctl.Fence)
			return step("failed")
		}}
		upgrading(f, u)
		f.agent.cfg.UpgradeFence = time.Hour
		f.start()
		select {
		case err := <-fenced:
			if !errors.Is(err, errFenceSession) {
				t.Errorf("fenced for %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a run whose session is over was not fenced")
		}
		f.end()
		if n := u.count(); n != 1 {
			t.Errorf("%d runs", n)
		}
	})
}

// The fence comes before the hub's takeover can: the hub gives a run to
// another session only after two minutes without a report, and the fence
// leaves time for the calls it cuts to end.
func TestTheFenceIsBelowTheHubsQuiet(t *testing.T) {
	if margin := apiserver.UpgradeTakeoverQuiet - UpgradeFence; margin < 30*time.Second {
		t.Errorf("the fence %v leaves %v before the hub's quiet %v", UpgradeFence, margin, apiserver.UpgradeTakeoverQuiet)
	}
	// The report is repeated well inside the fence.
	if applyBeat*4 > UpgradeFence {
		t.Errorf("the report is repeated every %v: too few inside the fence %v", applyBeat, UpgradeFence)
	}
}

// A review of the rights that gets no answer is asked again a few times,
// then the Hello goes out without upgrade_requests; it is never held for
// ever, and the next Hello asks again.
func TestUnreadRightsHoldTheHelloOnlyAFewTimes(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, hellos: []helloAnswer{{err: linkclient.ErrBusy}}}
	f := newFixture(t, link)
	u := &upgrader{ready: fmt.Errorf("%w: no answer", ErrNotDecided)}
	upgrading(f, u)
	f.agent.cfg.RightsPause = time.Millisecond
	f.start()
	f.eventually("two Hellos", func() bool { return link.count("hello ") >= 2 })
	f.end()
	u.mu.Lock()
	asked := u.readys
	u.mu.Unlock()
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && strings.Contains(c, "upgrades=true") {
			t.Errorf("a Hello said upgrades with the rights unread: %s", c)
		}
	}
	if asked < 2*rightsTries || asked > 3*rightsTries {
		t.Errorf("the rights were asked %d times for two Hellos, want %d each", asked, rightsTries)
	}
}

// A fresh request fenced before the hub took any report of it changed
// nothing and was never seen running: the session is kept, and the request
// given again is run again in it.
func TestAFreshRequestFencedBeforeAnyReportRunsAgainInTheSession(t *testing.T) {
	var mu sync.Mutex
	quiet := true
	var revs []uint64
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	link.upgradeAnswer = func(p linkclient.UpgradeProgress) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		revs = append(revs, p.Revision)
		if quiet {
			return false, errors.New("the hub did not answer")
		}
		return false, nil
	}
	f := newFixture(t, link)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		if err := ctl.Proceed(ctx); err != nil {
			return linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeEnded, Reason: "canceled"}
		}
		return step("done")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = 200 * time.Millisecond
	f.start()
	f.eventually("the first run fenced", func() bool { return strings.Contains(f.logs.String(), "fenced before the hub took a report") })
	hellos := link.count("hello ")
	mu.Lock()
	quiet = false
	mu.Unlock()
	link.set(func(s *scripted) { s.offers = append(s.offers, upOffer()) })
	f.eventually("the request given again is run", func() bool { return u.count() == 2 })
	f.eventually("the second run ends done", func() bool {
		r := link.upgradeReports()
		return len(r) > 0 && r[len(r)-1].Phase == linkclient.UpgradeEnded && r[len(r)-1].Reason == ""
	})
	f.end()
	if n := link.count("hello "); n != hellos {
		t.Errorf("the session was ended: %d Hellos, %d before", n, hellos)
	}
	for _, p := range link.upgradeReports() {
		if p.Reason == "canceled" {
			t.Errorf("the end of the fenced run was reported: %+v", p)
		}
	}
	// Every report sent, the ones not answered included, has a number of
	// its own, from 1; the run given again in the same session goes on
	// with the numbers of the one before, so that the hub never takes one
	// of its reports as older than a report of the first run.
	mu.Lock()
	defer mu.Unlock()
	for i, r := range revs {
		if r != uint64(i+1) {
			t.Fatalf("the revisions sent: %v", revs)
		}
	}
}

// A call of the fence timer's callback for an earlier deadline, run after
// a report taken renewed it (Go may run an AfterFunc whose timer had fired
// after it was reset), leaves the fence live; the callback of the deadline
// in force cuts it.
func TestAStaleTimerCallbackLeavesTheFenceLive(t *testing.T) {
	fence, cut := context.WithCancelCause(context.Background())
	defer cut(nil)
	r := &upgradeRun{fence: fence, cut: cut, dur: time.Hour}
	r.mu.Lock()
	r.setDeadline(time.Now().Add(time.Hour))
	old := r.gen
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.timer.Stop()
		r.mu.Unlock()
	}()
	r.taken(0, time.Now(), false, linkclient.PausesUnsaid)
	r.expire(old)
	if err := context.Cause(fence); err != nil {
		t.Fatalf("a callback of an earlier deadline cut the renewed fence: %v", err)
	}
	if !r.live() {
		t.Error("the renewed run is not live")
	}
	r.mu.Lock()
	now := r.gen
	r.mu.Unlock()
	r.expire(now)
	if err := context.Cause(fence); !errors.Is(err, errFenceSilence) {
		t.Errorf("the callback of the deadline in force: %v", err)
	}
}

// A fresh request's fence counts from when the agent received it, not
// from an earlier poll whose answer was not read.
func TestAFreshRequestsFenceCountsFromItsReceipt(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, pollErr: errors.New("the hub did not answer")}
	f := newFixture(t, link)
	fenced := make(chan error, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		select {
		case <-ctl.Fence.Done():
			fenced <- context.Cause(ctl.Fence)
		case <-time.After(100 * time.Millisecond):
			fenced <- nil
		}
		return step("done")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = 300 * time.Millisecond
	f.start()
	f.eventually("polls unanswered", func() bool { return link.count("poll ") >= 3 })
	time.Sleep(400 * time.Millisecond)
	link.set(func(s *scripted) { s.pollErr, s.offers = nil, []linkclient.ApplyOffer{upOffer()} })
	if cause := <-fenced; cause != nil {
		t.Errorf("a fresh request was fenced at once, for %v: its fence counted from an earlier unanswered poll", cause)
	}
	f.end()
}

// A resume ends the pause it names: one of an earlier pause is used up
// and dropped, and while the run pauses after each step a resume that
// names no step ends no pause; each resume ends one pause.
func TestAResumeEndsOnlyThePauseItNames(t *testing.T) {
	cp2 := &linkclient.UpgradeStep{Machine: "10.5.0.3", Part: linkclient.StepImages}
	w1 := &linkclient.UpgradeStep{Machine: "10.5.0.4", Part: linkclient.StepKubelet}
	paused := func(pauses linkclient.UpgradePauses, next *linkclient.UpgradeStep) *upgradeRun {
		r := &upgradeRun{resumeCh: make(chan struct{}), pauses: pauses}
		r.last = linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Next: next}
		return r
	}
	ends := func(r *upgradeRun) bool {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		return r.waitResume(ctx) == nil
	}
	for _, c := range []struct {
		name   string
		pauses linkclient.UpgradePauses
		next   *linkclient.UpgradeStep
		got    *linkclient.UpgradeStep
		want   bool
	}{
		{"its step, in steps", linkclient.PausesEachStep, w1, w1, true},
		{"an earlier step, in steps", linkclient.PausesEachStep, w1, cp2, false},
		{"no step, in steps", linkclient.PausesEachStep, w1, nil, false},
		{"no step, after the first worker", linkclient.PausesAsAsked, w1, nil, true},
		{"another step, after the first worker", linkclient.PausesAsAsked, w1, cp2, false},
		{"a step, where the pause named none", linkclient.PausesAsAsked, nil, w1, false},
		{"none, where the pause named none", linkclient.PausesAsAsked, nil, nil, true},
	} {
		r := paused(c.pauses, c.next)
		r.gotResume(c.got, nil)
		if got := ends(r); got != c.want {
			t.Errorf("%s: ended %v, want %v", c.name, got, c.want)
		}
	}
	// A resume ends one pause only.
	r := paused(linkclient.PausesEachStep, w1)
	r.gotResume(w1, nil)
	if !ends(r) {
		t.Fatal("the resume did not end its pause")
	}
	if ends(r) {
		t.Error("one resume ended a second pause")
	}
	// A resume given while the run waits ends the wait.
	r = paused(linkclient.PausesEachStep, cp2)
	done := make(chan error, 1)
	go func() { done <- r.waitResume(context.Background()) }()
	time.Sleep(10 * time.Millisecond)
	r.gotResume(w1, nil)
	r.gotResume(cp2, nil)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the resume given while the run waits did not end its pause")
	}
}

// The picks are those of the resume that ended the last pause: a plain
// resume of the next pause picks nothing, also of what an earlier one
// picked, and a resume of another pause brings none.
func TestPicksLastUntilTheNextPause(t *testing.T) {
	w1 := &linkclient.UpgradeStep{Machine: "10.5.0.4", Part: linkclient.StepImages}
	cp2 := &linkclient.UpgradeStep{Machine: "10.5.0.3", Part: linkclient.StepImages}
	r := &upgradeRun{resumeCh: make(chan struct{}), pauses: linkclient.PausesAsAsked}
	r.last = linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Next: w1}
	istiod := linkclient.PodPick{Namespace: "istio-system", Name: "istiod-1", UID: "0000aaaa-0000-4000-8000-000000000001"}
	wait := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := r.waitResume(ctx); err != nil {
			t.Fatal(err)
		}
	}
	r.gotResume(cp2, []linkclient.PodPick{{Namespace: "default", Name: "web-1", UID: "0000aaaa-0000-4000-8000-000000000002"}})
	r.gotResume(w1, []linkclient.PodPick{istiod, istiod})
	wait()
	if got := r.getPicks(); len(got) != 1 || got[0] != istiod {
		t.Fatalf("the picks after the resume that picked: %v", got)
	}
	r.gotResume(w1, nil)
	wait()
	if got := r.getPicks(); len(got) != 0 {
		t.Fatalf("a plain resume kept the earlier picks: %v", got)
	}
}

// Where the run pauses is the hub's word: the offer's first, then the
// answer to each report taken, which a Proceed that returned has heard; an
// answer that says nothing keeps the last word.
func TestThePausesAreTheHubsLastWord(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true}
	o := upOffer()
	o.Upgrade.Pauses = linkclient.PausesAsAsked
	link.offers = []linkclient.ApplyOffer{o}
	link.upgradePauses = linkclient.PausesEachStep
	f := newFixture(t, link)
	got := make(chan []linkclient.UpgradePauses, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		var seen []linkclient.UpgradePauses
		seen = append(seen, ctl.Pauses())
		ctl.Report(step("pending"))
		if err := ctl.Proceed(ctx); err != nil {
			return step("skipped")
		}
		seen = append(seen, ctl.Pauses())
		link.mu.Lock()
		link.upgradePauses = linkclient.PausesUnsaid
		link.mu.Unlock()
		ctl.Report(step("installing"))
		if err := ctl.Proceed(ctx); err != nil {
			return step("skipped")
		}
		seen = append(seen, ctl.Pauses())
		got <- seen
		<-ctx.Done()
		return step("done")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.start()
	select {
	case seen := <-got:
		want := []linkclient.UpgradePauses{linkclient.PausesAsAsked, linkclient.PausesEachStep, linkclient.PausesEachStep}
		if !slices.Equal(seen, want) {
			t.Errorf("the pauses the run heard: %v, want %v", seen, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run did not proceed")
	}
	f.end()
}

// A resume that comes while the run is paused and before the hub took the
// report of that pause is dropped; one after is latched.
func TestAResumeIsLatchedOnlyAfterThePauseWasTaken(t *testing.T) {
	w1 := &linkclient.UpgradeStep{Machine: "10.5.0.4", Part: linkclient.StepMachine}
	r := &upgradeRun{resumeCh: make(chan struct{}), wake: make(chan struct{}, 1)}
	r.progress(linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeRunning})
	r.took = r.seq
	r.progress(linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradePaused, Next: w1})
	r.gotResume(w1, []linkclient.PodPick{{Namespace: "a", Name: "b", UID: "0000aaaa-0000-4000-8000-000000000001"}})
	if r.resumeGot {
		t.Fatal("a resume before the pause was taken was latched")
	}
	r.took = r.seq
	r.gotResume(w1, nil)
	if !r.resumeGot || len(r.resumePicks) != 0 {
		t.Fatalf("the resume after the pause was taken: got %v picks %v", r.resumeGot, r.resumePicks)
	}
}
