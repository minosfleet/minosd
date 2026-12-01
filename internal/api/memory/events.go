package memory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// ---------------------------------------------------------------------------
// Operations

var operationSorts = map[server.OperationSort]sortSpec[server.Operation]{
	server.OperationSortCreatedAt:      {key: func(o server.Operation) string { return timeKey(o.CreatedAt) }},
	server.OperationSortMinusCreatedAt: {key: func(o server.Operation) string { return timeKey(o.CreatedAt) }, desc: true},
}

// ListOperations lists operations.
func (s *Server) ListOperations(_ context.Context, req server.ListOperationsRequestObject) (server.ListOperationsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.OperationSortMinusCreatedAt)
	}
	var items []server.Operation
	for _, o := range s.operations {
		if anyOf(p.Kind, o.Kind) && anyOf(p.State, o.State) && anyOf(p.TargetId, o.TargetId) {
			items = append(items, clone(*o))
		}
	}
	page, next, err := paginate(items, func(o server.Operation) string { return o.Id }, operationSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListOperations400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListOperations200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetOperation reads the state of an operation.
func (s *Server) GetOperation(_ context.Context, req server.GetOperationRequestObject) (server.GetOperationResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	o, ok := s.operations[req.Id]
	if !ok {
		return server.GetOperation404ApplicationProblemPlusJSONResponse(problem(404, "no such operation")), nil
	}
	return server.GetOperation200JSONResponse(clone(*o)), nil
}

// ---------------------------------------------------------------------------
// The event stream

// KeepAlive is how often the stream sends a comment line while nothing
// happens.
const KeepAlive = 15 * time.Second

// event is one server-sent event, already encoded.
type event struct {
	seq  uint64
	kind server.ResourceKind
	data []byte
}

// eventLog keeps the most recent events, so that a client can resume after a
// dropped connection, and wakes the streams when one is added.
//
// An event id is "<epoch>-<seq>": the epoch is random and new each time the
// process starts, the sequence counts from 1 in that process. The sequence
// alone would start again at 0 after a restart, and once it passed a
// client's old id the client would resume without a reset and miss what
// happened in between; an id of another epoch gets a reset instead.
type eventLog struct {
	mu      sync.Mutex
	epoch   string
	seq     uint64
	keep    int
	recent  []event
	waiters map[chan struct{}]struct{}
}

func newEventLog(keep int) *eventLog {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return &eventLog{epoch: hex.EncodeToString(b), keep: keep, waiters: map[chan struct{}]struct{}{}}
}

// id renders the id of the event with sequence number seq.
func (l *eventLog) id(seq uint64) string { return l.epoch + "-" + strconv.FormatUint(seq, 10) }

// parse returns the sequence number of an id this log sent; ok is false for
// an id of another epoch, an id it has not sent yet, or anything else.
func (l *eventLog) parse(id string) (seq uint64, ok bool) {
	epoch, n, found := strings.Cut(id, "-")
	if !found || epoch != l.epoch {
		return 0, false
	}
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || seq > l.current() {
		return 0, false
	}
	return seq, true
}

func (l *eventLog) publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string) {
	e := server.ResourceEvent{Kind: kind, Id: id, Action: action}
	if clusterID != "" {
		e.ClusterId = ptr(clusterID)
	}
	data, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	l.recent = append(l.recent, event{seq: l.seq, kind: kind, data: data})
	if len(l.recent) > l.keep {
		l.recent = slices.Delete(l.recent, 0, len(l.recent)-l.keep)
	}
	for w := range l.waiters {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// after returns the events after seq. complete is false when some of them
// are no longer kept.
func (l *eventLog) after(seq uint64) (events []event, last uint64, complete bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	complete = seq >= l.seq || (len(l.recent) > 0 && l.recent[0].seq <= seq+1)
	for _, e := range l.recent {
		if e.seq > seq {
			events = append(events, e)
		}
	}
	return events, max(seq, l.seq), complete
}

func (l *eventLog) current() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seq
}

func (l *eventLog) wait() (chan struct{}, func()) {
	w := make(chan struct{}, 1)
	l.mu.Lock()
	l.waiters[w] = struct{}{}
	l.mu.Unlock()
	return w, func() {
		l.mu.Lock()
		delete(l.waiters, w)
		l.mu.Unlock()
	}
}

// FirstEventID is the Last-Event-ID that resumes from the first event this
// server sent: what a client that connected before anything happened would
// send. It exists for tests, which have no such client.
func (s *Server) FirstEventID() string { return s.events.id(0) }

// StreamEvents streams live updates until the client goes away.
func (s *Server) StreamEvents(ctx context.Context, req server.StreamEventsRequestObject) (server.StreamEventsResponseObject, error) {
	var kinds []server.ResourceKind
	if req.Params.Kind != nil {
		kinds = *req.Params.Kind
	}
	start := s.events.current()
	reset := false
	if req.Params.LastEventID != nil {
		if n, ok := s.events.parse(*req.Params.LastEventID); ok {
			start = n
		} else {
			reset = true
		}
	}

	r, w := io.Pipe()
	go func() {
		err := s.stream(ctx, w, start, reset, kinds)
		_ = w.CloseWithError(err)
	}()
	return server.StreamEvents200TexteventStreamResponse{
		Body:    r,
		Headers: server.StreamEvents200ResponseHeaders{CacheControl: "no-store"},
	}, nil
}

func (s *Server) stream(ctx context.Context, w io.Writer, seq uint64, reset bool, kinds []server.ResourceKind) error {
	wake, stop := s.events.wait()
	defer stop()
	tick := time.NewTicker(KeepAlive)
	defer tick.Stop()

	// The first write sends the response headers to the client at once.
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return err
	}
	for {
		events, last, complete := s.events.after(seq)
		if reset || !complete {
			data, _ := json.Marshal(server.ResetEvent{Reason: "the events after the given Last-Event-ID are no longer kept"})
			if _, err := fmt.Fprintf(w, "id: %s\nevent: reset\ndata: %s\n\n", s.events.id(last), data); err != nil {
				return err
			}
			reset, seq = false, last
			continue
		}
		for _, e := range events {
			if len(kinds) > 0 && !slices.Contains(kinds, e.kind) {
				continue
			}
			if _, err := fmt.Fprintf(w, "id: %s\nevent: resource\ndata: %s\n\n", s.events.id(e.seq), e.data); err != nil {
				return err
			}
		}
		seq = last
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-tick.C:
			if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
				return err
			}
		}
	}
}
