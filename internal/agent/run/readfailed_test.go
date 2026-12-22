package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) ReadFailed(_ context.Context, epoch uint64, stream string, reason linkclient.ReadFailure) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("readfailed epoch=%d reason=%s", epoch, reason)
	if len(s.readFailErrs) > 0 {
		err := s.readFailErrs[0]
		s.readFailErrs = s.readFailErrs[1:]
		return err
	}
	return nil
}

// failing makes the fixture's reads fail with what the returned setter
// gives (nil reads the cluster).
func failing(f *fixture, first error) func(error) {
	var (
		mu  sync.Mutex
		now = first
	)
	f.agent.cfg.Collect = func(context.Context) (observe.Snapshot, error) {
		f.mu.Lock()
		f.collects++
		f.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		if now != nil {
			return observe.Snapshot{}, now
		}
		return observe.Snapshot{KeyGen: "k1"}, nil
	}
	return func(err error) {
		mu.Lock()
		now = err
		mu.Unlock()
	}
}

// Each failure of a read is told by its word, never by its text; a read
// that succeeds is sent as a snapshot, and the next failure is told again
// at once.
func TestABlindAgentSaysWhy(t *testing.T) {
	link := &scripted{has: true, readFailures: true}
	f := newFixture(t, link)
	set := failing(f, fmt.Errorf("observe: secret detail 10.9.9.9: %w", observe.ErrNoMachines))
	f.start()
	f.eventually("the word", func() bool { return link.count("readfailed ") >= 1 })
	set(nil)
	f.eventually("a snapshot", func() bool { return link.count("send ") >= 1 })
	set(fmt.Errorf("%w: dial tcp: refused", observe.ErrTalosUnreachable))
	f.eventually("the second word", func() bool { return link.count("readfailed epoch=1 reason=talosUnreachable") >= 1 })
	set(observe.ErrNoDigestKey)
	f.eventually("the third word", func() bool { return link.count("readfailed epoch=1 reason=noDigestKey") >= 1 })
	set(errors.New("observe: anything else"))
	f.eventually("the fourth word", func() bool { return link.count("readfailed epoch=1 reason=readFailed") >= 1 })
	set(fmt.Errorf("%w: %w", observe.ErrNoMachines, &observe.SightFailure{Discovery: "none", APIServers: "missing", Nodes: "forbidden"}))
	f.eventually("the fifth word, no machine and no API server's address", func() bool {
		return link.count("readfailed epoch=1 reason=noAPIServerAddresses") >= 1
	})
	f.end()
	log := strings.Join(link.log(), "\n")
	if !strings.Contains(log, "readfailed epoch=1 reason=noMachinesListed") {
		t.Errorf("the first failure was not told as noMachinesListed:\n%s", log)
	}
	if i, j := strings.Index(log, "readfailed epoch=1 reason=noMachinesListed"), strings.Index(log, "send "); j < i {
		t.Errorf("a snapshot was sent before the first word:\n%s", log)
	}
}

// While reads keep failing for one reason, the word is said once a period,
// not at every read.
func TestABlindAgentSaysItOnceAPeriod(t *testing.T) {
	link := &scripted{has: true, readFailures: true}
	f := newFixture(t, link)
	f.agent.cfg.Period = time.Hour
	failing(f, observe.ErrNoMachines)
	f.start()
	f.eventually("reads", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.collects >= 6
	})
	f.end()
	if n := link.count("readfailed "); n != 1 {
		t.Errorf("the word was said %d times in a period, want once:\n%s", n, strings.Join(link.log(), "\n"))
	}
}

// A hub that does not say it takes the word is never told it; one that
// answers "unimplemented" is not told it again in the session.
func TestABlindAgentTellsOnlyAHubThatTakesIt(t *testing.T) {
	t.Run("not said", func(t *testing.T) {
		link := &scripted{has: true}
		f := newFixture(t, link)
		failing(f, observe.ErrNoMachines)
		f.start()
		f.eventually("reads", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.collects >= 4 })
		f.end()
		if n := link.count("readfailed "); n != 0 {
			t.Errorf("a hub that does not take the word was told it %d times", n)
		}
	})
	t.Run("unimplemented", func(t *testing.T) {
		link := &scripted{has: true, readFailures: true, readFailErrs: []error{linkclient.ErrUnimplemented}}
		f := newFixture(t, link)
		set := failing(f, observe.ErrNoMachines)
		f.start()
		f.eventually("the word", func() bool { return link.count("readfailed ") >= 1 })
		// Another reason would be said at once to a hub that takes it.
		set(observe.ErrNoDigestKey)
		f.eventually("reads", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.collects >= 8 })
		f.end()
		if n := link.count("readfailed "); n != 1 {
			t.Errorf("a hub that answered unimplemented was told the word %d times", n)
		}
	})
}

// A word answered Fenced ends the session: the agent says Hello again and
// tells the new session.
func TestABlindAgentFencedSaysHelloAgain(t *testing.T) {
	link := &scripted{has: true, readFailures: true, readFailErrs: []error{linkclient.ErrFenced}}
	f := newFixture(t, link)
	failing(f, observe.ErrNoMachines)
	f.start()
	f.eventually("the word in the next session", func() bool { return link.count("readfailed epoch=2 ") >= 1 })
	f.end()
	if n := link.count("hello "); n < 2 {
		t.Errorf("after Fenced the agent said Hello %d times", n)
	}
}

// While reads keep failing, the word is said every period even when the
// backoff of the reads has grown past it: the hub hears the agent within
// its silence, never only once in a backoff.
func TestABlindAgentSaysItEveryPeriodWhateverTheBackoff(t *testing.T) {
	link := &scripted{has: true, readFailures: true}
	f := newFixture(t, link)
	f.agent.cfg.Period = 50 * time.Millisecond
	f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = 10*time.Second, 10*time.Second
	failing(f, observe.ErrNoMachines)
	f.start()
	f.eventually("words a period apart", func() bool { return link.count("readfailed ") >= 4 })
	f.end()
}

// A hub older than the word noAPIServerAddresses refuses it as a request:
// it is told noMachinesListed at once instead.
func TestAnOlderHubIsToldTheWordItKnows(t *testing.T) {
	link := &scripted{has: true, readFailures: true, readFailErrs: []error{linkclient.ErrRequest}}
	f := newFixture(t, link)
	failing(f, fmt.Errorf("%w: %w", observe.ErrNoMachines, &observe.SightFailure{Discovery: "none", APIServers: "missing", Nodes: "listed", Roles: "unconfirmed"}))
	f.start()
	f.eventually("the known word", func() bool { return link.count("readfailed epoch=1 reason=noMachinesListed") >= 1 })
	f.end()
	log := strings.Join(link.log(), "\n")
	if i, j := strings.Index(log, "reason=noAPIServerAddresses"), strings.Index(log, "reason=noMachinesListed"); i < 0 || j < i {
		t.Errorf("the new word was not tried first:\n%s", log)
	}
}

// A cluster that is read well and whose snapshot does not reach the hub's
// view, refused for its size or never sent because one object is larger
// than a chunk, is told by the word, once a period and not at every try:
// a hub told nothing would show an agent that talks to it as offline.
func TestAnAgentWhoseSnapshotCannotBeTakenSaysSo(t *testing.T) {
	big := observe.Object{Machine: "10.0.0.9", Kind: "config/v1alpha1"}
	for i := range 12000 {
		big.Fields = append(big.Fields, observe.Field{Path: fmt.Sprintf("machine.network.extraHostEntries[%05d].aliases[0]", i),
			Value: observe.Value{Kind: observe.KindDigest, KeyGen: "k1"}})
	}
	for name, tc := range map[string]struct {
		refusal error
		reads   observe.Snapshot
	}{
		"the hub refuses its size":            {refusal: linkclient.ErrSnapshotTooLarge},
		"the hub refuses what it holds":       {refusal: linkclient.ErrReportRefused},
		"one object is larger than one chunk": {reads: observe.Snapshot{KeyGen: "k1", Objects: []observe.Object{big}}},
	} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, readFailures: true}
			for range 1000 {
				if tc.refusal != nil {
					link.sends = append(link.sends, sendAnswer{next: 1, err: tc.refusal})
				}
			}
			f := newFixture(t, link)
			f.agent.cfg.Period = time.Hour
			if tc.refusal == nil {
				f.reads = tc.reads
			}
			f.start()
			f.eventually("reads", func() bool { return f.collected() >= 6 })
			f.end()
			if n := link.count("readfailed epoch=1 reason=readFailed"); n != 1 {
				t.Errorf("after %d reads and %d snapshots that were not taken the hub was told %d times that the cluster is not shown, want once a period", f.collected(), link.count("send "), n)
			}
		})
	}
}

// A snapshot the hub took ends a failure. A read can be owed before its
// period (a machine of an apply ended): when it fails as the one before the
// snapshot did, the hub is told at once and not a period later, for the
// snapshot took the word out of its view.
func TestASnapshotTakenEndsAFailure(t *testing.T) {
	link := &scripted{has: true, readFailures: true}
	f := newFixture(t, link)
	f.agent.cfg.Period = time.Hour
	set := failing(f, observe.ErrNoMachines)
	a := f.agent
	a.session, a.epoch, a.readFailures = true, 1, true
	read := func() {
		a.owed = true
		a.snapshot(context.Background())
	}
	read()
	set(nil)
	read()
	if link.count("readfailed ") != 1 || a.Status().Published != 1 {
		t.Fatalf("before the second failure: %s", strings.Join(link.log(), "\n"))
	}
	set(observe.ErrNoMachines)
	read()
	read()
	if n := link.count("readfailed "); n != 2 {
		t.Errorf("the word was said %d times, want once before the snapshot and once after it:\n%s", n, strings.Join(link.log(), "\n"))
	}
}
