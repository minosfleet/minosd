package run

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A term that finds no identity for the hub ends on its own after
// Unidentified and says that it yields, so that the Lease's holder gives
// the Lease to a standby pod: the identity kept cannot be used (the pod
// runs values of before), or every enrolment fails. A term that had an
// identity, and a stopped agent, keep the Lease.
func TestATermWithoutAnIdentityGivesTheLeaseUp(t *testing.T) {
	for _, c := range []struct {
		name  string
		link  *scripted
		yield bool
	}{
		{name: "the identity kept cannot be used", link: &scripted{has: true, loadErr: errors.New("not this cluster's identity")}, yield: true},
		{name: "every enrolment fails", link: &scripted{enrolErrs: repeat(errors.New("connection refused"), 1000)}, yield: true},
		{name: "an identity is read", link: &scripted{has: true}},
		{name: "the join token is refused: stopped", link: &scripted{enrolErrs: []error{linkclient.ErrJoinRefused}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.link)
			f.agent.cfg.Unidentified = 100 * time.Millisecond
			f.start()
			select {
			case <-f.ended:
				if !c.yield {
					t.Fatalf("the term ended: %s", f.logs.String())
				}
			case <-time.After(time.Second):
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
