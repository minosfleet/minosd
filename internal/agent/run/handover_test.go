package run

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// handOvers returns the hand-overs the link was asked for.
func handOvers(link *scripted) []string {
	var got []string
	for _, call := range link.log() {
		if strings.HasPrefix(call, "handover") {
			got = append(got, call)
		}
	}
	return got
}

// A pod that gives up the Lease without a goodbye ends its session with one
// hand-over, in the session it holds (its epoch and its stream), sends no
// goodbye, and never sends the hand-over again.
func TestAPodThatGivesUpTheLeaseHandsItsSessionOver(t *testing.T) {
	d := &deployments{get: ownDeployment(false)}
	f, link := reporting(t, d)
	ended, cancel := context.WithCancel(context.Background())
	cancel() // the pod is told to end: its context is done already
	// The Deployment stays: no goodbye, so the term hands over.
	if f.agent.Goodbye(ended) {
		t.Fatal("a goodbye was taken while the Deployment stays")
	}
	if !f.agent.HandOver(ended) {
		t.Error("a hand-over the hub took was reported as not taken")
	}
	got := handOvers(link)
	if len(got) != 1 {
		t.Fatalf("%d hand-overs were sent, want one: %v", len(got), link.log())
	}
	var hello string
	for _, call := range link.log() {
		if strings.HasPrefix(call, "hello") {
			hello = call
		}
	}
	if field(got[0], "stream") != field(hello, "stream") || field(got[0], "epoch") != "1" {
		t.Errorf("the hand-over %q is not of the session of %q (epoch 1)", got[0], hello)
	}
	if n := link.count("leave"); n != 0 {
		t.Errorf("a hand-over sent %d goodbyes", n)
	}
	if f.agent.HandOver(ended) || len(handOvers(link)) != 1 {
		t.Errorf("a second HandOver sent another: %v", handOvers(link))
	}
	if !strings.Contains(f.logs.String(), "ended its session at the hub") {
		t.Errorf("the log does not say that the session was handed over:\n%s", f.logs)
	}
}

// A goodbye the hub took ended the session already: nothing to hand over.
// An agent without a session, or stopped by a final answer, sends nothing.
func TestNoHandOverWithoutASession(t *testing.T) {
	d := &deployments{get: ownDeployment(true)}
	f, link := reporting(t, d)
	if !f.agent.Goodbye(context.Background()) {
		t.Fatal("the goodbye was not taken")
	}
	if f.agent.HandOver(context.Background()) || len(handOvers(link)) != 0 {
		t.Errorf("a hand-over followed a goodbye the hub took: %v", link.log())
	}

	link = &scripted{has: true}
	f = newFixture(t, link)
	if f.agent.HandOver(context.Background()) || len(handOvers(link)) != 0 {
		t.Error("an agent that never had a session handed one over")
	}

	f, link = reporting(t, &deployments{get: ownDeployment(false)})
	f.agent.stopped = "revoked"
	if f.agent.HandOver(context.Background()) || len(handOvers(link)) != 0 {
		t.Error("a stopped agent handed its session over")
	}
}

// A hand-over that is refused, not answered or not known to the hub is not
// sent again, never holds the pod's end past HandOverTimeout, and says
// what follows. An older hub answers that it has no such call.
func TestAHandOverIsBoundedAndNotRetried(t *testing.T) {
	for _, c := range []struct {
		name    string
		set     func(s *scripted)
		say     string
		atLeast time.Duration
	}{
		{"the hub has no such call", func(s *scripted) { s.handOverErr = linkclient.ErrUnimplemented }, "the hub does not take a hand-over", 0},
		{"the session is not the hub's active one", func(s *scripted) { s.handOverErr = linkclient.ErrFenced }, "the hand-over was not taken", 0},
		{"the hub does not answer", func(s *scripted) { s.handOverHangs = true }, "the hand-over was not taken", time.Second},
		{"the call fails", func(s *scripted) { s.handOverErr = errors.New("linkclient: hand-over failed: unavailable") }, "the hand-over was not taken", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, link := reporting(t, &deployments{get: ownDeployment(false)})
			link.set(c.set)
			started := time.Now()
			if f.agent.HandOver(context.Background()) {
				t.Error("a hand-over that was not taken was reported as taken")
			}
			// The bound is written out: two seconds, whatever the
			// constant says.
			took := time.Since(started)
			if took > 2*time.Second+200*time.Millisecond {
				t.Errorf("the hand-over took %s, above its bound of 2 s", took)
			}
			if took < c.atLeast {
				t.Errorf("the hand-over gave up after %s: the bound was not what ended it", took)
			}
			f.agent.HandOver(context.Background())
			if n := len(handOvers(link)); n != 1 {
				t.Errorf("%d hand-overs were sent, want one", n)
			}
			if !strings.Contains(f.logs.String(), c.say) {
				t.Errorf("the log does not say %q:\n%s", c.say, f.logs)
			}
		})
	}
}
