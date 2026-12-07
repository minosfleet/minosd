package run

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A run handed over at a step's boundary: HandOver returns once a report
// made after it was taken, the run's end is never reported, the loop ends
// its term on its own, Yielded says so, and the HandOver to the hub names
// the request. A new term forgets it.
func TestAHandedOverRunEndsTheTermAndNamesTheRequest(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	handed := make(chan error, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		err := ctl.HandOver(ctx)
		handed <- err
		return step("pending")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.start()
	select {
	case err := <-handed:
		if err != nil {
			t.Fatalf("HandOver: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("HandOver did not return")
	}
	if len(link.upgradeReports()) == 0 {
		t.Fatal("HandOver returned before any report was taken")
	}
	select {
	case <-f.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the term did not end after the hand-over")
	}
	if !f.agent.Yielded() || f.agent.Retired() {
		t.Errorf("yielded %v, retired %v", f.agent.Yielded(), f.agent.Retired())
	}
	for _, p := range link.upgradeReports() {
		if p.Phase == linkclient.UpgradeEnded {
			t.Errorf("an end was reported: %+v", p)
		}
	}
	if !f.agent.HandOver(context.Background()) {
		t.Fatal("the hand-over was not taken")
	}
	named := 0
	for _, c := range link.log() {
		if strings.HasPrefix(c, "handover ") && strings.HasSuffix(c, " upgrade="+upRequest) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("the HandOver named the request %d times: %v", named, link.log())
	}
	// A new term forgets the hand-over.
	ctx, stop := context.WithCancel(context.Background())
	stop()
	f.agent.Run(ctx)
	if f.agent.Yielded() {
		t.Error("a new term still says yielded")
	}
}

// The term ends only once the engine has returned: the hub gives the
// request to the next session at once, so nothing of this run may still
// be going.
func TestAHandedOverRunEndsTheTermOnlyAfterTheEngineReturned(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	handed, release := make(chan error, 1), make(chan struct{})
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		ctl.Report(step("pending"))
		handed <- ctl.HandOver(ctx)
		<-release
		return step("pending")
	}}
	upgrading(f, u)
	f.agent.cfg.UpgradeFence = time.Hour
	f.start()
	select {
	case err := <-handed:
		if err != nil {
			t.Fatalf("HandOver: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("HandOver did not return")
	}
	select {
	case <-f.ended:
		t.Fatal("the term ended while the engine had not returned")
	case <-time.After(2 * time.Second):
	}
	close(release)
	select {
	case <-f.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the term did not end after the engine returned")
	}
	if !f.agent.Yielded() {
		t.Error("not yielded")
	}
}
