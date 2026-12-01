package run

import (
	"context"
	"net/http/httptrace"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// traced is a link that records, for each snapshot sent and each Hello,
// the local address of the connection it went on and whether that
// connection was reused; inject, when set, is answered once instead of the
// next snapshot.
type traced struct {
	Link
	mu     *sync.Mutex
	calls  *[]tracedCall
	inject *error
}

type tracedCall struct {
	what, addr string
	reused     bool
}

func (r traced) trace(ctx context.Context, what string) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) {
		r.mu.Lock()
		*r.calls = append(*r.calls, tracedCall{what: what, addr: i.Conn.LocalAddr().String(), reused: i.Reused})
		r.mu.Unlock()
	}})
}

func (r traced) SendSnapshot(ctx context.Context, epoch uint64, s linkclient.Snapshot, from int) (int, error) {
	r.mu.Lock()
	err := *r.inject
	*r.inject = nil
	r.mu.Unlock()
	if err != nil {
		r.mu.Lock()
		*r.calls = append(*r.calls, tracedCall{what: "injected"})
		r.mu.Unlock()
		return 0, err
	}
	return r.Link.SendSnapshot(r.trace(ctx, "send"), epoch, s, from)
}

func (r traced) ApplyWait(ctx context.Context, epoch uint64, stream string, mark uint64) (bool, uint64, error) {
	return r.Link.ApplyWait(r.trace(ctx, "wait"), epoch, stream, mark)
}

func (r traced) Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error) {
	return r.Link.Hello(r.trace(ctx, "hello"), h)
}

// tracedPod is a pod whose link is traced; manage gives it the engine,
// which makes it hold a wait at the hub.
type tracedPod struct {
	*pod
	mu     sync.Mutex
	calls  []tracedCall
	inject error
}

func newTracedPod(t *testing.T, manage bool) (*tracedPod, *hubStand) {
	var hub *hubStand
	if manage {
		hub = newApplyHubStand(t)
	} else {
		hub = newHubStand(t, 0)
	}
	hub.cluster("cl-1")
	tp := &tracedPod{pod: newPod(t, hub, "cl-1")}
	if manage {
		e := newEngine()
		close(e.release)
		tp.applier = e
	}
	tp.wrap = func(l Link) Link { return traced{l, &tp.mu, &tp.calls, &tp.inject} }
	return tp, hub
}

func (tp *tracedPod) log() []tracedCall {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return append([]tracedCall(nil), tp.calls...)
}

func (tp *tracedPod) last(what string) tracedCall {
	c := tp.log()
	for i := len(c) - 1; i >= 0; i-- {
		if c[i].what == what {
			return c[i]
		}
	}
	return tracedCall{}
}

// After a renewal of the agent's certificate every call goes on a
// connection made with the new one, also while the agent in the manage
// mode holds a wait at the hub (the wait goes on connections of its own).
func TestARenewalMovesEveryCallToANewConnection(t *testing.T) {
	for _, manage := range []bool{false, true} {
		t.Run(map[bool]string{false: "observe", true: "manage"}[manage], func(t *testing.T) {
			tp, _ := newTracedPod(t, manage)
			pr := tp.run()
			tp.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 2 })
			if manage {
				tp.waitsAtTheHub(pr)
			}
			old := tp.certificate()
			before := tp.last("send").addr
			tp.setAhead(3 * 24 * time.Hour)
			tp.eventually("another certificate in the Secret", pr, func() bool { return !tp.certificate().Equal(old) })
			tp.setAhead(0)
			at := pr.agent.Status().Published
			tp.eventually("snapshots after the renewal", pr, func() bool { return pr.agent.Status().Published >= at+5 })
			after := tp.last("send").addr
			pr.end()
			if before == "" || before == after {
				t.Errorf("after the renewal the snapshots still travel on the connection of before (%s)", before)
			}
			// Each wait went on a connection of its own, never one kept
			// from before.
			waits := 0
			for _, c := range tp.log() {
				if c.what == "wait" {
					waits++
					if c.reused {
						t.Errorf("a wait went on a connection that was reused: %+v", c)
					}
				}
			}
			if manage && waits < 2 {
				t.Errorf("%d waits traced; want several", waits)
			}
		})
	}
}

// A refusal of the agent's certificate, also while a wait is held, is
// asked once more on a new connection, never on the one refused.
func TestARefusedCertificateIsAskedAgainOnANewConnection(t *testing.T) {
	for _, refusal := range []error{linkclient.ErrCertificate, linkclient.ErrRevoked, linkclient.ErrUnknown} {
		t.Run(refusal.Error(), func(t *testing.T) {
			tp, _ := newTracedPod(t, true)
			pr := tp.run()
			tp.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 2 })
			tp.waitsAtTheHub(pr)
			tp.mu.Lock()
			tp.inject = refusal
			n := len(tp.calls)
			tp.mu.Unlock()
			tp.eventually("the call asked again", pr, func() bool {
				c := tp.log()
				return len(c) > n+1 && c[len(c)-1].what == "send" && c[len(c)-2].what == "injected"
			})
			pr.end()
			c := tp.log()
			var retry tracedCall
			for i := n; i+1 < len(c); i++ {
				if c[i].what == "injected" {
					retry = c[i+1]
					break
				}
			}
			if retry.what != "send" || retry.reused {
				t.Errorf("the call after the refusal: %+v; want a send on a new connection", retry)
			}
		})
	}
}

// Fenced, also while a wait is held, disconnects: the next Hello goes on a
// new connection.
func TestFencedDisconnectsWhileAWaitIsHeld(t *testing.T) {
	tp, _ := newTracedPod(t, true)
	pr := tp.run()
	tp.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 2 })
	tp.waitsAtTheHub(pr)
	tp.mu.Lock()
	tp.inject = linkclient.ErrFenced
	n := len(tp.calls)
	tp.mu.Unlock()
	var hello tracedCall
	tp.eventually("a Hello after Fenced", pr, func() bool {
		c := tp.log()
		for i := n; i < len(c); i++ {
			if c[i].what == "hello" {
				hello = c[i]
				return true
			}
		}
		return false
	})
	pr.end()
	if hello.reused {
		t.Errorf("the Hello after Fenced went on the connection of before: %+v", hello)
	}
}
