package nodes

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// While a budget refuses an eviction the drain says the pods it holds,
// read from the budgets as the bound reads them, once per change of that
// set (not once per round), and nil once none is refused.
func TestADrainSaysWhatABudgetHoldsWhileItWaits(t *testing.T) {
	const on = "worker-1"
	sts := ctrl("StatefulSet", "apps/v1", "kv")
	kv1 := ready(pod("kv", "kv-1", on, sts))
	kv1.Labels = map[string]string{"app": "kv"}
	c := newCluster(t, node(on, "10.0.1.11", true), pdb("kv", "kv", map[string]string{"app": "kv"}, 0, 2, 2, 3), kv1)
	c.budget["kv/kv-1"] = true
	n := newNodes(t, c)
	sleeps := 0
	n.cfg.Sleep = func(ctx context.Context, _ time.Duration) error {
		// The drain's own goroutine: the budget lets go after a few rounds.
		if sleeps++; sleeps == 4 {
			c.budget["kv/kv-1"] = false
		}
		return ctx.Err()
	}
	var said [][]upgrade.Hold
	if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{Held: func(h []upgrade.Hold) { said = append(said, h) }}); err != nil {
		t.Fatalf("a drain the budget let go: %v", err)
	}
	if len(said) != 2 {
		t.Fatalf("said %d times: %+v", len(said), said)
	}
	if len(said[0]) != 1 || said[0][0].Name != "kv-1" || said[0][0].Budgets[0] != "kv" || said[0][0].DesiredHealthy != 2 {
		t.Errorf("first said %+v", said[0])
	}
	if said[1] != nil {
		t.Errorf("once the budget let go it said %+v", said[1])
	}
}

// A budget reading that fails says nothing; the next round reads again.
func TestADrainWhoseBudgetReadFailsSaysNothingYet(t *testing.T) {
	const on = "worker-1"
	web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), web)
	c.budget["default/web-6f7-12345"] = true
	c.PrependReactor("list", "poddisruptionbudgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no budgets " + marker)
	})
	n := newNodes(t, c)
	said := 0
	err := n.Drain(context.Background(), machine, 100*time.Millisecond, upgrade.DrainWait{Held: func([]upgrade.Hold) { said++ }})
	if !errors.Is(err, upgrade.ErrDrainTimeout) || said != 0 {
		t.Errorf("a drain whose budgets cannot be read: %v, said %d times", err, said)
	}
}

// After a failed budget reading the next one waits sayBackoff rounds.
func TestADrainWaitsRoundsAfterAFailedBudgetRead(t *testing.T) {
	const on = "worker-1"
	sts := ctrl("StatefulSet", "apps/v1", "kv")
	kv1 := ready(pod("kv", "kv-1", on, sts))
	kv1.Labels = map[string]string{"app": "kv"}
	c := newCluster(t, node(on, "10.0.1.11", true), pdb("kv", "kv", map[string]string{"app": "kv"}, 0, 2, 2, 3), kv1)
	c.budget["kv/kv-1"] = true
	lists := 0
	c.PrependReactor("list", "poddisruptionbudgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if lists++; lists == 1 {
			return true, nil, errors.New("no budgets " + marker)
		}
		return false, nil, nil
	})
	n := newNodes(t, c)
	rounds, saidAt := 0, 0
	n.cfg.Sleep = func(ctx context.Context, _ time.Duration) error {
		if rounds++; rounds == 20 {
			c.budget["kv/kv-1"] = false
		}
		return ctx.Err()
	}
	if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{Held: func(h []upgrade.Hold) {
		if len(h) > 0 && saidAt == 0 {
			saidAt = rounds + 1
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if saidAt < 1+sayBackoff+1 || lists != 2 {
		t.Errorf("said at round %d after %d budget listings; the first failed at round 1", saidAt, lists)
	}
}
