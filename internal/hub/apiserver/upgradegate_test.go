package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A machine a health gate stopped shows the gate and the machine it read.
// A gate this hub does not know, or a machine that is no address, is left
// out, and the report is kept: it only explains the reason.
func TestAnUpgradesGateIsShown(t *testing.T) {
	for _, tc := range []struct{ name, gate, machine, wantGate, wantMachine string }{
		{"a gate of a machine", "etcdMemberUnhealthy", "10.5.0.3", "etcdMemberUnhealthy", "10.5.0.3"},
		{"a gate of no machine", "kubernetesApiRefused", "", "kubernetesApiRefused", ""},
		{"a gate of a newer agent", "diskFull", "10.5.0.3", "", ""},
		{"no address", "etcdUnhealthy", "a text of Talos", "etcdUnhealthy", ""},
		{"none", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHeldFixture(t, true)
			f.rev++
			r := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
				Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{
					{Machine: stepMachine, ControlPlane: true, State: "failed", Reason: "gatesFailed", Gate: tc.gate, GateMachine: tc.machine}}}
			if err := f.db.Write(f.ctx, func(q store.Queries) error {
				_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", r, f.clock)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			m := f.view().Machines[0]
			var gate, machine string
			if m.Gate != nil {
				gate = string(*m.Gate)
			}
			if m.GateMachine != nil {
				machine = *m.GateMachine
			}
			if string(m.State) != "failed" || gate != tc.wantGate || machine != tc.wantMachine {
				t.Errorf("%s, gate %q of %q, want %q of %q", m.State, gate, machine, tc.wantGate, tc.wantMachine)
			}
			// The session that takes the run over is told it too.
			f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
			f.hello(true)
			o, _ := f.poll()
			if l := o.GetLast(); !o.GetTakeover() || len(l) != 1 || l[0].GetGate() != tc.wantGate || l[0].GetGateMachine() != tc.wantMachine {
				t.Errorf("the takeover's last steps: %v", l)
			}
		})
	}
}

// A gate explains a machine's reason: a machine without one shows none.
func TestAGateOfAMachineWithoutAReasonIsLeftOut(t *testing.T) {
	if g, m := upgradeGate(&linkv1alpha1.UpgradeMachineStep{State: "done", Gate: "etcdUnhealthy", GateMachine: "10.5.0.3"}); g != "" || m != "" {
		t.Errorf("gate %q of %q", g, m)
	}
}
