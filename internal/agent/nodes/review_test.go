package nodes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

var podsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

// The pods a drain evicts are those of its first listing: a replacement
// that comes back to the cordoned node (it tolerates the cordon) is not
// evicted again, and the drain ends once the listed pod is gone.
func TestANewcomerIsNotEvicted(t *testing.T) {
	const on = "worker-1"
	rs := ctrl("ReplicaSet", "apps/v1", "operator-7c9")
	c := newCluster(t, node(on, "10.0.1.11", true), pod("kube-system", "operator-7c9-0", on, rs))
	var mu sync.Mutex
	evictions := 0
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		ev := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		mu.Lock()
		defer mu.Unlock()
		evictions++
		if err := c.Tracker().Delete(podsGVR, ev.Namespace, ev.Name); err != nil {
			return true, nil, apierrors.NewNotFound(podsGVR.GroupResource(), ev.Name)
		}
		// Its ReplicaSet makes it again, and it lands on the same node.
		if err := c.Tracker().Add(pod("kube-system", fmt.Sprintf("operator-7c9-r%d", evictions), on, rs)); err != nil {
			t.Error(err)
		}
		return true, nil, nil
	})
	n := newNodes(t, c)
	rounds := 0
	n.cfg.Sleep = func(ctx context.Context, d time.Duration) error { rounds++; return ctx.Err() }
	if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatalf("drain: %v after %d rounds", err, rounds)
	}
	mu.Lock()
	defer mu.Unlock()
	if evictions != 1 {
		t.Errorf("%d evictions, want the one of the listed pod", evictions)
	}
}

// An eviction answered 404 or 409 says nothing about the pod: it counts as
// gone only when a listing no longer holds it. A 409 of the budget's own
// status leaves the pod running: the drain does not end done.
func TestAnEvictionsAnswerNeverSaysGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"409", apierrors.NewConflict(schema.GroupResource{Group: "policy", Resource: "poddisruptionbudgets"}, "web", errors.New(marker))},
		{"404", apierrors.NewNotFound(podsGVR.GroupResource(), "web-6f7-12345")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const on = "worker-1"
			web := pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
			c := newCluster(t, node(on, "10.0.1.11", true), web)
			c.evictErr = tc.err
			err := newNodes(t, c).Drain(context.Background(), machine, 100*time.Millisecond, upgrade.DrainWait{})
			if err == nil || errors.Is(err, upgrade.ErrDrainTimeout) || !errors.Is(err, ErrDrainStalled) {
				t.Errorf("a pod still there after a %s: %v", tc.name, err)
			}
			if len(c.evictions()) < 2 {
				t.Errorf("asked %d times, not again", len(c.evictions()))
			}
		})
	}
}

// The agent's own pod is found under its name and UID before anything is
// evicted: a name or a UID that is not the pod's refuses the drain.
func TestTheOwnPodIsConfirmedFirst(t *testing.T) {
	const on = "worker-1"
	for _, own := range []Pod{
		{Namespace: agentNS, Name: "worker-1", UID: ownUID},      // a host name that is not the pod's
		{Namespace: agentNS, Name: agentPod, UID: "another-uid"}, // the pod made again
		{Namespace: "default", Name: agentPod, UID: ownUID},      // another namespace
	} {
		c := newCluster(t, node(on, "10.0.1.11", true),
			pod(agentNS, agentPod, on, ctrl("ReplicaSet", "apps/v1", "minosd-agent-5d4f8b7c9")),
			pod("default", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7")))
		n, err := New(Config{Client: c, Own: own, Retry: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); !errors.Is(err, ErrOwnPodNotFound) {
			t.Errorf("own %+v: %v", own, err)
		}
		if e := c.evictions(); len(e) != 0 {
			t.Errorf("own %+v: evicted %v", own, e)
		}
	}
}

// An API server that does not answer is not a disruption budget: the drain
// ends ErrDrainStalled. A listing that fails once is tried again.
func TestAHungAPIIsNotABudget(t *testing.T) {
	const on = "worker-1"
	c := newCluster(t, node(on, "10.0.1.11", true), pod("default", "w", on, ctrl("ReplicaSet", "apps/v1", "w")))
	n := newNodes(t, c)
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServerTimeout(podsGVR.GroupResource(), "list", 1)
	})
	err := n.Drain(context.Background(), machine, 100*time.Millisecond, upgrade.DrainWait{})
	if !errors.Is(err, ErrDrainStalled) || errors.Is(err, upgrade.ErrDrainTimeout) {
		t.Errorf("a drain the API does not answer: %v", err)
	}

	c = newCluster(t, node(on, "10.0.1.11", true), pod("default", "w", on, ctrl("ReplicaSet", "apps/v1", "w")))
	n = newNodes(t, c)
	failed := false
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !failed {
			failed = true
			return true, nil, apierrors.NewInternalError(errors.New(marker))
		}
		return false, nil, nil
	})
	if err := n.Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Errorf("a drain whose first listing failed once: %v", err)
	}
}

// The listing of the node's pods asks the server for that node's pods
// (the fake ignores field selectors: the request is what is checked).
func TestTheListingAsksForTheNodesPods(t *testing.T) {
	const on = "worker-1"
	c := newCluster(t, node(on, "10.0.1.11", true))
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatal(err)
	}
	var selectors []string
	for _, a := range c.Actions() {
		if l, ok := a.(k8stesting.ListAction); ok && a.GetResource().Resource == "pods" {
			selectors = append(selectors, a.GetNamespace()+"|"+l.GetListRestrictions().Fields.String())
		}
	}
	want := "|spec.nodeName=" + on
	own := agentNS + "|metadata.name=" + agentPod
	if strings.Join(selectors, " ") != want+" "+own && strings.Join(selectors, " ") != own+" "+want {
		t.Errorf("pods listed with %q, want %q and %q", selectors, want, own)
	}
}

// A pod whose namespace is being deleted goes with it: its eviction's
// refusal for that cause is waited for, asked once; any other Forbidden
// ends the drain.
func TestATerminatingNamespace(t *testing.T) {
	const on = "worker-1"
	web := pod("gone", "web-6f7-12345", on, ctrl("ReplicaSet", "apps/v1", "web-6f7"))
	c := newCluster(t, node(on, "10.0.1.11", true), web)
	terminating := apierrors.NewForbidden(podsGVR.GroupResource(), web.Name, errors.New(marker))
	terminating.ErrStatus.Details.Causes = []metav1.StatusCause{{Type: corev1.NamespaceTerminatingCause}}
	listings := 0
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		c.mu.Lock()
		c.evicted = append(c.evicted, "gone/"+web.Name)
		c.mu.Unlock()
		return true, nil, terminating
	})
	c.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "" {
			if listings++; listings == 3 {
				_ = c.Tracker().Delete(podsGVR, "gone", web.Name)
			}
		}
		return false, nil, nil
	})
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if e := c.evictions(); len(e) != 1 {
		t.Errorf("asked %d times: %v", len(e), e)
	}
	c2 := newCluster(t, node(on, "10.0.1.11", true), pod("default", "w", on, ctrl("ReplicaSet", "apps/v1", "w")))
	c2.evictErr = apierrors.NewForbidden(podsGVR.GroupResource(), "w", errors.New(marker))
	if err := newNodes(t, c2).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); !errors.Is(err, ErrEvict) {
		t.Errorf("a Forbidden without the cause: %v", err)
	}
}

// A DaemonSet is left only when it is the apps group's: a kind of that
// name of another group is an ordinary controller, and its pod is evicted.
func TestADaemonSetOfAnotherGroupIsEvicted(t *testing.T) {
	const on = "worker-1"
	c := newCluster(t, node(on, "10.0.1.11", true), pod("default", "agent-x", on, ctrl("DaemonSet", "example.com/v1", "agent")))
	if err := newNodes(t, c).Drain(context.Background(), machine, time.Minute, upgrade.DrainWait{}); err != nil {
		t.Fatal(err)
	}
	if e := c.evictions(); len(e) != 1 || e[0] != "default/agent-x" {
		t.Errorf("evicted %v", e)
	}
}

// An eviction the drain's time cuts off keeps the pod's earlier answer: a
// pod a budget refused stays refused by a budget, and the drain ends
// ErrDrainTimeout (drainBlocked), not stalled.
func TestACutOffEvictionKeepsTheBudgetsRefusal(t *testing.T) {
	const on = "worker-1"
	c := newCluster(t, node(on, "10.0.1.11", true), pod("default", "w", on, ctrl("ReplicaSet", "apps/v1", "w")))
	n := newNodes(t, c)
	calls := 0
	c.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		if calls++; calls == 1 {
			return true, nil, apierrors.NewTooManyRequests("budget "+marker, 10)
		}
		time.Sleep(150 * time.Millisecond) // past the drain's time
		return true, nil, errors.New("the request was cut off")
	})
	if err := n.Drain(context.Background(), machine, 100*time.Millisecond, upgrade.DrainWait{}); !errors.Is(err, upgrade.ErrDrainTimeout) {
		t.Errorf("a drain whose last eviction was cut off after a budget's refusal: %v", err)
	}
}

// A listing the API refuses for want of the right ends the drain at once:
// no retry gives the right.
func TestAForbiddenListingEndsTheDrain(t *testing.T) {
	const on = "worker-1"
	c := newCluster(t, node(on, "10.0.1.11", true), pod("default", "w", on, ctrl("ReplicaSet", "apps/v1", "w")))
	n := newNodes(t, c)
	c.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(podsGVR.GroupResource(), "", errors.New(marker))
	})
	start := time.Now()
	err := n.Drain(context.Background(), machine, time.Hour, upgrade.DrainWait{})
	if !errors.Is(err, ErrForbidden) || strings.Contains(err.Error(), marker) {
		t.Errorf("a drain whose listing is forbidden: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
}
