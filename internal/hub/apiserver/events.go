package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// ---------------------------------------------------------------------------
// Operations

var operationSorts = map[server.OperationSort]sortSpec[server.Operation]{
	server.OperationSortCreatedAt:      {key: func(o server.Operation) string { return timeKey(o.CreatedAt) }},
	server.OperationSortMinusCreatedAt: {key: func(o server.Operation) string { return timeKey(o.CreatedAt) }, desc: true},
}

// operationVisible reports whether the caller may see an operation: one on a
// cluster they may read.
func operationVisible(ctx context.Context, o store.Operation) bool {
	return o.TargetType == "clusters" && canSee(ctx, o.TargetID)
}

// ListOperations lists the operations on the clusters the caller may see.
func (s *Server) ListOperations(ctx context.Context, req server.ListOperationsRequestObject) (server.ListOperationsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.OperationSortMinusCreatedAt)
	}
	var items []server.Operation
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListOperations(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !operationVisible(ctx, row) {
				continue
			}
			o, err := operationView(row)
			if err != nil {
				return err
			}
			if anyOf(p.Kind, o.Kind) && anyOf(p.State, o.State) && anyOf(p.TargetId, o.TargetId) {
				items = append(items, o)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(items, func(o server.Operation) string { return o.Id }, operationSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListOperations400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListOperations200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetOperation reads the state of an operation.
func (s *Server) GetOperation(ctx context.Context, req server.GetOperationRequestObject) (resp server.GetOperationResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetOperation(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !operationVisible(ctx, row)) {
			resp = server.GetOperation404ApplicationProblemPlusJSONResponse(problem(404, "no such operation"))
			return nil
		}
		if err != nil {
			return err
		}
		o, err := operationView(row)
		if err != nil {
			return err
		}
		resp = server.GetOperation200JSONResponse(o)
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// The event stream

// FirstEventID is the Last-Event-ID that resumes from the first event this
// server sent: what a client that connected before anything happened would
// send. It exists for tests, which have no such client.
func (s *Server) FirstEventID() string { return s.events.ID(0) }

// eventVisible reports whether a principal may be told of an event. An event
// about something of a cluster goes to those who may read the cluster. An
// event about access (users, role bindings, tokens, the audit log) names no
// cluster and goes to those who manage access.
func eventVisible(p *auth.Principal, e events.Event) bool {
	if e.ClusterID != "" {
		return p.RoleOn(e.ClusterID) >= auth.Viewer
	}
	return p.FleetRole() >= auth.Admin
}

// StreamEvents streams live updates until the client goes away or its
// credential stops working.
func (s *Server) StreamEvents(ctx context.Context, req server.StreamEventsRequestObject) (server.StreamEventsResponseObject, error) {
	p := auth.From(ctx)
	if p == nil {
		return server.StreamEvents403ApplicationProblemPlusJSONResponse(problem(403, "this credential does not allow the operation")), nil
	}
	var kinds []server.ResourceKind
	if req.Params.Kind != nil {
		kinds = *req.Params.Kind
	}
	start := s.events.Current()
	reset := false
	if req.Params.LastEventID != nil {
		if n, ok := s.events.Parse(*req.Params.LastEventID); ok {
			start = n
		} else {
			reset = true
		}
	}

	r, w := io.Pipe()
	go func() {
		err := s.stream(ctx, w, p, start, reset, kinds)
		_ = w.CloseWithError(err)
	}()
	return server.StreamEvents200TexteventStreamResponse{
		Body:    r,
		Headers: server.StreamEvents200ResponseHeaders{CacheControl: "no-store"},
	}, nil
}

func (s *Server) stream(ctx context.Context, w io.Writer, p *auth.Principal, seq uint64, reset bool, kinds []server.ResourceKind) error {
	wake, stop := s.events.Wait()
	defer stop()
	tick := time.NewTicker(s.keepAlive)
	defer tick.Stop()

	// The first write sends the response headers to the client at once.
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return err
	}
	regranted := false
	for {
		evs, last, complete := s.events.After(seq)
		if reset || regranted || !complete {
			why := "the events after the given Last-Event-ID are no longer kept"
			if regranted {
				why = "the clusters this credential may read changed"
			}
			data, _ := json.Marshal(server.ResetEvent{Reason: why})
			if _, err := fmt.Fprintf(w, "id: %s\nevent: reset\ndata: %s\n\n", s.events.ID(last), data); err != nil {
				return err
			}
			reset, regranted, seq = false, false, last
			continue
		}
		for _, e := range evs {
			if (len(kinds) > 0 && !slices.Contains(kinds, e.Kind)) || !eventVisible(p, e) {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %s\nevent: resource\ndata: %s\n\n", s.events.ID(e.Seq), e.Data); err != nil {
				return err
			}
		}
		seq = last
		select {
		case <-ctx.Done():
			return nil
		case <-s.done:
			return nil
		case <-wake:
		case <-tick.C:
			// The credential was checked when the stream was opened;
			// it is checked again here, so that a stream does not
			// outlive a revoked token, an ended session or a removed
			// grant by more than one interval.
			fresh, err := s.auth.Revalidate(ctx, p)
			if err != nil {
				// The stream ends: the credential no longer works (the
				// client's next request is refused, 401), or it could not
				// be checked (the next request gets 503 while the store
				// fails).
				return nil
			}
			// The events until now were held to the grants of before:
			// those of a cluster that came under them since were not
			// said.
			regranted = !reflect.DeepEqual(p.Grants, fresh.Grants)
			p = fresh
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return err
			}
		}
	}
}
