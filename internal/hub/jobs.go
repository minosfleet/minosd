package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// Jobs is the background work of the hub, run by one replica at a time: it
// carries out the long-running operations the API records, and deletes what
// has run out.
type Jobs struct {
	Store     store.Store
	Events    events.Publisher
	Refresher Refresher
	Log       *slog.Logger

	// Poll is how often pending operations are looked for when nothing
	// wakes the jobs; Wake wakes them at once.
	Poll time.Duration
	Wake <-chan struct{}

	// Sweep is how often what has run out is deleted; SessionIdle and
	// IdempotencyTTL say what has.
	Sweep          time.Duration
	SessionIdle    time.Duration
	IdempotencyTTL time.Duration

	// EmptyLog, when set, is called after every sweep: it takes what was
	// dropped out of the log the store keeps next to its file.
	EmptyLog func(context.Context) error

	// OnFinished, when set, is told of every operation that finished.
	OnFinished func(kind, state string)

	// Audit records the end of an apply request the sweep ends; nil
	// records none. ApplyLost overrides apiserver.ApplyLost.
	Audit     *audit.Recorder
	ApplyLost time.Duration
}

// Run works until ctx ends.
func (j *Jobs) Run(ctx context.Context) {
	j.abandon(ctx)
	poll := time.NewTicker(j.Poll)
	defer poll.Stop()
	sweep := time.NewTicker(j.Sweep)
	defer sweep.Stop()
	j.sweep(ctx)
	for {
		j.operations(ctx)
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-j.Wake:
		case <-sweep.C:
			j.sweep(ctx)
		}
	}
}

func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// finish writes the end of an operation.
func (j *Jobs) finish(ctx context.Context, op store.Operation, failure *server.Problem) {
	op.State, op.UpdatedAt, op.Error = string(server.OperationStateSucceeded), store.Micros(now()), sql.NullString{}
	if failure != nil {
		b, _ := json.Marshal(failure)
		op.State, op.Error = string(server.OperationStateFailed), sql.NullString{String: string(b), Valid: true}
	}
	if err := j.Store.Write(ctx, func(q store.Queries) error {
		_, err := q.UpdateOperation(ctx, op)
		return err
	}); err != nil {
		j.Log.ErrorContext(ctx, "the end of an operation could not be written", "operation", op.ID, "error", err.Error())
		return
	}
	j.Events.Publish(server.ResourceKindOperation, op.ID, server.Updated, op.TargetID)
	if j.OnFinished != nil {
		j.OnFinished(op.Kind, op.State)
	}
}

// abandon fails the operations a former leader left running: nobody is
// carrying them out any more, and a client that polls one must see an end.
func (j *Jobs) abandon(ctx context.Context) {
	var left []store.Operation
	if err := j.Store.Read(ctx, func(q store.Queries) (err error) {
		left, err = q.ListOperationsInState(ctx, string(server.OperationStateRunning))
		return err
	}); err != nil {
		j.Log.ErrorContext(ctx, "operations left running could not be read", "error", err.Error())
		return
	}
	for _, op := range left {
		j.finish(ctx, op, ptr(httpapi.Problem(http.StatusServiceUnavailable, "the hub stopped while it carried out the operation; start it again")))
	}
}

func ptr[T any](v T) *T { return &v }

// operations carries out the pending operations, oldest first.
func (j *Jobs) operations(ctx context.Context) {
	var pending []store.Operation
	if err := j.Store.Read(ctx, func(q store.Queries) (err error) {
		pending, err = q.ListOperationsInState(ctx, string(server.OperationStatePending))
		return err
	}); err != nil {
		if ctx.Err() == nil {
			j.Log.ErrorContext(ctx, "pending operations could not be read", "error", err.Error())
		}
		return
	}
	for _, op := range pending {
		if ctx.Err() != nil {
			return
		}
		op.State, op.UpdatedAt = string(server.OperationStateRunning), store.Micros(now())
		if err := j.Store.Write(ctx, func(q store.Queries) error {
			_, err := q.UpdateOperation(ctx, op)
			return err
		}); err != nil {
			j.Log.ErrorContext(ctx, "an operation could not be started", "operation", op.ID, "error", err.Error())
			continue
		}
		j.Events.Publish(server.ResourceKindOperation, op.ID, server.Updated, op.TargetID)
		j.finish(ctx, op, j.carryOut(ctx, op))
	}
}

// carryOut does the work of one operation and returns why it failed, or nil.
func (j *Jobs) carryOut(ctx context.Context, op store.Operation) *server.Problem {
	if op.Kind != string(server.Refresh) || op.TargetType != "clusters" {
		return ptr(httpapi.Problem(http.StatusNotImplemented, "this hub does not know how to carry out the operation"))
	}
	var cluster store.Cluster
	err := j.Store.Read(ctx, func(q store.Queries) (err error) {
		cluster, err = q.GetCluster(ctx, op.TargetID)
		return err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		return ptr(httpapi.Problem(http.StatusNotFound, "the cluster was detached during the refresh"))
	case err != nil:
		j.Log.ErrorContext(ctx, "refresh: the cluster could not be read", "operation", op.ID, "error", err.Error())
		return ptr(httpapi.Problem(http.StatusInternalServerError, "internal error"))
	case cluster.AttachmentState != string(server.AttachmentStateConnected):
		return ptr(httpapi.Problem(http.StatusConflict, "the cluster has no connected agent"))
	}
	if err := j.Refresher.Refresh(ctx, op.TargetID); err != nil {
		j.Log.WarnContext(ctx, "refresh failed", "operation", op.ID, "cluster", op.TargetID, "error", err.Error())
		if errors.Is(err, errNoGateway) {
			return ptr(httpapi.Problem(http.StatusServiceUnavailable, errNoGateway.Error()))
		}
		return ptr(httpapi.Problem(http.StatusBadGateway, "the agent of the cluster did not answer the refresh"))
	}
	return nil
}

// operationsKept is how long a finished operation is kept, as the contract
// says at Operation.
const operationsKept = 30 * 24 * time.Hour

// sweep deletes sessions and login tokens that have ended, answers kept for
// retries that are past their time and operations finished long ago, and ends the apply requests, agent updates and
// upgrade requests that waited too long.
func (j *Jobs) sweep(ctx context.Context) {
	t := now()
	var logins []string
	if err := j.Store.Write(ctx, func(q store.Queries) (err error) {
		if _, err := q.DeleteExpiredSessions(ctx, store.Micros(t), store.Micros(t.Add(-j.SessionIdle))); err != nil {
			return err
		}
		if logins, err = q.DeleteExpiredLoginTokens(ctx, store.Micros(t)); err != nil {
			return err
		}
		if _, err = q.DeleteFinishedOperationsBefore(ctx, store.Micros(t.Add(-operationsKept))); err != nil {
			return err
		}
		_, err = q.DeleteIdempotencyKeysBefore(ctx, store.Micros(t.Add(-j.IdempotencyTTL)))
		return err
	}); err == nil {
		for _, id := range logins {
			j.Events.Publish(server.ResourceKindToken, id, server.Deleted, "")
		}
	} else if ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "what has run out could not be deleted", "error", err.Error())
	}
	// An apply request the agent did not take, or stopped speaking of,
	// ends also when nobody touches its cluster.
	if err := apiserver.SweepApplyRequests(ctx, j.Store, j.Audit, j.Events, j.ApplyLost, t); err != nil && ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "apply requests that waited too long could not be ended", "error", err.Error())
	}
	// So does an agent update.
	if err := apiserver.SweepAgentUpdates(ctx, j.Store, j.Audit, j.Events, 0, t); err != nil && ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "agent updates that waited too long could not be ended", "error", err.Error())
	}
	// A config import the agent did not read fails, and the values of a
	// read past its hour go.
	if err := apiserver.SweepConfigImports(ctx, j.Store, j.Events, 0, t); err != nil && ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "config imports could not be swept", "error", err.Error())
	}
	// So does an upgrade request.
	if err := apiserver.SweepUpgradeRequests(ctx, j.Store, j.Audit, j.Events, 0, j.ApplyLost, t); err != nil && ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "upgrade requests that waited too long could not be ended", "error", err.Error())
	}
	// And a check of an upgrade; an answer past its hour goes.
	if err := apiserver.SweepUpgradeChecks(ctx, j.Store, j.Events, t); err != nil && ctx.Err() == nil {
		j.Log.ErrorContext(ctx, "checks of upgrades could not be swept", "error", err.Error())
	}
	if j.EmptyLog != nil {
		if err := j.EmptyLog(ctx); err != nil && ctx.Err() == nil {
			j.Log.WarnContext(ctx, "the store's log could not be emptied: what was dropped stays in it until the next sweep", "error", err.Error())
		}
	}
}
