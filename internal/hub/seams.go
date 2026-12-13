package hub

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// The seams along which the hub grows from one process to several replicas.
// Each has the implementation one process needs; a second one comes with
// high availability.

// AgentRegistry records which replica of the hub holds the connection of
// which cluster's agent, so that a replica that needs an agent knows where
// to ask. The first implementation keeps the answers in this process;
// the agent link does not register its agents in it yet.
type AgentRegistry interface {
	// Register records that replica holds the agent of the cluster,
	// replacing an earlier holder.
	Register(ctx context.Context, clusterID, replica string) error

	// Unregister removes the record, when replica is still the holder.
	Unregister(ctx context.Context, clusterID, replica string) error

	// Holder returns the replica that holds the agent of the cluster; ok is
	// false when no replica does.
	Holder(ctx context.Context, clusterID string) (replica string, ok bool, err error)
}

// LocalRegistry is an AgentRegistry in the memory of one process.
type LocalRegistry struct {
	mu      sync.Mutex
	holders map[string]string
}

var _ AgentRegistry = (*LocalRegistry)(nil)

// NewLocalRegistry returns an empty registry.
func NewLocalRegistry() *LocalRegistry { return &LocalRegistry{holders: map[string]string{}} }

func (r *LocalRegistry) Register(_ context.Context, clusterID, replica string) error {
	if clusterID == "" || replica == "" {
		return errors.New("registry: a cluster and a replica are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holders[clusterID] = replica
	return nil
}

func (r *LocalRegistry) Unregister(_ context.Context, clusterID, replica string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.holders[clusterID] == replica {
		delete(r.holders, clusterID)
	}
	return nil
}

func (r *LocalRegistry) Holder(_ context.Context, clusterID string) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	replica, ok := r.holders[clusterID]
	return replica, ok, nil
}

// Refresher asks the agent of a cluster for a full report now. The agent
// link will provide it; it has no such call yet.
type Refresher interface {
	Refresh(ctx context.Context, clusterID string) error
}

// errNoGateway is why a refresh fails while the agent link cannot ask an
// agent for anything.
var errNoGateway = errors.New("this hub cannot ask an agent for a report yet: the agent link has no such call")

// noRefresh stands where the link's refresh will be.
type noRefresh struct{}

func (noRefresh) Refresh(context.Context, string) error { return errNoGateway }

// Elector decides which replica runs a job that must run in one place.
type Elector interface {
	// Lead calls run each time this replica becomes the leader of the job,
	// with a context that ends when it stops being the leader. It returns
	// when ctx ends.
	Lead(ctx context.Context, job string, run func(ctx context.Context))
}

// LeaseElector elects through a lease in the store: a row that names the
// holder and when its hold runs out. The holder renews it; when it stops,
// another replica takes the lease after it has run out. The times are those
// of the replicas' own clocks, so the replicas' clocks must agree to well
// within the length of a lease.
type LeaseElector struct {
	Store  store.Store
	Holder string
	Log    *slog.Logger

	// TTL is how long a lease lasts without renewal; Renew how often the
	// holder renews and the others try.
	TTL   time.Duration
	Renew time.Duration

	// OnChange, when set, is told when this replica starts or stops
	// leading a job.
	OnChange func(job string, leading bool)
}

var _ Elector = (*LeaseElector)(nil)

// leadership is one stretch of leading a job.
type leadership struct {
	stop context.CancelFunc
	done chan struct{}
}

func (e *LeaseElector) Lead(ctx context.Context, job string, run func(ctx context.Context)) {
	var leading *leadership
	stop := func() {
		if leading == nil {
			return
		}
		leading.stop()
		<-leading.done
		leading = nil
		if e.OnChange != nil {
			e.OnChange(job, false)
		}
	}
	defer func() {
		stop()
		// Give the lease back, so that another replica need not wait for
		// it to run out. The context has ended; this takes a moment more.
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = e.Store.Write(release, func(q store.Queries) error {
			_, err := q.ReleaseLease(release, job, e.Holder)
			return err
		})
	}()
	tick := time.NewTicker(e.Renew)
	defer tick.Stop()
	for {
		now := time.Now()
		held := false
		err := e.Store.Write(ctx, func(q store.Queries) (err error) {
			held, err = q.AcquireLease(ctx, job, e.Holder, store.Micros(now), store.Micros(now.Add(e.TTL)))
			return err
		})
		switch {
		case err != nil:
			// Without the store nobody can tell who leads: stop.
			if ctx.Err() == nil {
				e.Log.ErrorContext(ctx, "leader election: the lease could not be read or written", "job", job, "error", err.Error())
			}
			stop()
		case !held:
			stop()
		case leading == nil:
			leading = e.start(ctx, run)
			if e.OnChange != nil {
				e.OnChange(job, true)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (e *LeaseElector) start(ctx context.Context, run func(ctx context.Context)) *leadership {
	leadCtx, cancel := context.WithCancel(ctx)
	l := &leadership{stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		run(leadCtx)
	}()
	return l
}
