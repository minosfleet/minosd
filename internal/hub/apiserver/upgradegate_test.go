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

// A machine the agent puts off because it runs there is shown so, one it does
// not is shown without the mark, and a later report without it takes it back.
func TestAMachinePutOffIsShown(t *testing.T) {
	k := newMfFixture(t)
	f := &stepFixture{upFixture: k.upFixture, id: k.id, rev: k.rev}
	for _, want := range []bool{false, true, false} {
		f.rev++
		r := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
			Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: stepMachine, ControlPlane: true, State: "pending", PutOff: want}}}
		if err := f.db.Write(f.ctx, func(q store.Queries) error {
			_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", r, f.clock)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := f.view().Machines[0].PutOff; (got != nil && *got) != want || (got == nil) == want {
			t.Errorf("shown %v, want %v", got, want)
		}
	}
}

// What a request does with a control plane's kube-proxy that is off is shown
// and told to the session that takes the run over. A word this hub does not
// know, or one of a worker or of a Talos request, is left out, and the report is kept.
func TestAKubeProxyThatIsOffIsShown(t *testing.T) {
	for _, tc := range []struct {
		name, word string
		worker     bool
		talos      bool
		want       string
	}{
		{"its version only", "versionOnly", false, false, "versionOnly"},
		{"no image", "noImage", false, false, "noImage"},
		{"on, or an older agent", "", false, false, ""},
		{"a word of a newer agent", "daemonSetGone", false, false, ""},
		{"a worker", "noImage", true, false, ""},
		{"a Talos request", "noImage", false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *stepFixture
			if tc.talos {
				f = newHeldFixture(t, true).stepFixture
			} else {
				k := newMfFixture(t)
				f = &stepFixture{upFixture: k.upFixture, id: k.id, rev: k.rev}
			}
			f.rev++
			r := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
				Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{
					{Machine: stepMachine, ControlPlane: !tc.worker, State: "pending", KubeProxyOff: tc.word}}}
			if err := f.db.Write(f.ctx, func(q store.Queries) error {
				_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", r, f.clock)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			got := ""
			if w := f.view().Machines[0].KubeProxyOff; w != nil {
				got = string(*w)
			}
			if got != tc.want {
				t.Errorf("shown %q, want %q", got, tc.want)
			}
			f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
			f.hello(true)
			o, _ := f.poll()
			if l := o.GetLast(); !o.GetTakeover() || len(l) != 1 || l[0].GetKubeProxyOff() != tc.want {
				t.Errorf("the takeover's last steps: %v", l)
			}
		})
	}
}
