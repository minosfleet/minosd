package run

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/handover"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// takeoverEngine is the test engine that also takes requests over: what
// it was given at a takeover is kept.
type takeoverEngine struct {
	*engine
	taken  [][]linkclient.MachineStep
	shown  []map[string]string
	values []map[string]string
	// refuse, when set, is the word the engine refuses the request with.
	refuse string
}

func (e *takeoverEngine) ApplyTakeover(ctx context.Context, in linkclient.Intent, chosen []string, _, _ int, _ []livelist.Word, shown, values map[string]string, last []linkclient.MachineStep, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	e.mu.Lock()
	e.taken = append(e.taken, last)
	e.shown = append(e.shown, shown)
	e.values = append(e.values, values)
	e.mu.Unlock()
	if e.refuse != "" {
		return last, e.refuse
	}
	return e.Apply(ctx, in, chosen, func(now []linkclient.MachineStep) { progress(over(last, now)) }, proceed)
}

// over is a takeover's last report with what the run says now over it: the
// real engine names every machine of the last report from its first word on.
func over(last, now []linkclient.MachineStep) []linkclient.MachineStep {
	out := slices.Clone(last)
	for _, m := range now {
		if i := slices.IndexFunc(out, func(l linkclient.MachineStep) bool { return l.Machine == m.Machine }); i >= 0 {
			out[i] = m
		} else {
			out = append(out, m)
		}
	}
	return out
}

func (e *takeoverEngine) takenOver() [][]linkclient.MachineStep {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([][]linkclient.MachineStep(nil), e.taken...)
}

// An agent that takes takeovers asks for them only of a hub that gives
// them; an engine that cannot take one never asks.
func TestATakeoverIsAskedForOnlyWhenBothSidesTakeIt(t *testing.T) {
	for name, c := range map[string]struct {
		hub, engine, want bool
	}{
		"both":              {hub: true, engine: true, want: true},
		"an earlier hub":    {engine: true},
		"an earlier engine": {hub: true},
	} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, applyTakeover: c.hub}
			f := newFixture(t, link)
			managing(f, newEngine())
			if c.engine {
				f.agent.cfg.Apply = &takeoverEngine{engine: newEngine()}
			}
			f.start()
			f.eventually("several polls", func() bool { return link.count("poll ") >= 3 })
			f.end()
			link.mu.Lock()
			asked := link.takeoverPolls > 0
			link.mu.Unlock()
			if asked != c.want {
				t.Errorf("asked for a takeover: %v, want %v", asked, c.want)
			}
		})
	}
}

// A term that ends with a machine under its try leaves the run to the
// takeover: no end is reported and the run is not kept for the next
// term; the next term asks for nothing until the run left has ended,
// and is given the request over with the last report.
func TestARunLeftToATakeoverReportsNoEnd(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, applyTakeover: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := &takeoverEngine{engine: newEngine()}
	e.watch = 500 * time.Millisecond
	f.agent.cfg.Apply = e
	f.agent.cfg.ApplyPoll, f.agent.cfg.ApplyBeat = 5*time.Millisecond, 5*time.Millisecond
	f.agent.cfg.ApplyLastWord = 50 * time.Millisecond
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
	if f.agent.run != nil {
		t.Fatal("a run left to the takeover is kept for the next term")
	}
	if f.agent.abandoned == nil {
		t.Fatal("the run left is not waited for")
	}
	if err := <-e.ended; !errors.Is(err, handover.ErrAbandoned) {
		t.Errorf("the engine read the run's end as %v; want it left to the takeover", err)
	}
	before := len(link.reports())
	time.Sleep(100 * time.Millisecond)
	for _, r := range link.reports() {
		if r.Ended {
			t.Fatalf("a run left to the takeover reported its end: %+v", r)
		}
	}
	if len(link.reports()) != before {
		t.Error("a run left to the takeover reported after its term")
	}
	last := []linkclient.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "confirmed"}, {Machine: "10.5.0.3", State: "applying"}}
	link.set(func(s *scripted) {
		s.offers = []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest, Takeover: true, Last: last, Shown: map[string]string{"10.5.0.3": shownDigest}, Values: map[string]string{"10.5.0.3": readDigest}}}
	})
	close(e.release)
	f.start()
	f.eventually("the run taken over ends", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
	if got := e.takenOver(); len(got) != 1 || len(got[0]) != 2 || got[0][1].State != "applying" {
		t.Errorf("taken over with %+v", got)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.shown) != 1 || e.shown[0]["10.5.0.3"] != shownDigest {
		t.Errorf("taken over bound to %v", e.shown)
	}
	if len(e.values) != 1 || e.values[0]["10.5.0.3"] != readDigest {
		t.Errorf("taken over bound to the values %v", e.values)
	}
}

// Without the hub's promise of a takeover, a term's end keeps the run, and
// the next term reports its end.
func TestWithoutATakeoverTheNextTermReportsTheEnd(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := &takeoverEngine{engine: newEngine()}
	e.watch = 500 * time.Millisecond
	f.agent.cfg.Apply = e
	f.agent.cfg.ApplyPoll, f.agent.cfg.ApplyBeat = 5*time.Millisecond, 5*time.Millisecond
	f.agent.cfg.ApplyLastWord = 50 * time.Millisecond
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
	if f.agent.run == nil || f.agent.abandoned != nil {
		t.Fatal("without the hub's promise the run was left")
	}
	if err := <-e.ended; err == nil || errors.Is(err, handover.ErrAbandoned) {
		t.Errorf("without the hub's promise the engine read the run's end as %v", err)
	}
	f.start()
	f.eventually("the end in the next term", func() bool {
		r := link.reports()
		return len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
}

// The first report of a run taken over carries what the earlier session said
// of the machines, and so does its end, also when it ends before the engine
// began: a machine it confirmed keeps the change, and none is left applying
// in a request that ended. The hub takes a refusal only without machines.
func TestARunTakenOverReportsWhatTheEarlierSessionSaid(t *testing.T) {
	last := []linkclient.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "confirmed"}, {Machine: "10.5.0.3", State: "applying"}}
	for name, c := range map[string]struct {
		version uint64
		err     error
		refuse  string
		want    string
	}{
		"the engine runs":               {version: 4},
		"the engine refuses":            {version: 4, refuse: "unreachable", want: "failed unreachable"},
		"another version of the intent": {version: 5, want: "failed notJudged"},
		"the intent cannot be read":     {version: 4, err: errors.New("no answer"), want: "failed notJudged"},
	} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, applyTakeover: true, intentErr: c.err,
				intentNow: &linkclient.Intent{Patches: "machine: {}", Version: c.version, Digest: offerDigest},
				offers:    []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest, Takeover: true, Last: last}}}
			f := newFixture(t, link)
			e := &takeoverEngine{engine: newEngine(), refuse: c.refuse}
			managing(f, e.engine)
			f.agent.cfg.Apply = e
			close(e.release)
			f.start()
			f.eventually("the end is reported", func() bool {
				r := link.reports()
				return len(r) > 0 && r[len(r)-1].Ended
			})
			f.end()
			r := link.reports()
			for _, p := range []linkclient.ApplyProgress{r[0], r[len(r)-1]} {
				if len(p.Machines) != 2 || p.Machines[0].State != "confirmed" || p.Refused != "" {
					t.Fatalf("a report: %+v", p)
				}
			}
			if m := r[len(r)-1].Machines[1]; c.want != "" && m.State+" "+m.Reason != c.want {
				t.Errorf("the machine under a try: %+v, want %s", m, c.want)
			}
		})
	}
}

// A request refused whole ends in a form the hub takes: a refusal names no
// machine, and a machine left under a try is not left applying for good.
func TestARefusedEndLeavesNoMachineApplying(t *testing.T) {
	waiting := []linkclient.MachineStep{{Machine: "a", State: "confirmed"}, {Machine: "b", State: "refused", Reason: "noChange"}, {Machine: "c", State: "pending"}}
	under := slices.Clone(waiting)
	under[1] = linkclient.MachineStep{Machine: "b", State: "applying", Steps: []linkclient.ApplyLogStep{{Step: "planned"}}}
	now := time.Unix(1_800_000_000, 0)
	for name, c := range map[string]struct {
		last   []linkclient.MachineStep
		chosen []string
		why    string
		word   string
		want   []string
	}{
		"unreachable":                  {last: under, why: "unreachable", want: []string{"confirmed ", "failed unreachable", "skipped halted"}},
		"the machines are not known":   {last: under, why: "membersUnknown", want: []string{"confirmed ", "failed unreachable", "skipped halted"}},
		"the intent cannot be read":    {last: under, why: "intentUnreadable", want: []string{"confirmed ", "failed notJudged", "skipped halted"}},
		"another intent":               {last: under, why: "intentChanged", want: []string{"confirmed ", "failed notJudged", "skipped halted"}},
		"busy":                         {last: under, why: "busy", chosen: []string{"b", "c"}, want: []string{"confirmed ", "failed unexpected", "skipped halted"}},
		"no machine under a try":       {last: waiting, why: "unreachable", word: "unreachable"},
		"nothing reported before":      {why: "unreachable", word: "unreachable"},
		"a chosen machine is not told": {last: under[:2], chosen: []string{"b", "c"}, why: "unreachable", word: "unreachable"},
	} {
		t.Run(name, func(t *testing.T) {
			run := &applyRun{request: "ar-1", machines: c.last}
			run.endRefused(c.last, c.chosen, c.why, now)
			p, _, _ := run.report()
			var got []string
			for _, m := range p.Machines {
				got = append(got, m.State+" "+m.Reason)
			}
			if !p.Ended || p.Refused != c.word || !slices.Equal(got, c.want) {
				t.Fatalf("ended %v, refused %q with %q, want %q with %q", p.Ended, p.Refused, got, c.word, c.want)
			}
			if len(got) == 3 && (!p.Machines[1].Ended.Equal(now) || len(p.Machines[1].Steps) != 1) {
				t.Errorf("the machine under a try: %+v", p.Machines[1])
			}
		})
	}
	if under[1].State != "applying" {
		t.Error("the last report was changed in place")
	}
}
