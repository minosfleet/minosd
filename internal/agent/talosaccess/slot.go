package talosaccess

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"k8s.io/client-go/kubernetes"
)

// entry is one key, its certificate's life and the client made with it.
// refs counts the calls that hold it; a retired one is closed when the last
// of them ends.
type entry struct {
	notBefore time.Time
	notAfter  time.Time
	key       *held

	talos *client.Client
	// tlsConfig is the client's TLS settings towards apid, and apidAddr the
	// endpoint dialled: the probe makes its handshake with the same.
	tlsConfig *tls.Config
	apidAddr  string
	// probedAt is when the last probe of this entry began (see probe).
	probedAt time.Time
	kube     kubernetes.Interface
	tr       *http.Transport

	refs    int
	retired bool
}

func (e *entry) close() {
	if e.talos != nil {
		_ = e.talos.Close()
	}
	if e.tr != nil {
		e.tr.CloseIdleConnections()
	}
	e.key.drop()
}

// slot is the held entry of one kind (the Talos key, the Kubernetes
// certificate) and the pacing of its renewals. Its fields are guarded by
// Access.mu; turn lets one attempt run at a time.
type slot struct {
	turn    chan struct{}
	obtain  func(context.Context) (*entry, error)
	refused error

	cur        *entry
	renewing   bool
	failed     bool
	failedAt   time.Time
	failedWith error
	forced     bool
	forcedAt   time.Time
}

// acquire returns an entry for a call. stale, when set, is the entry whose
// key a call has just seen refused: a renewal is forced, not more often
// than renewFloor, and stale is not handed out again.
func (a *Access) acquire(ctx context.Context, s *slot, stale *entry) (*entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, ErrClosed
	}
	now := a.now()
	if cur := s.cur; cur != nil && cur != stale {
		valid, fresh := lifeState(now, cur.notBefore, cur.notAfter)
		if valid {
			if !fresh && stale == nil {
				a.renewInBackground(s, now)
			}
			if fresh || stale == nil {
				cur.refs++
				a.mu.Unlock()
				return cur, nil
			}
		}
	}
	if stale != nil {
		if s.forced && within(now, s.forcedAt, renewFloor) {
			a.mu.Unlock()
			return nil, s.refused
		}
		s.forced, s.forcedAt = true, now
		if s.cur == stale {
			if done := a.retire(s); done != nil {
				defer done.close()
			}
		}
	} else if s.failed && within(now, s.failedAt, renewFloor) {
		err := s.failedWith
		a.mu.Unlock()
		return nil, err
	}
	a.mu.Unlock()

	if err := a.take(ctx, s.turn); err != nil {
		return nil, err
	}
	defer func() { <-s.turn }()
	a.mu.Lock()
	// Another attempt may have ended while this caller waited.
	if cur := s.cur; cur != nil && cur != stale && !a.closed {
		if valid, _ := lifeState(a.now(), cur.notBefore, cur.notAfter); valid {
			cur.refs++
			a.mu.Unlock()
			return cur, nil
		}
	}
	a.mu.Unlock()
	bounded, cancel := context.WithTimeout(ctx, a.socketTimeout)
	defer cancel()
	e, err := s.obtain(bounded)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = ErrSocket // the bound of the socket, not the caller's
	}
	return a.install(s, e, err, true)
}

// renewInBackground starts a renewal while the held entry still serves,
// unless one runs or the last attempt failed within renewFloor. It is
// called with Access.mu held.
func (a *Access) renewInBackground(s *slot, now time.Time) {
	if s.renewing || (s.failed && within(now, s.failedAt, renewFloor)) {
		return
	}
	s.renewing = true
	a.bg.Add(1)
	go func() {
		defer a.bg.Done()
		defer func() {
			a.mu.Lock()
			s.renewing = false
			a.mu.Unlock()
		}()
		select {
		case s.turn <- struct{}{}:
		case <-a.base.Done():
			return
		}
		defer func() { <-s.turn }()
		ctx, cancel := context.WithTimeout(a.base, a.socketTimeout)
		defer cancel()
		e, err := s.obtain(ctx)
		if errors.Is(err, context.DeadlineExceeded) && a.base.Err() == nil {
			err = ErrSocket
		}
		_, _ = a.install(s, e, err, false)
	}()
}

// install stores what an attempt gave, or its failure. hold says whether
// the caller takes a reference to the new entry.
func (a *Access) install(s *slot, e *entry, err error, hold bool) (*entry, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		if e != nil {
			e.close()
		}
		return nil, ErrClosed
	}
	if err != nil {
		// A context that ended is the caller's, not a failure of the
		// machine; it is not paced.
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			s.failed, s.failedAt, s.failedWith = true, a.now(), err
		}
		a.mu.Unlock()
		return nil, err
	}
	s.failed, s.failedWith = false, nil
	closeOld := a.retire(s)
	s.cur = e
	if hold {
		e.refs++
	}
	a.mu.Unlock()
	if closeOld != nil {
		closeOld.close()
	}
	return e, nil
}

// retire takes the held entry out of service; it returns it when it is to
// be closed now. Called with Access.mu held.
func (a *Access) retire(s *slot) *entry {
	old := s.cur
	s.cur = nil
	if old == nil {
		return nil
	}
	old.retired = true
	if old.refs == 0 {
		return old
	}
	return nil
}

func (a *Access) release(e *entry) {
	a.mu.Lock()
	e.refs--
	closeNow := e.retired && e.refs == 0
	a.mu.Unlock()
	if closeNow {
		e.close()
	}
}

// take waits for a turn, for the context, or at most turnWait; a wait that
// runs out means another's attempt did not end: the socket does not
// answer.
func (a *Access) take(ctx context.Context, turn chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	wait := a.turnWait
	a.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return ErrSocket
	}
}
