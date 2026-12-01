package run

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/kube"
)

// deployments is the agent's own Deployment behind the one call the agent
// makes of it: an answer, or a read that waits for its context.
type deployments struct {
	get   func() (*appsv1.Deployment, error)
	hangs bool
	asked int
}

func (d *deployments) Get(ctx context.Context, name string, _ metav1.GetOptions) (*appsv1.Deployment, error) {
	d.asked++
	if name != kube.Deployment {
		return nil, errors.New("the agent read another Deployment than its own")
	}
	if d.hangs {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return d.get()
}

func ownDeployment(deleting bool) func() (*appsv1.Deployment, error) {
	return func() (*appsv1.Deployment, error) {
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: kube.Deployment, Namespace: kube.Namespace}}
		if deleting {
			now := metav1.Now()
			d.DeletionTimestamp = &now
		}
		return d, nil
	}
}

func deploymentError(err error) func() (*appsv1.Deployment, error) {
	return func() (*appsv1.Deployment, error) { return nil, err }
}

var deploymentsResource = schema.GroupResource{Group: "apps", Resource: "deployments"}

// reporting starts the loop, waits until it sent a snapshot in a session,
// and ends it, as the pod's end does: the agent then holds a session.
func reporting(t *testing.T, d *deployments) (*fixture, *scripted) {
	t.Helper()
	link := &scripted{has: true}
	f := newFixture(t, link)
	f.agent.cfg.Going = func(ctx context.Context) (bool, error) { return kube.Going(ctx, d) }
	f.start()
	f.eventually("a snapshot sent in a session", func() bool { return link.count("send") > 0 })
	f.end()
	return f, link
}

// The goodbye is said exactly when the agent's own Deployment is going for
// good, once, in the session the agent holds; and never otherwise. A
// restart, a rollout and a drain leave the Deployment there, and an answer
// that is not the Deployment's own decides nothing.
func TestTheAgentSaysGoodbyeOnlyWhenItsDeploymentIsGoing(t *testing.T) {
	for _, c := range []struct {
		name string
		get  func() (*appsv1.Deployment, error)
		want bool
	}{
		{"the Deployment is gone", deploymentError(apierrors.NewNotFound(deploymentsResource, kube.Deployment)), true},
		{"the Deployment is being deleted", ownDeployment(true), true},
		{"the Deployment stays: a restart, a rollout, a drain", ownDeployment(false), false},
		{"the Role does not let the agent read it", deploymentError(apierrors.NewForbidden(deploymentsResource, kube.Deployment, errors.New("no"))), false},
		{"the API server fails", deploymentError(apierrors.NewInternalError(errors.New("down"))), false},
		{"a NotFound that is not of the Deployment", deploymentError(apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, kube.Namespace)), false},
		{"a NotFound of another Deployment", deploymentError(apierrors.NewNotFound(deploymentsResource, "other")), false},
		{"an answer that is not the agent's Deployment", func() (*appsv1.Deployment, error) {
			return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: kube.Namespace, DeletionTimestamp: &metav1.Time{}}}, nil
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &deployments{get: c.get}
			f, link := reporting(t, d)
			ended, cancel := context.WithCancel(context.Background())
			cancel() // the pod is told to end: its context is done already
			if got := f.agent.Goodbye(ended); got != c.want {
				t.Errorf("Goodbye answered %v, want %v", got, c.want)
			}
			if d.asked != 1 {
				t.Errorf("the Deployment was read %d times, want once", d.asked)
			}
			leaves := link.count("leave")
			switch {
			case c.want && leaves != 1:
				t.Errorf("%d goodbyes were sent, want one", leaves)
			case !c.want && leaves != 0:
				t.Errorf("%d goodbyes were sent, want none", leaves)
			}
			if c.want {
				// In the session the agent holds: its epoch and its stream.
				var hello, leave string
				for _, call := range link.log() {
					switch {
					case strings.HasPrefix(call, "hello"):
						hello = call
					case strings.HasPrefix(call, "leave"):
						leave = call
					}
				}
				if field(leave, "stream") != field(hello, "stream") || field(leave, "epoch") != "1" {
					t.Errorf("the goodbye %q is not of the session of %q (epoch 1)", leave, hello)
				}
			}
			// Said once: a second call sends nothing more.
			f.agent.Goodbye(ended)
			if n := link.count("leave"); n != leaves {
				t.Errorf("a second Goodbye sent %d more", n-leaves)
			}
		})
	}
}

// An agent without a session, or one that stopped for a final answer of
// the hub, has nothing to end and reads nothing.
func TestNoGoodbyeWithoutASession(t *testing.T) {
	d := &deployments{get: deploymentError(apierrors.NewNotFound(deploymentsResource, kube.Deployment))}
	link := &scripted{has: true}
	f := newFixture(t, link)
	f.agent.cfg.Going = func(ctx context.Context) (bool, error) { return kube.Going(ctx, d) }
	if f.agent.Goodbye(context.Background()) || d.asked != 0 || link.count("leave") != 0 {
		t.Errorf("an agent that never had a session read its Deployment %d times and sent %d goodbyes", d.asked, link.count("leave"))
	}
	f, link = reporting(t, d)
	f.agent.stopped = "revoked"
	if f.agent.Goodbye(context.Background()) || link.count("leave") != 0 {
		t.Error("a stopped agent said goodbye")
	}
}

// The goodbye never holds the pod's end for longer than GoodbyeTimeout: not
// with a hub that does not answer, not with an API server that does not
// answer, and the Leave is never sent again.
func TestTheGoodbyeNeverHoldsTheEndLong(t *testing.T) {
	for _, c := range []struct {
		name        string
		d           *deployments
		leaveHangs  bool
		wantLeaves  int
		within, not time.Duration
	}{
		// The bounds are written out: the requirement is two seconds,
		// whatever the constants say.
		{"the hub does not answer", &deployments{get: ownDeployment(true)}, true, 1, 2 * time.Second, time.Second},
		{"the API server does not answer", &deployments{hangs: true}, false, 0, 1500 * time.Millisecond, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, link := reporting(t, c.d)
			link.set(func(s *scripted) { s.leaveHangs = c.leaveHangs })
			started := time.Now()
			if f.agent.Goodbye(context.Background()) {
				t.Error("a goodbye nobody answered was taken")
			}
			took := time.Since(started)
			if took > c.within+200*time.Millisecond {
				t.Errorf("the goodbye took %s, above its bound of %s", took, c.within)
			}
			if took < c.not {
				t.Errorf("the goodbye gave up after %s: the bound was not what ended it", took)
			}
			if n := link.count("leave"); n != c.wantLeaves {
				t.Errorf("%d goodbyes were sent, want %d", n, c.wantLeaves)
			}
		})
	}
}

// A refused goodbye is not sent again either, and says that the hub will
// see the agent silent.
func TestARefusedGoodbyeIsNotSentAgain(t *testing.T) {
	d := &deployments{get: ownDeployment(true)}
	f, link := reporting(t, d)
	link.set(func(s *scripted) { s.leaveErr = errors.New("fenced") })
	if f.agent.Goodbye(context.Background()) {
		t.Error("a refused goodbye was reported as taken")
	}
	f.agent.Goodbye(context.Background())
	if n := link.count("leave"); n != 1 {
		t.Errorf("%d goodbyes were sent, want one", n)
	}
	if !strings.Contains(f.logs.String(), "the goodbye to the hub was not taken") {
		t.Errorf("the log does not say that the goodbye was not taken:\n%s", f.logs)
	}
}
