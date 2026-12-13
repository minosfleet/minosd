package run

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A term that finds no identity for the hub ends on its own after
// Unidentified and says that it yields, so that the Lease's holder gives
// the Lease to a standby pod: the identity kept cannot be used (the pod
// runs values of before), every enrolment fails, or a stopped agent fails
// to enrol with a new token. A long backoff does not put it off. A term
// that had an identity, also one that lost it again, and a stopped agent
// waiting for a new token keep the Lease.
func TestATermWithoutAnIdentityGivesTheLeaseUp(t *testing.T) {
	refused := linkclient.ErrJoinRefused
	failing := repeat(errors.New("connection refused"), 1000)
	for _, c := range []struct {
		name     string
		link     *scripted
		backoff  time.Duration
		newToken bool
		noToken  bool
		yield    bool
	}{
		{name: "the identity kept cannot be used", link: &scripted{has: true, loadErr: errors.New("not this cluster's identity")}, yield: true},
		{name: "every enrolment fails", link: &scripted{enrolErrs: failing}, yield: true},
		{name: "every enrolment fails, with a long backoff", link: &scripted{enrolErrs: failing}, backoff: time.Hour, yield: true},
		{name: "stopped, then a new token fails to enrol", link: &scripted{enrolErrs: append([]error{refused}, failing...)}, newToken: true, yield: true},
		{name: "an identity is read", link: &scripted{has: true}},
		{name: "an identity is read, then lost", link: &scripted{has: true, laterLoadErr: errors.New("not this cluster's identity"), hellos: []helloAnswer{{err: linkclient.ErrNoIdentity}}}},
		{name: "the join token is refused: stopped, waiting for another", link: &scripted{enrolErrs: []error{refused}}},
		{name: "stopped, then the token file is gone", link: &scripted{enrolErrs: []error{refused}}, noToken: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.link)
			f.agent.cfg.Unidentified = 300 * time.Millisecond
			if c.backoff != 0 {
				f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = c.backoff, c.backoff
			}
			f.start()
			if c.newToken {
				f.eventually("stopped", func() bool { return strings.Contains(f.logs.String(), `"state":"stopped"`) })
				f.newToken()
			}
			if c.noToken {
				f.eventually("stopped", func() bool { return strings.Contains(f.logs.String(), `"state":"stopped"`) })
				if err := os.Remove(f.token); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-f.ended:
				if !c.yield {
					t.Fatalf("the term ended: %s", f.logs.String())
				}
			case <-time.After(2 * time.Second):
				if c.yield {
					t.Fatalf("the term did not end: %s", f.logs.String())
				}
				f.end()
				if f.agent.Yielded() {
					t.Error("Yielded says yes for a term that keeps the Lease")
				}
				return
			}
			if !f.agent.Yielded() || f.agent.Retired() {
				t.Errorf("yielded %v, retired %v", f.agent.Yielded(), f.agent.Retired())
			}
			if n := c.link.count("hello"); n != 0 {
				t.Errorf("%d hellos without an identity", n)
			}
			if !strings.Contains(f.logs.String(), "it gives the Lease up so that another pod of the agent may serve") {
				t.Errorf("the log does not say why: %s", f.logs.String())
			}
			// Nothing to hand over: no session was had.
			if f.agent.HandOver(t.Context()) {
				t.Error("a hand-over was said without a session")
			}
			// A new term forgets it.
			c.link.set(func(s *scripted) { s.has, s.loadErr, s.enrolErrs = true, nil, nil })
			f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = 2*time.Millisecond, 10*time.Millisecond
			f.start()
			f.eventually("a hello in the next term", func() bool { return c.link.count("hello") > 0 })
			if f.agent.Yielded() {
				t.Error("the next term still yields")
			}
		})
	}
}

func repeat(err error, n int) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

// The while without an identity is time waited, not a reading of the
// agent's configurable clock: that clock set forward by hours (as the
// clock fault of the agent's tests does) does not end a term that waited
// a moment.
func TestAClockJumpDoesNotEndATermWithoutAnIdentity(t *testing.T) {
	f := newFixture(t, &scripted{enrolErrs: repeat(errors.New("enrolment failed"), 1000)})
	f.agent.cfg.Unidentified = time.Minute
	var jumped atomic.Bool
	f.agent.now = func() time.Time {
		if jumped.Load() {
			return time.Now().Add(30 * time.Hour)
		}
		return time.Now()
	}
	f.start()
	time.Sleep(100 * time.Millisecond)
	jumped.Store(true)
	select {
	case <-f.ended:
		t.Fatalf("the term ended after a clock jump: %s", f.logs.String())
	case <-time.After(time.Second):
	}
	f.end()
	if f.agent.Yielded() {
		t.Error("Yielded after a clock jump")
	}
}
