package run

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) Intent(_ context.Context, epoch uint64, stream string) (linkclient.Intent, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("intent epoch=%d stream=%s", epoch, stream)
	if s.intentErr != nil {
		return linkclient.Intent{}, false, s.intentErr
	}
	if s.intentNow == nil {
		return linkclient.Intent{}, false, nil
	}
	return *s.intentNow, true, nil
}

func (s *scripted) ReportIntent(_ context.Context, epoch uint64, stream string, r linkclient.IntentReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("report epoch=%d machine=%s version=%d nc=%v why=%d", epoch, r.Machine, r.IntentVersion, r.NotCompared, r.Why)
	if len(s.reportErrs) > 0 {
		err := s.reportErrs[0]
		s.reportErrs = s.reportErrs[1:]
		return err
	}
	return nil
}

// comparing gives the fixture's agent a comparison that reports two
// machines, and counts its passes.
func comparing(f *fixture) *int {
	var (
		mu sync.Mutex
		n  int
	)
	f.agent.cfg.Compare = func(_ context.Context, in linkclient.Intent, _, _ []string) []linkclient.IntentReport {
		mu.Lock()
		n++
		mu.Unlock()
		var out []linkclient.IntentReport
		for _, m := range []string{"10.0.0.1", "10.0.0.2"} {
			out = append(out, linkclient.IntentReport{Machine: m, IntentVersion: in.Version, IntentDigest: in.Digest, TalosVersion: "v1.14.5",
				Paths: []linkclient.PathResult{{Document: "v1alpha1", Path: "machine.install.disk", State: linkclient.Matches}}})
		}
		return out
	}
	return &n
}

// After each published snapshot the agent reads the intent in its session
// and sends a comparison for each machine; with no intent it compares
// nothing.
func TestTheIntentIsComparedEachPeriod(t *testing.T) {
	link := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 4, Digest: "d"}}
	f := newFixture(t, link)
	comparing(f)
	f.start()
	f.eventually("two periods of comparisons", func() bool { return link.count("report ") >= 4 })
	f.end()
	for _, c := range link.log() {
		if strings.HasPrefix(c, "report ") && field(c, "version") != "4" {
			t.Errorf("a report against another version: %s", c)
		}
	}
	// The order in a period: the snapshot is published, then the intent is
	// read, then each machine is reported.
	log := strings.Join(link.log(), "\n")
	if i, j := strings.Index(log, "send "), strings.Index(log, "intent "); i < 0 || j < i {
		t.Errorf("the intent was read before the first snapshot was published:\n%s", log)
	}

	none := &scripted{has: true}
	g := newFixture(t, none)
	n := comparing(g)
	g.start()
	g.eventually("two reads of no intent", func() bool { return none.count("intent ") >= 2 })
	g.end()
	if *n != 0 || none.count("report ") != 0 {
		t.Errorf("with no intent: %d comparisons, %d reports", *n, none.count("report "))
	}
}

// A hub without the intent calls is asked once per session: the agent
// stops asking until its next session, and its snapshots go on as before.
func TestAHubWithoutTheIntentCallsIsAskedOncePerSession(t *testing.T) {
	link := &scripted{has: true, intentErr: linkclient.ErrUnimplemented}
	f := newFixture(t, link)
	comparing(f)
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
	f.end()
	if got := link.count("intent "); got != 1 {
		t.Errorf("the intent was asked of a hub without it %d times in one session, want 1", got)
	}
	if link.count("report ") != 0 {
		t.Error("a comparison was sent to a hub without the call")
	}
	// The next session asks again.
	f.start()
	f.eventually("a snapshot of the next session", func() bool { return link.count("hello ") >= 2 && link.count("intent ") >= 2 })
	f.end()
}

// Fenced on a read of the intent ends the session as on a chunk: the agent
// says Hello again.
func TestFencedOnTheIntentEndsTheSession(t *testing.T) {
	link := &scripted{has: true, intentErr: linkclient.ErrFenced}
	f := newFixture(t, link)
	comparing(f)
	f.start()
	f.eventually("a new session", func() bool { return link.count("hello ") >= 2 })
	f.end()
}

// The intent changed while the machines were compared: the rest of the
// period's reports are not sent; a refused report is skipped and the next
// one sent.
func TestAChangedIntentStopsThePeriodsReports(t *testing.T) {
	link := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 1, Digest: "d"},
		reportErrs: []error{linkclient.ErrIntentChanged}}
	f := newFixture(t, link)
	comparing(f)
	f.start()
	f.eventually("a second period", func() bool { return link.count("intent ") >= 2 })
	f.end()
	calls := link.log()
	var first []string
	for _, c := range calls {
		if strings.HasPrefix(c, "intent ") && len(first) > 0 {
			break
		}
		if strings.HasPrefix(c, "report ") || strings.HasPrefix(c, "intent ") {
			first = append(first, c)
		}
	}
	if len(first) != 2 {
		t.Errorf("the first period: %v; want the read and one report", first)
	}

	refused := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 1, Digest: "d"},
		reportErrs: []error{linkclient.ErrReportRefused}}
	g := newFixture(t, refused)
	comparing(g)
	g.start()
	g.eventually("both machines tried", func() bool { return refused.count("report ") >= 2 })
	g.end()
	c := strings.Join(refused.log(), "\n")
	if !strings.Contains(c, "machine=10.0.0.2") {
		t.Errorf("a refused report stopped the next: %v", c)
	}
	// The hub is told the refused machine is not compared, so that a
	// report it kept does not stand.
	if !strings.Contains(c, fmt.Sprintf("machine=10.0.0.1 version=1 nc=true why=%d", linkclient.ReportRefused)) {
		t.Errorf("no not-compared report followed a refused one:\n%s", c)
	}
}

// An agent without a comparison never asks for the intent: the agent of
// before this call, as the hub sees it, leaves every machine not compared.
func TestNoComparisonAsksNothing(t *testing.T) {
	link := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 1, Digest: "d"}}
	f := newFixture(t, link)
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 3 })
	f.end()
	if link.count("intent ") != 0 || link.count("report ") != 0 {
		t.Errorf("an agent without a comparison called the intent: %v", link.log())
	}
}

// remembered notes what the agent's memory is told.
type remembered struct{ s *scripted }

func (r remembered) Taken(m string) { r.s.mu.Lock(); r.s.note("taken machine=%s", m); r.s.mu.Unlock() }
func (r remembered) Clear()         { r.s.mu.Lock(); r.s.note("clear"); r.s.mu.Unlock() }

// The memory of the machines is of one session, and of the comparisons the
// hub took: one it refused, or did not take because the intent changed
// meanwhile, moves nothing, or a change made by hand since would be lost.
func TestTheMemoryIsOfComparisonsTheHubTook(t *testing.T) {
	link := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 1, Digest: "d"},
		reportErrs: []error{linkclient.ErrIntentChanged, linkclient.ErrReportRefused}}
	f := newFixture(t, link)
	comparing(f)
	f.agent.cfg.Memory = remembered{link}
	f.start()
	f.eventually("a period whose reports are taken", func() bool { return link.count("taken machine=10.0.0.1") >= 1 })
	f.end()
	var got []string
	for _, c := range link.log() {
		for _, p := range []string{"hello ", "clear", "report ", "taken "} {
			if strings.HasPrefix(c, p) {
				got = append(got, strings.TrimSpace(p+field(c, "machine")))
			}
		}
	}
	want := []string{"hello", "clear", "report 10.0.0.1", // the intent changed
		"report 10.0.0.1", "report 10.0.0.1", // refused, then told not compared
		"report 10.0.0.2", "taken 10.0.0.2",
		"report 10.0.0.1", "taken 10.0.0.1"}
	if len(got) < len(want) || strings.Join(got[:len(want)], ",") != strings.Join(want, ",") {
		t.Errorf("the memory was told\n%v\nwant\n%v", got, want)
	}
}
