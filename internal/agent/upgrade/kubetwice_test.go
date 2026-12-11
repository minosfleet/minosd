package upgrade

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// runCutAt runs r until a taken report satisfies at, then fences the run;
// it returns the last report taken before the fence.
func runCutAt(t *testing.T, e *Engine, r Request, at func(Report) bool) (Report, bool) {
	t.Helper()
	fence, cut := context.WithCancel(context.Background())
	var mu sync.Mutex
	var last Report
	hit := false
	e.Run(fence, r, Control{Fence: fence, Resume: func(context.Context) error { return nil }, Report: func(rp Report) {
		mu.Lock()
		defer mu.Unlock()
		if fence.Err() != nil {
			return
		}
		last = rp
		if at(rp) {
			hit = true
			cut()
		}
	}})
	mu.Lock()
	defer mu.Unlock()
	return last, hit
}

// A control plane the first session left draining, with the run's own
// cordon, is taken over in the step mode, and that session is taken over
// again at each of its reports in turn: the third session goes on from
// where the second left it, and the request ends done, every node given
// back.
func TestKubernetesASecondTakeoverOfADrainingControlPlane(t *testing.T) {
	for _, same := range []bool{false, true} {
		for k := 1; k <= 12; k++ {
			t.Run(fmt.Sprintf("same process %v, second cut at report %d", same, k), func(t *testing.T) {
				c := newKubeCluster(2, 1, k8sFrom)
				r := kreq(k8sTo)
				r.Drain, r.DrainTimeout = true, 10*time.Minute
				r.Pauses = PausesEachStep
				first, hit := runCutAt(t, kubeEngine(t, c, "10.0.1.10"), r, func(rp Report) bool {
					for _, s := range rp.Machines {
						if strings.HasPrefix(s.Machine, "10.0.0.") && s.State == Draining {
							return true
						}
					}
					return false
				})
				if !hit {
					t.Fatalf("no report said a control plane draining: %v", states(first))
				}
				r2 := r
				r2.Last = first.Machines
				n := 0
				e2 := kubeEngine(t, c, "10.0.1.10")
				second, hit := runCutAt(t, e2, r2, func(Report) bool { n++; return n == k })
				if !hit {
					t.Skipf("the second session sent %d reports", n)
				}
				r3 := r
				r3.Last = second.Machines
				e3 := kubeEngine(t, c, "10.0.1.10")
				if same {
					e3 = e2
				}
				rep := e3.Run(context.Background(), r3, Control{Resume: func(context.Context) error { return nil }})
				if rep.End != "" {
					t.Fatalf("after %v then %v, the third session ended %q (%q): %v", states(first), states(second), rep.End, rep.Refused, states(rep))
				}
				for m, s := range states(rep) {
					if s != "done/" {
						t.Errorf("after %v, %s ended %s", states(second), m, s)
					}
				}
				for node, on := range c.cordoned {
					if on {
						t.Errorf("after %v, %s is left cordoned", states(second), node)
					}
				}
			})
		}
	}
}
