package run

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// waitsSlowly makes the managing agent's poll an hour apart: what comes
// sooner came through a word.
func waitsSlowly(f *fixture) {
	f.agent.cfg.ApplyPoll, f.agent.cfg.ApplyBeat = time.Hour, time.Hour
}

// heldWaits counts the waits the agent made with a mark: the ones the hub
// holds.
func heldWaits(link *scripted) int {
	n := 0
	for _, c := range link.log() {
		if strings.HasPrefix(c, "wait ") && field(c, "mark") != "0" {
			n++
		}
	}
	return n
}

// A word of the hub makes the agent ask for a request at once, though its
// next poll is an hour away; without the word the request is not taken.
func TestAWordAsksForARequestAtOnce(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, applyWaits: true, words: make(chan struct{}),
		intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	waitsSlowly(f)
	f.start()
	f.eventually("the first poll and a held wait", func() bool { return link.count("poll ") == 1 && heldWaits(link) == 1 })
	link.mu.Lock()
	link.offers = append(link.offers, linkclient.ApplyOffer{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest})
	link.mu.Unlock()
	time.Sleep(200 * time.Millisecond)
	if e.count() != 0 || link.count("poll ") != 1 {
		t.Fatalf("a request was taken without a word: %d runs, %d polls", e.count(), link.count("poll "))
	}
	told := time.Now()
	link.words <- struct{}{}
	f.eventually("the run", func() bool { return e.count() == 1 })
	if d := time.Since(told); d > time.Second {
		t.Errorf("the request was taken %s after the word", d)
	}
	f.eventually("the next held wait", func() bool { return heldWaits(link) == 2 })
	close(e.release)
	f.end()
	for _, c := range link.log() {
		if strings.HasPrefix(c, "wait ") && field(c, "epoch") != "1" {
			t.Errorf("a wait outside the session: %s", c)
		}
	}
}

// A word while a run goes makes the agent report it at once: the report's
// answer carries the stop of a cancel, which reaches the run without
// waiting for its next report.
func TestAWordBringsTheStopOfACancelAtOnce(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, applyWaits: true, words: make(chan struct{}),
		intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers:    []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	waitsSlowly(f)
	f.start()
	f.eventually("the worker begun and reported", func() bool {
		for _, p := range link.reports() {
			if len(p.Machines) == 2 && p.Machines[1].State == "applying" {
				return true
			}
		}
		return false
	})
	f.eventually("a held wait", func() bool { return heldWaits(link) >= 1 })
	link.mu.Lock()
	link.stopNow = true
	link.mu.Unlock()
	select {
	case err := <-e.ended:
		t.Fatalf("the run ended without a word: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	told := time.Now()
	link.words <- struct{}{}
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
		if d := time.Since(told); d > time.Second {
			t.Errorf("the stop came %s after the word", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the word did not bring the stop; calls:\n%s", strings.Join(link.log(), "\n"))
	}
	f.end()
}

// A word of a session that is over is dropped; one of the session wakes
// the next apply step.
func TestAWordOfAnotherSessionIsDropped(t *testing.T) {
	f := newFixture(t, &scripted{has: true})
	a := f.agent
	a.session, a.epoch = true, 2
	a.heard(1)
	if a.woken {
		t.Error("a word of an earlier session woke the loop")
	}
	a.session, a.woken = false, false
	a.heard(2)
	if a.woken {
		t.Error("a word without a session woke the loop")
	}
	a.session = true
	a.heard(2)
	if !a.woken {
		t.Error("a word of the session did not wake the loop")
	}
}

// Words that are lost or never come cost nothing but their wait: with
// waits that fail, the agent polls as before, and asks the hub to wait at
// most once a second.
func TestFailingWaitsLeaveThePoll(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, applyWaits: true, waitErr: errors.New("the hub went away"),
		intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	began := time.Now()
	f.eventually("several polls", func() bool { return link.count("poll ") >= 5 })
	time.Sleep(1500 * time.Millisecond)
	waits, took := link.count("wait "), time.Since(began)
	link.mu.Lock()
	link.offers = append(link.offers, linkclient.ApplyOffer{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest})
	link.mu.Unlock()
	f.eventually("the request taken by the poll", func() bool { return e.count() == 1 })
	close(e.release)
	f.end()
	if limit := int(took/applyWaitGap) + 1; waits < 1 || waits > limit {
		t.Errorf("%d waits in %s; want between 1 and %d", waits, took, limit)
	}
}

// A hub that does not say it takes waits (an older one) is never asked to
// wait, and one that answers "unimplemented" is asked once in a session:
// the agent polls as before either way.
func TestAHubWithoutWaitsIsPolled(t *testing.T) {
	for _, tc := range []struct {
		name      string
		says      bool
		err       error
		wantWaits int
	}{
		{"the session does not say it", false, nil, 0},
		{"the hub has no such call", true, linkclient.ErrUnimplemented, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, applyWaits: tc.says, waitErr: tc.err}
			f := newFixture(t, link)
			managing(f, newEngine())
			f.start()
			f.eventually("several polls", func() bool { return link.count("poll ") >= 10 })
			f.end()
			if got := link.count("wait "); got != tc.wantWaits {
				t.Errorf("%d waits; want %d", got, tc.wantWaits)
			}
		})
	}
}

// An agent that observes waits for nothing, also of a hub that takes
// waits.
func TestAnAgentThatObservesDoesNotWait(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, applyWaits: true, words: make(chan struct{})}
	f := newFixture(t, link)
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
	f.end()
	if n := link.count("wait "); n != 0 {
		t.Errorf("an agent that observes waited %d times", n)
	}
}

// fencedWaits is a scripted link whose waits in the epochs listed answer
// an error.
type fencedWaits struct {
	*scripted
	errs map[uint64]error
}

func (f fencedWaits) ApplyWait(ctx context.Context, epoch uint64, stream string, mark uint64) (bool, uint64, error) {
	if err := f.errs[epoch]; err != nil {
		f.scripted.mu.Lock()
		f.scripted.note("wait epoch=%d stream=%s mark=%d", epoch, stream, mark)
		f.scripted.mu.Unlock()
		return false, 0, err
	}
	return f.scripted.ApplyWait(ctx, epoch, stream, mark)
}

// waitsIn counts the waits made in a session.
func waitsIn(link *scripted, epoch string) int {
	n := 0
	for _, c := range link.log() {
		if strings.HasPrefix(c, "wait ") && field(c, "epoch") == epoch {
			n++
		}
	}
	return n
}

// A wait answered Fenced, or with an answer final for the certificate,
// ends the waiter for its session, which waits no more; the next session
// starts a waiter of its own.
func TestTheWaiterEndsWithItsSessionAndStartsInTheNext(t *testing.T) {
	for _, refusal := range []error{linkclient.ErrFenced, linkclient.ErrRevoked} {
		t.Run(refusal.Error(), func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, applyWaits: true, words: make(chan struct{})}
			f := newFixture(t, link)
			f.agent.cfg.Link = fencedWaits{link, map[uint64]error{1: refusal}}
			managing(f, newEngine())
			f.start()
			f.eventually("the wait of the first session", func() bool { return waitsIn(link, "1") == 1 })
			time.Sleep(1500 * time.Millisecond)
			if n := waitsIn(link, "1"); n != 1 {
				t.Errorf("%d waits in the first session after its refusal; want 1", n)
			}
			// The next session: a snapshot answered Fenced ends the first.
			link.mu.Lock()
			link.sendErr = linkclient.ErrFenced
			link.mu.Unlock()
			f.eventually("a second session", func() bool { return link.count("hello ") >= 2 })
			link.mu.Lock()
			link.sendErr = nil
			link.mu.Unlock()
			f.eventually("a held wait of a later session", func() bool {
				for _, c := range link.log() {
					if strings.HasPrefix(c, "wait ") && field(c, "epoch") != "1" && field(c, "mark") != "0" {
						return true
					}
				}
				return false
			})
			f.end()
		})
	}
}
