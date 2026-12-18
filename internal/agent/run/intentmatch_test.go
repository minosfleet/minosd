package run

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) IntentMatch(_ context.Context, epoch uint64, _ string, version uint64, _ string, outcomes []linkclient.MatchOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var said []string
	for _, o := range outcomes {
		said = append(said, o.Layer+":"+strings.Join(o.Machines, "+"))
	}
	s.note("match epoch=%d version=%d outcomes=%s", epoch, version, strings.Join(said, ","))
	if len(s.matchErrs) > 0 {
		err := s.matchErrs[0]
		s.matchErrs = s.matchErrs[1:]
		return err
	}
	return nil
}

// matching gives the fixture's agent a match that says one layer matches
// the first machine, and records the machines it was asked of.
func matching(f *fixture) *[][]string {
	var asked [][]string
	f.agent.cfg.Match = func(_ context.Context, _ linkclient.Intent, machines []string) []linkclient.MatchOutcome {
		asked = append(asked, append([]string(nil), machines...))
		return []linkclient.MatchOutcome{{Layer: "ly-1", State: linkclient.MatchMatched, Machines: []string{"10.0.0.1"}}}
	}
	return &asked
}

// What the layers' keys match goes to a hub that takes it, before the
// machines are compared, in each period; a hub that does not take it is
// not sent it, and the machines are compared all the same.
func TestTheMatchGoesBeforeTheComparison(t *testing.T) {
	link := &scripted{has: true, intentMatch: true, intentNow: &linkclient.Intent{Patches: "x", Version: 3, Digest: "d"}}
	f := newFixture(t, link)
	comparing(f)
	matching(f)
	f.start()
	f.eventually("two periods", func() bool { return link.count("report ") >= 4 })
	f.end()
	log := link.log()
	periods := periodsOf(log)
	for i, p := range periods {
		// The last period may have been cut by the end.
		if got := strings.Join(p, " "); got != "match report report" && (i < len(periods)-1 || !strings.HasPrefix("match report report", got)) {
			t.Fatalf("a period is %v, not the match then the reports:\n%s", p, strings.Join(log, "\n"))
		}
	}
	if link.count("match ") < 2 || !strings.Contains(strings.Join(log, "\n"), "outcomes=ly-1:10.0.0.1") {
		t.Errorf("the match was not sent in each period:\n%s", strings.Join(log, "\n"))
	}

	old := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 3, Digest: "d"}}
	g := newFixture(t, old)
	comparing(g)
	matching(g)
	g.start()
	g.eventually("two periods", func() bool { return old.count("report ") >= 4 })
	g.end()
	if old.count("match ") != 0 {
		t.Error("the match was sent to a hub whose session does not take it")
	}
}

// The intent changed at the hub while its layers were matched: nothing is
// compared in that period; a refused match does not stop the comparison.
func TestAChangedIntentStopsThePeriodAtTheMatch(t *testing.T) {
	link := &scripted{has: true, intentMatch: true, intentNow: &linkclient.Intent{Patches: "x", Version: 3, Digest: "d"},
		matchErrs: []error{linkclient.ErrIntentChanged, linkclient.ErrReportRefused}}
	f := newFixture(t, link)
	comparing(f)
	matching(f)
	f.start()
	f.eventually("a third match", func() bool { return link.count("match ") >= 3 })
	f.end()
	log := link.log()
	periods := periodsOf(log)
	if len(periods) < 2 || strings.Join(periods[0], " ") != "match" || strings.Join(periods[1], " ") != "match report report" {
		t.Errorf("periods: %v\n%s", periods, strings.Join(log, "\n"))
	}
}

// periodsOf splits a log at each read of the intent, and gives the calls of
// the intent's pass in each: match and report.
func periodsOf(log []string) [][]string {
	var out [][]string
	for _, c := range log {
		switch {
		case strings.HasPrefix(c, "intent "):
			out = append(out, nil)
		case len(out) > 0 && (strings.HasPrefix(c, "match ") || strings.HasPrefix(c, "report ")):
			out[len(out)-1] = append(out[len(out)-1], strings.Fields(c)[0])
		}
	}
	return out
}
