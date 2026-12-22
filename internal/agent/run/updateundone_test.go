package run

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// oneLease is the agent's one Lease, with the API server's rule that an
// update names the version it read.
type oneLease struct {
	mu    sync.Mutex
	lease coordinationv1.Lease
	v     int
}

func (l *oneLease) Get(context.Context, string, metav1.GetOptions) (*coordinationv1.Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.lease.DeepCopy()
	out.ResourceVersion = strconv.Itoa(l.v)
	return out, nil
}

func (l *oneLease) Update(_ context.Context, in *coordinationv1.Lease, _ metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if in.ResourceVersion != strconv.Itoa(l.v) {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: "leases"}, in.Name, errors.New("changed"))
	}
	l.v++
	l.lease = *in.DeepCopy()
	return in, nil
}

// twoPods are the agent's two pods of the image runImage on the real Lease
// holder, wired as the command wires them, with the Deployment they read.
// The new image never starts, so no rollout replaces either.
type twoPods struct {
	t *testing.T
	// lost: the answer to the write of an update is lost, and nothing was
	// written.
	lost bool

	mu sync.Mutex
	// revisions are the images the Deployment named, the last one now.
	revisions []string
	updates   int

	pods    []*fixture
	leading atomic.Pointer[fixture]
	acting  atomic.Int32
	asked   int
}

func (p *twoPods) image() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.revisions[len(p.revisions)-1]
}

// Image and Update are the Updater of both pods.
func (p *twoPods) Image(context.Context) (string, error) { return runImage, nil }

func (p *twoPods) Update(_ context.Context, image string, _ []byte) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updates++
	if p.lost {
		return UpdateUnknown
	}
	p.revisions = append(p.revisions, image)
	return ""
}

// manageOn is "minosctl manage on" with the image the pods run; undo is
// "kubectl rollout undo", back to the revision before.
func (p *twoPods) manageOn() { p.name(runImage) }

func (p *twoPods) undo() {
	p.mu.Lock()
	before := p.revisions[len(p.revisions)-2]
	p.mu.Unlock()
	p.name(before)
}

// name makes image the Deployment's newest revision, as the Deployment
// controller does: one that is there already moves to the end.
func (p *twoPods) name(image string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.revisions {
		if r != image {
			out = append(out, r)
		}
	}
	p.revisions = append(out, image)
}

func newTwoPods(t *testing.T, lost bool) *twoPods {
	p := &twoPods{t: t, lost: lost, revisions: []string{runImage}}
	lease := &oneLease{}
	lease.lease.Name = kube.Lease
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { stop(); wg.Wait() })
	for i := range 2 {
		f := newFixture(t, &scripted{has: true, applyRequests: true, agentUpdates: true})
		managing(f, newEngine())
		f.agent.cfg.Update = p
		f.agent.cfg.Template = func(context.Context) (bool, error) { return true, nil }
		f.agent.cfg.OwnTemplate = func(context.Context) (bool, error) { return p.image() == runImage, nil }
		h := &kube.Holder{Client: lease, Name: kube.Lease, Identity: fmt.Sprint("pod-", i),
			Retired: f.agent.Retired, Rejoin: f.agent.Rejoin, Yielded: f.agent.Yielded,
			LeaseDuration: time.Second, RenewDeadline: 500 * time.Millisecond, RetryPeriod: 10 * time.Millisecond, RejoinEvery: 10 * time.Millisecond}
		p.pods = append(p.pods, f)
		wg.Go(func() {
			err := h.Run(ctx, func(leading context.Context) {
				if p.acting.Add(1) > 1 {
					t.Error("two agents serve at once")
				}
				p.leading.Store(f)
				f.agent.Run(leading)
				p.acting.Add(-1)
			})
			if err != nil {
				t.Errorf("the Lease holder: %v", err)
			}
		})
	}
	return p
}

func (p *twoPods) snapshots() int {
	return p.pods[0].link.count("send ") + p.pods[1].link.count("send ")
}

// serves holds the agent to reporting: snapshots go on being sent.
func (p *twoPods) serves(when string) {
	p.t.Helper()
	before := p.snapshots()
	for end := time.Now().Add(5 * time.Second); p.snapshots() < before+2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("no pod of the agent serves %s: retired %v and %v; the Deployment names %s, which replaces neither",
				when, p.pods[0].agent.Retired(), p.pods[1].agent.Retired(), p.image())
		}
	}
}

// update has the hub offer one update to the pod that serves, waits until
// that pod made it, and returns it.
func (p *twoPods) update() *fixture {
	p.t.Helper()
	p.serves("before the update")
	f := p.leading.Load()
	p.asked++
	f.link.mu.Lock()
	f.link.offers = append(f.link.offers, linkclient.ApplyOffer{Update: &linkclient.UpdateOffer{Request: fmt.Sprint("au-", p.asked), Image: newImage}})
	f.link.mu.Unlock()
	f.eventually("the update is made", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.updates == p.asked
	})
	return f
}

// The agent goes on reporting after agent updates that come to nothing,
// however many: a pod that made one serves again once the Deployment names
// the image it runs. While the Deployment names the new image that pod does
// not serve; the other does. Never do two serve at once.
func TestTheAgentServesAfterUpdatesThatComeToNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		back func(p *twoPods)
	}{
		{"rollout undo", func(p *twoPods) { p.undo() }},
		{"rollout undo, then manage on", func(p *twoPods) { p.undo(); p.manageOn() }},
		{"manage on", func(p *twoPods) { p.manageOn() }},
		{"manage on, then rollout undo", func(p *twoPods) {
			// The undo goes back to the revision before: the new image
			// once more, which a second undo takes back.
			p.manageOn()
			p.undo()
			if p.image() != newImage {
				t.Fatalf("the undo after manage on names %s", p.image())
			}
			p.serves("while the new image is named again")
			p.undo()
		}},
	} {
		t.Run("the new image does not start; "+tc.name, func(t *testing.T) {
			p := newTwoPods(t, false)
			for range 3 {
				made := p.update()
				p.serves("after an update whose image does not start")
				time.Sleep(50 * time.Millisecond)
				if !made.agent.Retired() || p.leading.Load() == made {
					t.Fatal("the pod that made the update serves while the Deployment names the new image")
				}
				tc.back(p)
				made.eventually("the pod that made the update tries for the Lease again", func() bool { return !made.agent.Retired() })
			}
			p.serves("after the last way back")
		})
	}
	t.Run("the answer to the write is lost and nothing was written", func(t *testing.T) {
		p := newTwoPods(t, true)
		for range 3 {
			p.update()
			p.serves("after an update that was never written")
		}
	})
}
