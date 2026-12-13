// Package audit writes the hub's audit log: who changed what, who signed in
// and out, and what was denied or failed. The log is append-only: this
// package can add an entry and nothing else, the store has no query that
// changes one, and the database refuses a change of one.
//
// An entry never holds a request body, a credential or a value a caller
// typed in the place of an id: its strings are bounded and come from the
// contract (the operation, the collection), from the hub (ids, the request
// id) or are cut to a bound (the User-Agent).
package audit

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// The kinds of actor and the outcomes, as the contract names them.
const (
	ActorUser   = "user"
	ActorToken  = "token"
	ActorSystem = "system"

	OutcomeSuccess = "success"
	OutcomeDenied  = "denied"
	OutcomeFailed  = "failed"
)

// The longest strings an entry holds, as the contract bounds them.
const (
	maxAction    = 64
	maxActorID   = 128
	maxAddress   = 64
	maxUserAgent = 256
	maxType      = 64
	maxID        = 128
	maxRequestID = 128
	maxReason    = 256
)

// Entry is one entry to add.
type Entry struct {
	ActorKind string
	ActorID   string

	// Action is the operationId of an API call, or a name the hub's code
	// gives what it did on its own or as a step of a call ("signIn",
	// "signOut", "enableBootstrapAdmin", "endUpgradeRequest" and the like).
	Action string

	ResourceType string
	ResourceID   string

	Outcome string
	Status  int

	SourceAddress string
	UserAgent     string
	RequestID     string
	Reason        string
}

// Recorder adds entries to the audit log.
type Recorder struct {
	store  store.Store
	events events.Publisher
	log    *slog.Logger
	now    func() time.Time

	// OnFailure, when set, is called for every entry that could not be
	// written.
	OnFailure func()
}

// NewRecorder returns a recorder that writes to s and announces each entry
// on the event stream.
func NewRecorder(s store.Store, p events.Publisher, log *slog.Logger) *Recorder {
	return &Recorder{store: s, events: p, log: log, now: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }}
}

// writeTimeout bounds the write of one entry.
const writeTimeout = 5 * time.Second

// Record adds an entry. An entry that is not one the contract describes is
// refused, not repaired: a wrong entry in the audit log is worse than an
// error here.
//
// The entry is written whatever becomes of ctx: the context of a request is
// cancelled when its caller closes the connection, and the entry is the
// trail of something that caller has already done. The write has a time
// limit of its own instead.
func (r *Recorder) Record(ctx context.Context, e Entry) error {
	row, err := r.row(e)
	if err == nil {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		defer cancel()
		err = r.store.Write(wctx, func(q store.Queries) error { return q.InsertAuditEvent(wctx, row) })
	}
	if err != nil {
		// The entry is the trail of something that has already happened,
		// so the failure is made as loud as the hub can make it. The
		// entry itself is logged, which holds no secret.
		r.log.ErrorContext(ctx, "audit entry not written", "error", err.Error(), "action", e.Action, "actorKind", e.ActorKind,
			"actorId", e.ActorID, "outcome", e.Outcome, "status", e.Status, "requestId", e.RequestID)
		if r.OnFailure != nil {
			r.OnFailure()
		}
		return fmt.Errorf("audit: %w", err)
	}
	r.events.Publish(server.ResourceKindAuditEvent, row.ID, server.Created, "")
	return nil
}

// Within adds an entry inside a transaction the caller runs, so that the
// entry and the change it records are committed together or not at all. The
// caller calls announce once the transaction was committed, and never when
// it was not: the entry is then on the event stream, as Record puts it.
func (r *Recorder) Within(ctx context.Context, q store.Queries, e Entry) (announce func(), err error) {
	row, err := r.row(e)
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	if err := q.InsertAuditEvent(ctx, row); err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	return func() { r.events.Publish(server.ResourceKindAuditEvent, row.ID, server.Created, "") }, nil
}

func (r *Recorder) row(e Entry) (store.AuditEvent, error) {
	switch e.ActorKind {
	case ActorUser, ActorToken:
		if e.ActorID == "" {
			return store.AuditEvent{}, errors.New("an entry of a user or a token without its id")
		}
	case ActorSystem:
	default:
		// "anonymous" is in the contract for a hub without sign-in. This
		// one has sign-in, so an entry nobody can be named for is refused.
		return store.AuditEvent{}, fmt.Errorf("actor kind %q", e.ActorKind)
	}
	switch e.Outcome {
	case OutcomeSuccess, OutcomeDenied, OutcomeFailed:
	default:
		return store.AuditEvent{}, fmt.Errorf("outcome %q", e.Outcome)
	}
	if e.Status < 100 || e.Status > 599 {
		return store.AuditEvent{}, fmt.Errorf("status %d", e.Status)
	}
	// What comes from the hub or the contract must fit; it is never cut,
	// because part of an identifier names nothing.
	for what, v := range map[string]struct {
		s   string
		max int
	}{"action": {e.Action, maxAction}, "actor id": {e.ActorID, maxActorID}, "resource type": {e.ResourceType, maxType}, "resource id": {e.ResourceID, maxID}, "request id": {e.RequestID, maxRequestID}} {
		if len(v.s) > v.max || !utf8.ValidString(v.s) {
			return store.AuditEvent{}, fmt.Errorf("%s is longer than %d bytes or not text", what, v.max)
		}
	}
	if e.Action == "" {
		return store.AuditEvent{}, errors.New("an entry without an action")
	}
	if e.ResourceID != "" && e.ResourceType == "" {
		return store.AuditEvent{}, errors.New("an entry with an object and without its collection")
	}
	id, err := newID()
	if err != nil {
		return store.AuditEvent{}, err
	}
	opt := func(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
	return store.AuditEvent{
		ID:            id,
		Time:          store.Micros(r.now()),
		ActorKind:     e.ActorKind,
		ActorID:       opt(e.ActorID),
		SourceAddress: opt(Cut(e.SourceAddress, maxAddress)),
		UserAgent:     opt(Cut(e.UserAgent, maxUserAgent)),
		Action:        e.Action,
		ResourceType:  opt(e.ResourceType),
		ResourceID:    opt(e.ResourceID),
		RequestID:     opt(e.RequestID),
		Outcome:       e.Outcome,
		Status:        int64(e.Status),
		Reason:        opt(Cut(e.Reason, maxReason)),
	}, nil
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "au-" + hex.EncodeToString(b), nil
}

// OutcomeOf is the outcome an HTTP status stands for.
func OutcomeOf(status int) string {
	switch {
	case status == 401 || status == 403:
		return OutcomeDenied
	case status >= 400:
		return OutcomeFailed
	}
	return OutcomeSuccess
}

// Cut returns s as valid UTF-8 of at most max bytes, cut between characters.
func Cut(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
