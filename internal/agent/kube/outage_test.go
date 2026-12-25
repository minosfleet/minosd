package kube

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/minosfleet/minosd/internal/agent/faults"
	"github.com/minosfleet/minosd/internal/link"
)

// podAtTheRealTimes runs a holder with the times the agent runs with.
func podAtTheRealTimes(ctx context.Context, cluster *faults.Cluster, name string, starts *atomic.Int32) (*faults.Client, chan struct{}) {
	return podThatWorks(ctx, cluster, name, func(ctx context.Context) {
		starts.Add(1)
		<-ctx.Done()
	})
}

// podThatWorks is podAtTheRealTimes with its work given; work that returns
// on its own has handed over.
func podThatWorks(ctx context.Context, cluster *faults.Cluster, name string, work func(ctx context.Context)) (*faults.Client, chan struct{}) {
	client, ended := cluster.Client(), make(chan struct{})
	h := &Holder{Client: client.CoordinationV1().Leases(Namespace), Name: Lease, Identity: name, Yielded: func() bool { return true }}
	go func() {
		defer close(ended)
		_ = h.Run(ctx, work)
	}()
	return client, ended
}

// The API server of a cluster with one control plane is away for 67 seconds
// (its static pod was changed): the pod that holds the Lease works on, and
// the other one does not take it.
func TestTheHolderOutlastsARestartOfTheOnlyAPIServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		cluster := faults.NewCluster(leaseObject())
		var a, b atomic.Int32
		clientA, endedA := podAtTheRealTimes(ctx, cluster, "pod-a", &a)
		time.Sleep(time.Second)
		clientB, endedB := podAtTheRealTimes(ctx, cluster, "pod-b", &b)
		time.Sleep(time.Minute)
		for _, c := range []*faults.Client{clientA, clientB} {
			c.Inject(faults.Rule{Resource: "leases", Class: faults.Unavailable})
		}
		time.Sleep(67 * time.Second)
		clientA.Clear()
		clientB.Clear()
		time.Sleep(5 * time.Minute)
		if a.Load() != 1 || b.Load() != 0 {
			t.Errorf("the work was started %d times by the holder and %d by the other pod; want 1 and 0", a.Load(), b.Load())
		}
		stop()
		<-endedA
		<-endedB
	})
}

// A pod hands the work over for its own machine, and the other one, 50
// seconds later, hands it back for its own: the first takes it again within
// seconds, and the run does not stand still.
func TestALeaseHandedBackIsTakenInSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		cluster := faults.NewCluster(leaseObject())
		var a atomic.Int32
		var back, again atomic.Int64
		_, endedA := podThatWorks(ctx, cluster, "pod-a", func(ctx context.Context) {
			if a.Add(1) == 1 {
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
				}
				return
			}
			again.CompareAndSwap(0, time.Now().UnixNano())
			<-ctx.Done()
		})
		time.Sleep(time.Second)
		_, endedB := podThatWorks(ctx, cluster, "pod-b", func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Second):
				back.Store(time.Now().UnixNano())
			}
		})
		time.Sleep(5 * time.Minute)
		if back.Load() == 0 || again.Load() == 0 {
			t.Fatalf("handed back at %d, taken again at %d; want both", back.Load(), again.Load())
		}
		if took := time.Duration(again.Load() - back.Load()); took < 0 || took > 2*RetryPeriod {
			t.Errorf("the Lease handed back was taken after %v, want within %v", took, 2*RetryPeriod)
		}
		stop()
		<-endedA
		<-endedB
	})
}

// A pod that died gives its place to the other one within its Lease and two
// tries. Outside a request the Lease is no longer than the hub's session, so that a pod dead
// just after a report is followed as soon as the hub would answer another.
func TestADeadPodIsFollowedWithinItsLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		cluster := faults.NewCluster(leaseObject())
		var a, b atomic.Int32
		dead, endedA := podAtTheRealTimes(ctx, cluster, "pod-a", &a)
		time.Sleep(time.Second)
		_, endedB := podAtTheRealTimes(ctx, cluster, "pod-b", &b)
		time.Sleep(time.Minute)
		// Its node is off: nothing of it reaches the API server again.
		dead.Inject(faults.Rule{Resource: "leases", Class: faults.Unavailable})
		gone := time.Now()
		for b.Load() == 0 && time.Since(gone) < 10*time.Minute {
			time.Sleep(time.Second)
		}
		if took := time.Since(gone); took > link.DefaultSessionTimeout+2*RetryPeriod {
			t.Errorf("the Lease of a dead pod was taken after %v; the hub's session of it ends after %v", took, link.DefaultSessionTimeout)
		}
		stop()
		<-endedA
		<-endedB
	})
}
