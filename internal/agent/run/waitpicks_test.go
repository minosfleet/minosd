package run

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The hub's word alone deletes no pod: a pick is taken only while the run is
// not paused and its own last report says that the machine takes picks and
// holds that pod, by namespace, name and UID. It is given once, to its
// machine, and does not outlive the wait.
func TestAWaitPickIsHeldToTheAgentsOwnReport(t *testing.T) {
	istiod := linkclient.PodPick{Namespace: "istio-system", Name: "istiod-1", UID: "0000aaaa-0000-4000-8000-000000000001"}
	report := func(phase linkclient.UpgradePhase, takes bool) linkclient.UpgradeProgress {
		return linkclient.UpgradeProgress{Request: upRequest, Phase: phase, Machines: []linkclient.UpgradeMachineStep{
			{Machine: "10.5.0.4", State: "draining", TakesPicks: takes, HeldUntil: time.Unix(1, 0),
				Holds: []linkclient.DrainHold{{Namespace: istiod.Namespace, Name: istiod.Name, UID: istiod.UID, Budgets: []string{"istiod"}}}},
			{Machine: "10.5.0.5", State: "draining", TakesPicks: true, HeldUntil: time.Unix(1, 0)}}}
	}
	one := func(machine string, p linkclient.PodPick) []linkclient.HeldPodPick {
		return []linkclient.HeldPodPick{{Machine: machine, Pod: p}}
	}
	fresh := func() *upgradeRun { return &upgradeRun{resumeCh: make(chan struct{}), wake: make(chan struct{}, 1)} }
	otherUID, otherName, otherNS := istiod, istiod, istiod
	otherUID.UID, otherName.Name, otherNS.Namespace = "0000aaaa-0000-4000-8000-000000000002", "istiod-2", "kube-system"
	for name, tc := range map[string]struct {
		last linkclient.UpgradeProgress
		give []linkclient.HeldPodPick
	}{
		"nothing reported yet":               {linkclient.UpgradeProgress{}, one("10.5.0.4", istiod)},
		"paused":                             {report(linkclient.UpgradePaused, true), one("10.5.0.4", istiod)},
		"a machine that takes none":          {report(linkclient.UpgradeRunning, false), one("10.5.0.4", istiod)},
		"another machine that waits":         {report(linkclient.UpgradeRunning, true), one("10.5.0.5", istiod)},
		"a machine the run does not have":    {report(linkclient.UpgradeRunning, true), one("10.5.0.9", istiod)},
		"another UID under the name":         {report(linkclient.UpgradeRunning, true), one("10.5.0.4", otherUID)},
		"another name under the UID":         {report(linkclient.UpgradeRunning, true), one("10.5.0.4", otherName)},
		"another namespace of the same name": {report(linkclient.UpgradeRunning, true), one("10.5.0.4", otherNS)},
	} {
		r := fresh()
		if tc.last.Phase != 0 {
			r.progress(tc.last)
		}
		if got := r.gotWaitPicks(tc.give); len(got) != 0 || len(r.getWaitPicks("10.5.0.4"))+len(r.getWaitPicks("10.5.0.5"))+len(r.getWaitPicks("10.5.0.9")) != 0 {
			t.Errorf("%s: taken %v", name, got)
		}
	}
	r := fresh()
	r.progress(report(linkclient.UpgradeRunning, true))
	if got := r.gotWaitPicks(one("10.5.0.4", istiod)); len(got) != 1 {
		t.Fatalf("a pod the run waits for: %v", got)
	}
	if got := r.gotWaitPicks(one("10.5.0.4", istiod)); len(got) != 0 || len(r.getWaitPicks("10.5.0.4")) != 1 {
		t.Errorf("given again: %v, kept %v", got, r.getWaitPicks("10.5.0.4"))
	}
	if got := r.getWaitPicks("10.5.0.5"); len(got) != 0 {
		t.Errorf("another machine reads %v", got)
	}
	// The run goes on: still picked. At its next pause no longer, also after
	// the resume.
	r.progress(report(linkclient.UpgradeRunning, true))
	if len(r.getWaitPicks("10.5.0.4")) != 1 {
		t.Error("dropped by a report of the same wait")
	}
	r.progress(report(linkclient.UpgradePaused, false))
	r.progress(report(linkclient.UpgradeRunning, true))
	if got := r.getWaitPicks("10.5.0.4"); len(got) != 0 {
		t.Errorf("a pick outlived the pause: %v", got)
	}
}

// A pick the hub gives on a poll reaches the engine through the control.
func TestAWaitPickReachesTheRun(t *testing.T) {
	pod := linkclient.PodPick{Namespace: "istio-system", Name: "istiod-1", UID: "0000aaaa-0000-4000-8000-000000000001"}
	pick := linkclient.ApplyOffer{HeldPicks: &linkclient.UpgradeHeldPicks{Request: upRequest, Picks: []linkclient.HeldPodPick{{Machine: "10.5.0.2", Pod: pod}}}}
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: []linkclient.ApplyOffer{upOffer()}}
	f := newFixture(t, link)
	got := make(chan []linkclient.PodPick, 1)
	u := &upgrader{body: func(ctx context.Context, ctl UpgradeControl) linkclient.UpgradeProgress {
		p := step("draining")
		p.Machines[0].TakesPicks, p.Machines[0].HeldUntil = true, time.Now().Add(time.Minute)
		p.Machines[0].Holds = []linkclient.DrainHold{{Namespace: pod.Namespace, Name: pod.Name, UID: pod.UID, Budgets: []string{"istiod"}}}
		ctl.Report(p)
		link.mu.Lock()
		link.offers = append(link.offers, pick)
		link.mu.Unlock()
		for i := 0; i < 1000; i++ {
			if have := ctl.WaitPicks("10.5.0.2"); len(have) > 0 {
				got <- have
				return step("done")
			}
			time.Sleep(5 * time.Millisecond)
		}
		got <- nil
		return step("done")
	}}
	upgrading(f, u)
	f.start()
	select {
	case have := <-got:
		if len(have) != 1 || have[0] != pod {
			t.Errorf("the run reads %v", have)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no answer")
	}
	f.end()
}
