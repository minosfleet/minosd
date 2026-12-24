package link

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The agent's calls of a run, an apply's and an upgrade's, with the hub's
// store failing at every step of each: the request given in a poll, a
// report that the run goes on, its end, and the run taken over by the
// session of an agent that started again. A failed call is answered
// "unavailable", which the agent asks again after. It is never told to
// stop, that it is fenced or that its request is unknown: each would end a
// run in the middle of a cluster for a fault of the hub's disk. The store
// is as it was, and the same call with no fault then does its work.
func TestTheCallsOfARunUnderEveryStoreFault(t *testing.T) {
	const manage = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE
	type ready struct {
		// call makes the call and says what is wrong with an answer that
		// is no error; state is the request's state in the store.
		call  func() (string, error)
		state func() string
	}
	applying := func(s *stand, given bool) (agent, uint64) {
		s.withApply(0)
		a, _ := s.joined("cl-1", "s1")
		s.machine("cl-1", upCP)
		s.machine("cl-1", upWorker)
		s.request("cl-1", reqA)
		e := s.helloMode(a.id, "s1", manage).GetEpoch()
		if given {
			if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetChosen() == nil {
				s.t.Fatalf("the apply was not given: %v, %v", resp, err)
			}
		}
		return a, e
	}
	upgrading := func(s *stand, given bool) (agent, uint64) {
		s.withUpgrades()
		a, _ := s.joined("cl-1", "s1")
		s.upgradeCluster("cl-1")
		e := s.helloUpgrades(a.id, "s1", manage, true).GetEpoch()
		s.upgradeRequest("cl-1", upA, 0, nil)
		if given {
			if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
				s.t.Fatalf("the upgrade was not given: %v, %v", resp, err)
			}
		}
		return a, e
	}
	applyIs := func(s *stand) func() string { return func() string { return s.applyRow(reqA).State } }
	upgradeIs := func(s *stand) func() string { return func() string { return s.upgradeRow(upA).State } }
	// A run whose agent started again: its session is new, and the poll
	// moves the request to it with the last step of each machine.
	session := func(state string, epoch sql.NullInt64, e2 uint64) string {
		if epoch.Int64 == int64(e2) {
			return state + " in the new session"
		}
		return state + " in the session before"
	}
	doneStep := func(m string, cp bool) *linkv1alpha1.UpgradeMachineStep {
		st := upStep(m, cp, "done")
		st.InstalledDigest = upDigest
		return st
	}
	for _, tc := range []struct {
		name     string
		prepare  func(s *stand) ready
		from, to string
	}{
		{"an apply is given", func(s *stand) ready {
			a, e := applying(s, false)
			return ready{func() (string, error) {
				resp, _, err := s.poll(a.id, e, "s1")
				return wrong(resp.GetChosen() == nil, "no apply in it"), err
			}, applyIs(s)}
		}, "pending", "sent"},
		{"an apply goes on", func(s *stand) ready {
			a, e := applying(s, true)
			return ready{func() (string, error) {
				resp, _, err := s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep(upCP, true, "applying", "")))
				return wrong(resp.GetTaken() == nil || resp.GetTaken().GetStop(), "not taken, or stop"), err
			}, applyIs(s)}
		}, "sent", "running"},
		{"an apply ends", func(s *stand) ready {
			a, e := applying(s, true)
			return ready{func() (string, error) {
				resp, _, err := s.progress(a.id, progressOf(e, "s1", reqA, true, machineStep(upCP, true, "confirmed", ""), machineStep(upWorker, false, "confirmed", "")))
				return wrong(resp.GetTaken() == nil, "not taken"), err
			}, applyIs(s)}
		}, "sent", "done"},
		{"an apply is taken over", func(s *stand) ready {
			a, e := applying(s, true)
			if _, _, err := s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep(upCP, true, "confirmed", ""), machineStep(upWorker, false, "applying", ""))); err != nil {
				s.t.Fatal(err)
			}
			e2 := s.helloMode(a.id, "s1", manage).GetEpoch()
			s.advance(apiserver.UpgradeTakeoverQuiet)
			return ready{func() (string, error) {
				resp, err := s.server.applyPoll(context.Background(), a.id, &linkv1alpha1.ApplyPollRequest{Epoch: e2, Stream: "s1", TakesTakeover: true}, "test")
				o := resp.GetChosen()
				return wrong(!o.GetTakeover() || len(o.GetLast()) != 2, "no takeover with both machines' last steps"), err
			}, func() string { r := s.applyRow(reqA); return session(r.State, r.SentEpoch, e2) }}
		}, "running in the session before", "running in the new session"},
		{"an upgrade is taken over", func(s *stand) ready {
			a, e := upgrading(s, true)
			if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "done"), s.startedStep(upWorker, false, "rebooting"))); err != nil {
				s.t.Fatal(err)
			}
			e2 := s.helloUpgrades(a.id, "s1", manage, true).GetEpoch()
			s.advance(apiserver.UpgradeTakeoverQuiet)
			return ready{func() (string, error) {
				resp, _, err := s.poll(a.id, e2, "s1")
				o := resp.GetUpgrade()
				return wrong(!o.GetTakeover() || len(o.GetLast()) != 2, "no takeover with both machines' last steps"), err
			}, func() string { r := s.upgradeRow(upA); return session(r.State, r.SentEpoch, e2) }}
		}, "running in the session before", "running in the new session"},
		{"an upgrade is given", func(s *stand) ready {
			a, e := upgrading(s, false)
			return ready{func() (string, error) {
				resp, _, err := s.poll(a.id, e, "s1")
				return wrong(resp.GetUpgrade().GetRequest() != upA, "no upgrade in it"), err
			}, upgradeIs(s)}
		}, "pending", "sent"},
		{"an upgrade goes on", func(s *stand) ready {
			a, e := upgrading(s, true)
			return ready{func() (string, error) {
				resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"), upStep(upWorker, false, "pending")))
				return wrong(resp.GetTaken() == nil || resp.GetTaken().GetStop(), "not taken, or stop"), err
			}, upgradeIs(s)}
		}, "sent", "running"},
		{"an upgrade ends", func(s *stand) ready {
			a, e := upgrading(s, true)
			return ready{func() (string, error) {
				resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "", doneStep(upCP, true), doneStep(upWorker, false)))
				return wrong(resp.GetTaken() == nil, "not taken"), err
			}, upgradeIs(s)}
		}, "sent", "done"},
	} {
		for _, class := range faultstore.Classes {
			t.Run(tc.name+"/"+class.String(), func(t *testing.T) {
				s, fs, _ := faultyStand(t, false)
				r := tc.prepare(s)
				if st := r.state(); st != tc.from {
					t.Fatalf("before the call the request is %s, want %s", st, tc.from)
				}
				before := s.dump()
				bad := ""
				steps := sweep(t, fs, class, func() (err error) {
					bad, err = r.call()
					return err
				}, func(step faultstore.Step, err error) {
					what := fmt.Sprintf("the fault at step %d (%s)", step.N, step.Point)
					var cerr *connect.Error
					if !errors.As(err, &cerr) || cerr.Code() != connect.CodeUnavailable || refusalOf(err) != RefusedUnavailable {
						t.Errorf("%s: %v; want the hub's unavailable", what, err)
					} else if cerr.Meta().Get(ApplyStopHeader) != "" || cerr.Meta().Get(UpgradeStopHeader) != "" {
						t.Errorf("%s: the agent is told to stop its run", what)
					}
					sameDump(t, what, before, s.dump())
				})
				if bad != "" {
					t.Errorf("the call after the sweep: %s", bad)
				}
				if st := r.state(); st != tc.to {
					t.Errorf("after the sweep the request is %s, want %s", st, tc.to)
				}
				t.Logf("%d steps of the store", steps)
			})
		}
	}
}

// wrong is what is wrong with an answer, or "" for nothing.
func wrong(is bool, what string) string {
	if is {
		return what
	}
	return ""
}
