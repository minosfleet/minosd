package apiserver

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A person's calls about a run, an apply's and an upgrade's, with the hub's
// store failing at every step of each: the request made, called off, paused,
// resumed from its pause, also with a held pod to delete, a held pod deleted
// during the wait, and run on without pauses. A failed call ends in an error, never in an
// answer about the cluster ("not managed", "nothing to resume"), which the
// caller would take for the truth. The store is as it was, no agent is
// woken for a request that is not there, and the same call with no fault
// then does its work once.
func TestTheCallsAboutARunUnderEveryStoreFault(t *testing.T) {
	ctx := context.Background()
	type ready struct {
		s     *Server
		path  string
		call  func() (string, error) // the answer's Go type
		state func() string          // the cluster's requests and their states
	}
	states := func(db store.Store) func() string {
		return func() string {
			var out []string
			if err := db.Read(ctx, func(q store.Queries) error {
				applies, err := q.ListApplyRequests(ctx, "cl-1")
				if err != nil {
					return err
				}
				for _, r := range applies {
					out = append(out, fmt.Sprintf("apply %s canceled=%v", r.State, r.CancelRequested))
				}
				upgrades, err := q.ListUpgradeRequests(ctx, "cl-1")
				if err != nil {
					return err
				}
				for _, r := range upgrades {
					line := fmt.Sprintf("upgrade %s canceled=%v resume=%v", r.State, r.CancelRequested, r.ResumeAsked)
					if r.PauseAfterEachStep {
						line += " in steps"
					}
					if r.WithoutPauses {
						line += " without pauses"
					}
					out = append(out, line)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return strings.Join(out, ", ")
		}
	}
	// on is a hub on which before made what the call needs.
	on := func(t *testing.T, call func(f *upFixture, id string) (any, error), before func(f *upFixture) string) ready {
		f := newUpFixture(t)
		id := ""
		if before != nil {
			id = before(f)
		}
		return ready{f.s, f.path, func() (string, error) {
			resp, err := call(f, id)
			return fmt.Sprintf("%T", resp), err
		}, states(f.db)}
	}
	// given makes a request, gives it to the agent and has it report phase.
	given := func(phase linkv1alpha1.UpgradePhase) func(f *upFixture) string {
		return func(f *upFixture) string {
			resp, err := f.s.CreateUpgradeRequest(ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
				Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7", PauseAfterFirstWorker: ptr(true)}})
			made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
			if err != nil || !ok {
				f.t.Fatalf("no upgrade: %T, %v", resp, err)
			}
			id := made.Body.Id
			f.write(func(q store.Queries) error {
				_, _, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
				return err
			})
			f.write(func(q store.Queries) error {
				_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: id, Phase: phase,
					Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "pending", FromVersion: "v1.14.5"}}}, f.clock)
				return err
			})
			return id
		}
	}
	applyNow := func(f *upFixture) (any, error) {
		return f.s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	}
	configured := func(f *upFixture) string {
		f.write(func(q store.Queries) error {
			// The fixture's machine says no Talos version; the seeded one does.
			if _, err := q.DeleteMachine(ctx, MachineID("cl-1", "10.5.0.2")); err != nil {
				return err
			}
			return seedSettings(ctx, q, "cl-1", updText, 1, f.clock, "10.5.0.2")
		})
		return ""
	}
	applying := func(f *upFixture) string {
		configured(f)
		resp, err := applyNow(f)
		made, ok := resp.(server.CreateApplyRequest201JSONResponse)
		if err != nil || !ok {
			f.t.Fatalf("no apply: %T, %v", resp, err)
		}
		f.write(func(q store.Queries) error {
			_, _, err := (&ApplyLink{}).Offer(ctx, q, "cl-1", f.epoch, f.clock)
			return err
		})
		return made.Body.Id
	}
	// held is a run whose drain a budget holds, waiting or paused for it,
	// and a call that deletes the held pod past the budget. The state says
	// what is kept of deletions.
	held := func(t *testing.T, paused bool, call func(f *heldFixture) (any, error)) ready {
		f := newHeldFixture(t, true)
		if paused {
			if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
				t.Fatal(err)
			}
		} else {
			f.wait(true, nil, heldPod())
		}
		state := states(f.db)
		return ready{f.s, f.path, func() (string, error) {
			resp, err := call(f)
			return fmt.Sprintf("%T", resp), err
		}, func() string {
			n := 0
			if v := f.view(); v.PodDeletions != nil {
				n = len(*v.PodDeletions)
			}
			return fmt.Sprintf("%s, %d pods to delete, %d audited", state(), n, f.podEntries())
		}}
	}
	for _, tc := range []struct {
		name     string
		prepare  func(t *testing.T) ready
		answer   string
		from, to string
		quiet    bool // the agent is told in the reply to its report, and is not woken
	}{
		{"an apply is asked for", func(t *testing.T) ready {
			return on(t, func(f *upFixture, _ string) (any, error) { return applyNow(f) }, configured)
		}, "server.CreateApplyRequest201JSONResponse", "", "apply pending canceled=false", false},
		{"an apply is called off", func(t *testing.T) ready {
			return on(t, func(f *upFixture, id string) (any, error) {
				return f.s.CancelApplyRequest(ctx, server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: id})
			}, applying)
		}, "server.CancelApplyRequest200JSONResponse", "apply sent canceled=false", "apply sent canceled=true", false},
		{"an upgrade is asked for", func(t *testing.T) ready {
			return on(t, func(f *upFixture, _ string) (any, error) { return f.create() }, nil)
		}, "server.CreateUpgradeRequest201JSONResponse", "", "upgrade pending canceled=false resume=false", false},
		{"an upgrade is called off", func(t *testing.T) ready {
			return on(t, func(f *upFixture, id string) (any, error) {
				return f.s.CancelUpgradeRequest(ctx, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: id})
			}, given(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING))
		}, "server.CancelUpgradeRequest200JSONResponse", "upgrade running canceled=false resume=false", "upgrade running canceled=true resume=false", false},
		{"an upgrade is resumed", func(t *testing.T) ready {
			return on(t, func(f *upFixture, id string) (any, error) {
				return f.s.ResumeUpgradeRequest(ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: id})
			}, given(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED))
		}, "server.ResumeUpgradeRequest200JSONResponse", "upgrade paused canceled=false resume=false", "upgrade running canceled=false resume=true", false},
		{"an upgrade is resumed with a held pod to delete", func(t *testing.T) ready {
			return held(t, true, func(f *heldFixture) (any, error) {
				return f.s.ResumeUpgradeRequest(asOperator(ctx), server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id,
					Body: &server.ResumeUpgradeRequestJSONRequestBody{DeletePods: &[]server.PodPick{istiodPick}}})
			})
		}, "server.ResumeUpgradeRequest200JSONResponse", "upgrade paused canceled=false resume=false, 0 pods to delete, 0 audited",
			"upgrade running canceled=false resume=true, 1 pods to delete, 1 audited", false},
		{"a held pod is deleted during the wait", func(t *testing.T) ready {
			return held(t, false, func(f *heldFixture) (any, error) {
				return f.s.DeleteHeldPods(asOperator(ctx), server.DeleteHeldPodsRequestObject{ClusterId: "cl-1", Id: f.id,
					Body: &server.DeleteHeldPodsJSONRequestBody{Pods: []server.PodPick{istiodPick}}})
			})
		}, "server.DeleteHeldPods200JSONResponse", "upgrade running canceled=false resume=false, 0 pods to delete, 0 audited",
			"upgrade running canceled=false resume=false, 1 pods to delete, 1 audited", false},
		{"a paused upgrade runs on without pauses", func(t *testing.T) ready {
			return on(t, func(f *upFixture, id string) (any, error) {
				return f.s.RunUpgradeRequestWithoutPauses(ctx, server.RunUpgradeRequestWithoutPausesRequestObject{ClusterId: "cl-1", Id: id})
			}, given(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED))
		}, "server.RunUpgradeRequestWithoutPauses200JSONResponse", "upgrade paused canceled=false resume=false", "upgrade running canceled=false resume=true without pauses", false},
		{"a running upgrade is to pause", func(t *testing.T) ready {
			return on(t, func(f *upFixture, id string) (any, error) {
				return f.s.PauseUpgradeRequest(ctx, server.PauseUpgradeRequestRequestObject{ClusterId: "cl-1", Id: id})
			}, func(f *upFixture) string {
				f.steps = true
				f.hello(true)
				return given(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING)(f)
			})
		}, "server.PauseUpgradeRequest200JSONResponse", "upgrade running canceled=false resume=false", "upgrade running canceled=false resume=false in steps", true},
	} {
		for _, class := range faultstore.Classes {
			t.Run(tc.name+"/"+class.String(), func(t *testing.T) {
				r := tc.prepare(t)
				woken := 0
				r.s.applyWord = func(string) { woken++ }
				fs := faultstore.Wrap(r.s.store)
				r.s.store = fs
				if st := r.state(); st != tc.from {
					t.Fatalf("before the call: %q, want %q", st, tc.from)
				}
				before := dumpOf(t, r.path)
				for n := 1; ; n++ {
					if n > 500 {
						t.Fatal("the sweep did not end")
					}
					if err := fs.Arm(n, class); err != nil {
						t.Fatal(err)
					}
					answer, err := r.call()
					step, fired := fs.Fired()
					fs.Disarm()
					if !fired {
						if err != nil || answer != tc.answer {
							t.Fatalf("with no fault: %s, %v; want %s", answer, err, tc.answer)
						}
						if n < 4 {
							t.Fatalf("the call took %d steps of the store: the sweep sees nothing", n-1)
						}
						t.Logf("%d steps of the store", n-1)
						break
					}
					what := fmt.Sprintf("the fault at step %d (%s)", step.N, step.Point)
					if err == nil {
						t.Fatalf("%s: answered %s, want an error", what, answer)
					}
					if woken != 0 {
						t.Fatalf("%s: the agent was woken", what)
					}
					if now := dumpOf(t, r.path); now != before {
						t.Fatalf("%s left something in the store:\n before %s\n now    %s", what, before, now)
					}
				}
				if st := r.state(); st != tc.to {
					t.Errorf("after the call: %q, want %q", st, tc.to)
				}
				want := 1
				if tc.quiet {
					want = 0
				}
				if woken != want {
					t.Errorf("the agent was woken %d times, want %d", woken, want)
				}
			})
		}
	}
}

func dumpOf(t *testing.T, path string) string {
	t.Helper()
	d, err := faultstore.Dump(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
