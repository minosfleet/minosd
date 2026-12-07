package upgrade

import (
	"context"
	"slices"
	"testing"
)

// A control plane whose static pods moved before the kubelets never
// reports a static pod's state again in its kubelet's turn: the page shows
// a machine "API server tried" or "scheduler tried" only while that field
// is tried (seen on a stand of three control planes: the second showed its
// scheduler tried for its whole kubelet's turn).
func TestAControlPlanesKubeletTurnSaysNoStaticPod(t *testing.T) {
	c := newKubeCluster(3, 1, k8sFrom)
	var reps reports
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{Report: reps.add})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	static := []State{UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy}
	seq := map[string][]State{}
	for _, rp := range reps.all {
		for _, m := range rp.Machines {
			s := seq[m.Machine]
			if len(s) == 0 || s[len(s)-1] != m.State {
				seq[m.Machine] = append(s, m.State)
			}
		}
	}
	for addr, s := range seq {
		// After the last static pod's state, none comes again.
		last := -1
		for i, st := range s {
			if st == SettingKubeProxy {
				last = i
				break
			}
		}
		if last < 0 {
			continue
		}
		for _, st := range s[last+1:] {
			if slices.Contains(static, st) {
				t.Errorf("%s went back to %s after its static pods: %v", addr, st, s)
				break
			}
		}
	}
}
