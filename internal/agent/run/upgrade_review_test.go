package run

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// hubLike answers upgrade reports as the hub's link does for the session:
// a report of an epoch that is not the active one is answered Fenced
// (internal/link/intent.go activeSession); an end "canceled" that nobody
// canceled is refused with stop (internal/hub/apiserver/upgradelink.go
// upgradeEndOf), when refuseCanceled is set.
type hubLike struct {
	*scripted
	hmu            sync.Mutex
	quiet          bool
	lost           bool
	refuseCanceled bool
	stale          int
	refusedEnds    int
	pollFenced     bool
	pollFencedAt   time.Time
}

func (h *hubLike) with(fn func(h *hubLike)) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	fn(h)
}

func (h *hubLike) ReportUpgrade(_ context.Context, epoch uint64, _ string, p linkclient.UpgradeProgress) (bool, linkclient.UpgradePauses, error) {
	h.scripted.mu.Lock()
	cur := h.scripted.epoch
	h.scripted.note("upgraded epoch=%d phase=%d reason=%s", epoch, p.Phase, p.Reason)
	h.scripted.mu.Unlock()
	h.hmu.Lock()
	defer h.hmu.Unlock()
	switch {
	case h.quiet:
		return false, linkclient.PausesUnsaid, errors.New("the hub did not answer")
	case h.lost:
		h.lost = false
		return false, linkclient.PausesUnsaid, linkclient.ErrFenced
	case epoch != cur:
		h.stale++
		return false, linkclient.PausesUnsaid, linkclient.ErrFenced
	case h.refuseCanceled && p.Phase == linkclient.UpgradeEnded && p.Reason == "canceled":
		h.refusedEnds++
		return true, linkclient.PausesUnsaid, linkclient.ErrReportRefused
	}
	h.scripted.mu.Lock()
	h.scripted.upgraded = append(h.scripted.upgraded, p)
	h.scripted.mu.Unlock()
	return false, linkclient.PausesUnsaid, nil
}

func (h *hubLike) Poll(ctx context.Context, epoch uint64, stream string, upgrades, takeover bool) (linkclient.ApplyOffer, bool, error) {
	h.hmu.Lock()
	if h.pollFenced {
		if h.pollFencedAt.IsZero() {
			h.pollFencedAt = time.Now()
		}
		h.hmu.Unlock()
		return linkclient.ApplyOffer{}, false, linkclient.ErrFenced
	}
	h.hmu.Unlock()
	return h.scripted.Poll(ctx, epoch, stream, upgrades, takeover)
}

func canceledEnd() linkclient.UpgradeProgress {
	return linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeEnded, Reason: "canceled",
		Machines: []linkclient.UpgradeMachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "failed", Reason: "canceled"}}}
}

func doneEnd() linkclient.UpgradeProgress {
	return linkclient.UpgradeProgress{Request: upRequest, Phase: linkclient.UpgradeEnded,
		Machines: []linkclient.UpgradeMachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "done"}}}
}

// A run cut by the silence timer (not by fenceUp), which had a report
// taken, and whose session then changes.
func TestARunFencedForSilenceThenTheSessionChangesSettles(t *testing.T) {
	for _, name := range []string{"control: the session is lost before the fence", "the silence fence comes first"} {
		t.Run(name, func(t *testing.T) {
			silenceFirst := strings.HasPrefix(name, "the silence")
			link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
			f := newFixture(t, link)
			h := &hubLike{scripted: link}
			f.agent.cfg.Link = h
			fenced := make(chan error, 1)
			u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
				ctl.Report(step("rebooting"))
				<-ctl.Fence.Done()
				fenced <- context.Cause(ctl.Fence)
				return canceledEnd()
			}}
			upgrading(f, u)
			f.agent.cfg.UpgradeFence = time.Hour
			if silenceFirst {
				f.agent.cfg.UpgradeFence = 200 * time.Millisecond
			}
			f.start()
			f.eventually("reports taken", func() bool { return len(link.upgradeReports()) >= 2 })
			if silenceFirst {
				h.with(func(h *hubLike) { h.quiet = true })
				select {
				case cause := <-fenced:
					t.Logf("fenced for: %v", cause)
				case <-time.After(5 * time.Second):
					t.Fatal("never fenced")
				}
				time.Sleep(50 * time.Millisecond)
			}
			// The hub answers again, and the session is no longer this agent's.
			h.with(func(h *hubLike) { h.quiet, h.lost = false, true })
			if !silenceFirst {
				select {
				case cause := <-fenced:
					t.Logf("fenced for: %v", cause)
				case <-time.After(5 * time.Second):
					t.Fatal("never fenced")
				}
			}
			time.Sleep(100 * time.Millisecond)
			hellos0, sends0 := link.count("hello "), link.count("send ")
			time.Sleep(time.Second)
			hellos, sends := link.count("hello ")-hellos0, link.count("send ")-sends0
			var stale int
			h.with(func(h *hubLike) { stale = h.stale })
			t.Logf("in one second after the session changed: %d Hellos, %d snapshot sends, %d reports of the old epoch answered Fenced so far", hellos, sends, stale)
			if hellos > 3 || sends == 0 {
				t.Errorf("the agent does not settle: %d Hellos and %d snapshot sends in one second; the run of the old session is reported for ever (%d stale reports)", hellos, sends, stale)
			}
			// The run of the old session is forgotten: the request given
			// again (the hub's takeover) is a run of the new one.
			link.set(func(s *scripted) { s.offers = append(s.offers, upOffer()) })
			f.eventually("the request given again is run", func() bool { return u.count() == 2 })
			f.end()
		})
	}
}

// The Lease is lost while the run's goroutine needs longer than
// ApplyLastWord to end, and is regained by the same process.
func TestTheNextTermSettlesAfterARunCutByTheLease(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	h := &hubLike{scripted: link}
	f.agent.cfg.Link = h
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("rebooting"))
		<-ctl.Fence.Done()
		time.Sleep(300 * time.Millisecond)
		return canceledEnd()
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.agent.cfg.ApplyLastWord = 20 * time.Millisecond
	f.start()
	f.eventually("a report taken", func() bool { return len(link.upgradeReports()) >= 1 })
	f.end()
	// The fence's line names the term's end, not "context canceled".
	f.eventually("the fence's line", func() bool { return strings.Contains(f.logs.String(), "at its fence") })
	if logs := f.logs.String(); !strings.Contains(logs, `"why":"`+errFenceTerm.Error()+`"`) {
		t.Errorf("the fence's line does not name the Lease:\n%s", logs)
	}
	f.start()
	time.Sleep(600 * time.Millisecond)
	hellos0, sends0 := link.count("hello "), link.count("send ")
	time.Sleep(time.Second)
	hellos, sends := link.count("hello ")-hellos0, link.count("send ")-sends0
	var stale int
	h.with(func(h *hubLike) { stale = h.stale })
	t.Logf("in one second of the next term: %d Hellos, %d snapshot sends, %d reports of the old epoch answered Fenced so far", hellos, sends, stale)
	if hellos > 3 || sends == 0 {
		t.Errorf("the agent does not settle in its next term: %d Hellos and %d snapshot sends in one second (%d stale reports)", hellos, sends, stale)
	}
	link.set(func(s *scripted) { s.offers = append(s.offers, upOffer()) })
	f.eventually("the request given again is run in the next term", func() bool { return u.count() == 2 })
	f.end()
}

// No warning after a run that ended done and whose end the hub took.
func TestNoSilenceWarningAfterADoneRun(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		if err := ctl.Proceed(ctx); err != nil {
			return canceledEnd()
		}
		return doneEnd()
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = 150 * time.Millisecond
	f.start()
	f.eventually("the end taken", func() bool {
		r := link.upgradeReports()
		return len(r) > 0 && r[len(r)-1].Phase == linkclient.UpgradeEnded && r[len(r)-1].Reason == ""
	})
	time.Sleep(500 * time.Millisecond)
	f.end()
	if logs := f.logs.String(); !strings.Contains(logs, "the upgrade request ended") || strings.Contains(logs, "at its fence") {
		t.Errorf("a run that ended done is not logged as ended:\n%s", logs)
	}
	if strings.Contains(f.logs.String(), "has taken no report of the upgrade request in time") {
		t.Errorf("after a run that ended done and was reported, the log warns that the hub took no report in time")
	}
}

// The hub answers every report at once; the read of the cluster takes
// longer than the fence.
func TestASlowReadOfTheClusterDoesNotFenceAHealthyRun(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	var slow atomic.Bool
	f.agent.cfg.Collect = func(ctx context.Context) (observe.Snapshot, error) {
		if slow.Load() {
			select {
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
			}
		}
		return observe.Snapshot{KeyGen: "k1"}, nil
	}
	fenced := make(chan error, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("rebooting"))
		select {
		case <-ctl.Fence.Done():
			fenced <- context.Cause(ctl.Fence)
			return canceledEnd()
		case <-time.After(3 * time.Second):
			fenced <- nil
			return doneEnd()
		}
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = 300 * time.Millisecond
	f.start()
	f.eventually("reports taken", func() bool { return len(link.upgradeReports()) >= 2 })
	slow.Store(true)
	if cause := <-fenced; cause != nil {
		t.Errorf("a run whose every report the hub took at once was fenced: %v (the loop sends no report while it reads the cluster)", cause)
	}
	f.end()
}

// A poll answered Fenced while the loop's backoff has grown.
func TestAPollAnsweredFencedFencesAtOnce(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()},
		sendErr: errors.New("the snapshot could not be sent")}
	f := newFixture(t, link)
	h := &hubLike{scripted: link}
	f.agent.cfg.Link = h
	f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = 500*time.Millisecond, 3*time.Second
	fencedAt := make(chan time.Time, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("rebooting"))
		<-ctl.Fence.Done()
		fencedAt <- time.Now()
		return canceledEnd()
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.start()
	f.eventually("reports taken and snapshots failed", func() bool { return len(link.upgradeReports()) >= 2 && link.count("send ") >= 6 })
	h.with(func(h *hubLike) { h.pollFenced = true })
	select {
	case at := <-fencedAt:
		var asked time.Time
		h.with(func(h *hubLike) { asked = h.pollFencedAt; h.pollFenced = false })
		d := at.Sub(asked)
		t.Logf("fenced %v after the poll was answered Fenced", d)
		if d > 250*time.Millisecond {
			t.Errorf("the run was fenced %v after the hub said the session is over, not at once", d)
		}
	case <-time.After(10 * time.Second):
		t.Error("the run was not fenced within ten seconds of a poll answered Fenced")
	}
	f.end()
}

// A run cut by its silence fence in a session that still holds ends that
// session and reports no end: a hub refuses an end "canceled" nobody asked
// for, and its takeover gives the request to the next session.
func TestASilenceFenceEndsTheSessionAndReportsNoEnd(t *testing.T) {
	// A fresh request fenced before any report of it was taken keeps the
	// session (TestAFreshRequestFencedBeforeAnyReportRunsAgainInTheSession).
	for _, name := range []string{"reports taken"} {
		t.Run(name, func(t *testing.T) {
			lostAnswer := name != "reports taken"
			link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
			f := newFixture(t, link)
			h := &hubLike{scripted: link, refuseCanceled: true}
			if lostAnswer {
				h.quiet = true
			}
			f.agent.cfg.Link = h
			fenced := make(chan error, 1)
			u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
				ctl.Report(step("rebooting"))
				<-ctl.Fence.Done()
				fenced <- context.Cause(ctl.Fence)
				return canceledEnd()
			}}
			upgrading(f, u)
			f.agent.cfg.UpgradeFence = 200 * time.Millisecond
			f.start()
			if !lostAnswer {
				f.eventually("reports taken", func() bool { return len(link.upgradeReports()) >= 2 })
				h.with(func(h *hubLike) { h.quiet = true })
			}
			hellos := link.count("hello ")
			if cause := <-fenced; !errors.Is(cause, errFenceSilence) {
				t.Errorf("fenced for %v", cause)
			}
			h.with(func(h *hubLike) { h.quiet = false })
			f.eventually("a new session", func() bool { return link.count("hello ") > hellos })
			time.Sleep(300 * time.Millisecond)
			f.end()
			var refused int
			h.with(func(h *hubLike) { refused = h.refusedEnds })
			for _, p := range link.upgradeReports() {
				if p.Phase == linkclient.UpgradeEnded {
					t.Errorf("the end of a fenced run was reported: %+v", p)
				}
			}
			// The log says the fence stopped it here, not that the request ended.
			if logs := f.logs.String(); !strings.Contains(logs, "stopped the upgrade request at its fence") || !strings.Contains(logs, `"why":"the hub has taken no report of the upgrade request in time"`) || strings.Contains(logs, "the upgrade request ended") {
				t.Errorf("the log of a fenced run does not say the fence:\n%s", logs)
			}
			if refused != 0 {
				t.Errorf("%d ends were sent and refused", refused)
			}
		})
	}
}
