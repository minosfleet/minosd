package upgrade

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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
	static := []State{PullingImages, UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler}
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
			if addr != "10.0.1.10" {
				t.Errorf("%s never said its kube-proxy field: %v", addr, s)
			}
			continue
		}
		for _, st := range s[last+1:] {
			if slices.Contains(static, st) {
				t.Errorf("%s went back to %s after its static pods: %v", addr, st, s)
				break
			}
		}
		// Its kubelet's turn begins with a word of its own, so the page can
		// tell the control plane at work from those that wait.
		if p := slices.Index(s, PreparingKubelet); p != last+1 {
			t.Errorf("%s did not say preparingKubelet right after its kube-proxy field: %v", addr, s)
		}
	}
}

// triedConfigs records, at each try, the field tried and the state the
// last report gave its machine.
type triedConfigs struct {
	Configs
	reps  *reports
	mu    *sync.Mutex
	tries *[]string
}

func (w triedConfigs) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	if try {
		raw, _ := w.Configs.Active(ctx, node)
		active, sent := decodeCfg(raw), decodeCfg(cfg)
		field := ""
		for k, v := range sent {
			if active[k] != v {
				field = k
			}
		}
		var st State
		w.reps.mu.Lock()
		if n := len(w.reps.all); n > 0 {
			for _, m := range w.reps.all[n-1].Machines {
				if m.Machine == node {
					st = m.State
				}
			}
		}
		w.reps.mu.Unlock()
		w.mu.Lock()
		*w.tries = append(*w.tries, node+" "+field+" "+string(st))
		w.mu.Unlock()
	}
	return w.Configs.Apply(ctx, node, cfg, try, window)
}

// A static pod's field set back between the two steps is tried again in
// the control plane's kubelet's turn, and the report says that field at
// the try.
func TestAFieldTriedAgainInTheKubeletTurnIsSaid(t *testing.T) {
	c := newKubeCluster(2, 1, k8sFrom)
	var reps reports
	var mu sync.Mutex
	var tries []string
	fired := false
	e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return triedConfigs{fc{c}, &reps, &mu, &tries}, nil }
	})
	rep := e.Run(context.Background(), kreq(k8sTo), Control{Report: func(rp Report) {
		reps.add(rp)
		for _, m := range rp.Machines {
			// The second control plane's static pods are done: set the
			// first one's scheduler back before its kubelet's turn.
			if m.Machine == "10.0.0.11" && m.State == SettingKubeProxy && !fired {
				fired = true
				c.mu.Lock()
				w := c.m("10.0.0.10")
				w.kc.active["scheduler"] = "registry.k8s.io/kube-scheduler:" + k8sFrom
				w.kc.stored["scheduler"] = "registry.k8s.io/kube-scheduler:" + k8sFrom
				w.kc.version++
				w.kc.run(w, c.clock)
				c.mu.Unlock()
			}
		}
	}})
	if !fired || rep.End != "" {
		t.Fatalf("fired %v; end %q, %v", fired, rep.End, states(rep))
	}
	again := 0
	for _, tr := range tries {
		if tr == "10.0.0.10 scheduler "+string(UpgradingScheduler) {
			again++
		}
		if f := strings.Fields(tr); len(f) == 3 && f[1] == "scheduler" && f[2] != string(UpgradingScheduler) {
			t.Errorf("a scheduler's try said %s", f[2])
		}
	}
	if again != 2 {
		t.Errorf("the scheduler of 10.0.0.10 tried %d times with its state, want 2: %v", again, tries)
	}
}
