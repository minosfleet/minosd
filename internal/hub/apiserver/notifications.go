package apiserver

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// The notifications of the bell: a closed list of events the hub saw, each
// recorded where the hub already decides it (the end of an apply request,
// the attachment watcher, the agent's goodbye), in the transaction that
// decides it or right after. A notification is the hub's own record: a
// cluster id, a kind, an outcome word and a request id, never a text or a
// value of a cluster. Whoever may read its cluster sees it, decided at each
// read with the rule of the list of clusters (canSee).
//
// Every hub process may notice the same event: the key of a notification is
// made from stored data only, so that each writes the same key, and the
// store keeps one row of it.

// The keys of the notifications, one form per kind. An apply request ends
// once; a cluster goes silent after one report time and comes back after
// it; a goodbye ends one session of the cluster.
func applyEndedKey(requestID, state string) string {
	return "applyEnded/" + requestID + "/" + state
}

func silenceKey(kind, clusterID string, lastSeen sql.NullInt64) string {
	at := "never"
	if lastSeen.Valid {
		at = strconv.FormatInt(lastSeen.Int64, 10)
	}
	return kind + "/" + clusterID + "/" + at
}

func goodbyeKey(clusterID string, epoch int64) string {
	return store.NotificationGoodbye + "/" + clusterID + "/" + strconv.FormatInt(epoch, 10)
}

// upgradeHeldKey is one pause of an upgrade request on a held drain: by the
// time the hub took it.
func upgradeHeldKey(requestID string, pausedAt int64) string {
	return store.NotificationUpgradeHeld + "/" + requestID + "/" + strconv.FormatInt(pausedAt, 10)
}

// upgradeHeldNotification is the notification of an upgrade request that
// paused on a held drain, at r.PausedAt.
func upgradeHeldNotification(r store.UpgradeRequest, now time.Time) store.Notification {
	return store.Notification{Key: upgradeHeldKey(r.ID, r.PausedAt.Int64), At: store.Micros(now), ClusterID: r.ClusterID, Kind: store.NotificationUpgradeHeld,
		UpgradeRequestID: sql.NullString{String: r.ID, Valid: true}}
}

// applyOutcome is the word of the bell for how an apply request ended:
// succeeded, canceled, refused when the request ended for one of the
// reasons that come before any machine and the agent never took it (started
// is false: the hub sets it at the agent's first report), stopped when the
// hub lost the agent, and failed for every other end: a request the agent
// took and that ended for one of those reasons too (the agent refused it, or
// was switched to observe in the middle of a rollout), and a reason this
// code does not know.
func applyOutcome(state, reason string, started bool) server.NotificationOutcome {
	switch server.ApplyRequestState(state) {
	case server.ApplyDone:
		return server.NotificationSucceeded
	case server.ApplyCanceled:
		return server.NotificationCanceled
	}
	switch server.ApplyRequestReason(reason) {
	case server.ApplyReasonUnreachable, server.ApplyReasonMembersUnknown, server.ApplyReasonTooManyMachines, server.ApplyReasonBusy,
		server.ApplyReasonIntentChanged, server.ApplyReasonIntentRefused, server.ApplyReasonAgentObserves, server.ApplyReasonNotTaken,
		server.ApplyReasonChosenMachineGone, server.ApplyReasonAgentCannotChoose, server.ApplyReasonAgentCannotLayer,
		server.ApplyReasonAgentCannotRemove, server.ApplyReasonMachineLayerUnresolved, server.ApplyReasonAgentCannotBatch:
		if started {
			return server.NotificationFailed
		}
		return server.NotificationRefused
	case server.ApplyReasonAgentLost:
		return server.NotificationStopped
	case server.ApplyReasonCanceled:
		return server.NotificationCanceled
	}
	return server.NotificationFailed
}

// applyEndedNotification is the notification of an apply request that came
// to its final state.
func applyEndedNotification(r store.ApplyRequest, now time.Time) store.Notification {
	return store.Notification{Key: applyEndedKey(r.ID, r.State), At: store.Micros(now), ClusterID: r.ClusterID, Kind: store.NotificationApplyEnded,
		Outcome:        sql.NullString{String: string(applyOutcome(r.State, r.Reason.String, r.StartedAt.Valid)), Valid: true},
		ApplyRequestID: sql.NullString{String: r.ID, Valid: true}}
}

// notify records n, inside the caller's transaction, unless the event is
// recorded already; a new one is announced in b, after the commit.
func notify(ctx context.Context, q store.Queries, b *events.Batch, n store.Notification) error {
	seq, err := q.InsertNotification(ctx, n)
	if err != nil {
		return fmt.Errorf("a notification: %w", err)
	}
	if seq > 0 && b != nil {
		b.Publish(server.ResourceKindNotification, strconv.FormatInt(seq, 10), server.Created, n.ClusterID)
	}
	return nil
}

// Goodbye is the agent link's hook for a goodbye that recorded its cluster
// detached: the notification of it, keyed by the session that ended, and
// its event for the streams of publisher().
func Goodbye(publisher func() events.Publisher) func(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (func(), error) {
	return func(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (func(), error) {
		b := &events.Batch{}
		if err := notify(ctx, q, b, store.Notification{Key: goodbyeKey(clusterID, epoch), At: store.Micros(now), ClusterID: clusterID,
			Kind: store.NotificationGoodbye}); err != nil {
			return nil, err
		}
		return func() {
			if publisher == nil {
				return
			}
			if p := publisher(); p != nil {
				b.Flush(p)
			}
		}, nil
	}
}

func notificationView(n store.Notification) server.Notification {
	v := server.Notification{Id: strconv.FormatInt(n.Seq, 10), Sequence: n.Seq, At: store.Time(n.At), ClusterId: n.ClusterID,
		Kind: server.NotificationKind(n.Kind)}
	if n.Outcome.Valid {
		v.Outcome = ptr(server.NotificationOutcome(n.Outcome.String))
	}
	if n.ApplyRequestID.Valid {
		v.ApplyRequestId = ptr(n.ApplyRequestID.String)
	}
	if n.UpgradeRequestID.Valid {
		v.UpgradeRequestId = ptr(n.UpgradeRequestID.String)
	}
	if n.IntentVersion.Valid {
		v.IntentVersion = ptr(n.IntentVersion.Int64)
	}
	if n.UpgradeKind.Valid {
		v.UpgradeKind = ptr(server.UpgradeKind(n.UpgradeKind.String))
		v.FromVersion, v.ToVersion = ptr(n.FromVersion.String), ptr(n.ToVersion.String)
	}
	return v
}

// visibleNotifications reads the notifications the caller of ctx may see:
// those of the clusters it may read, by the rule of the list of clusters.
func visibleNotifications(ctx context.Context, q store.Queries) ([]store.Notification, error) {
	rows, err := q.ListNotifications(ctx)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if canSee(ctx, r.ClusterID) {
			out = append(out, r)
		}
	}
	return out, nil
}

// seqKey orders sequence numbers as text.
func seqKey(n server.Notification) string { return fmt.Sprintf("%020d", n.Sequence) }

var notificationSorts = map[server.NotificationSort]sortSpec[server.Notification]{
	server.NotificationAscending:  {key: seqKey},
	server.NotificationDescending: {key: seqKey, desc: true},
}

// ListNotifications lists the notifications of the clusters the caller may
// read, newest first by default.
func (s *Server) ListNotifications(ctx context.Context, req server.ListNotificationsRequestObject) (server.ListNotificationsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.NotificationDescending)
	}
	var items []server.Notification
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := visibleNotifications(ctx, q)
		if err != nil {
			return err
		}
		for _, r := range rows {
			items = append(items, notificationView(r))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(items, func(n server.Notification) string { return n.Id }, notificationSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListNotifications400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListNotifications200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// markOwner is whose read mark the caller sets and reads: a person's, for a
// browser session and the token of their `minosctl login`, which stands for
// them; a token's own, for a token of the kind api. ok is false for a
// principal that is neither, which has no mark.
func markOwner(p *auth.Principal) (kind, id string, ok bool) {
	switch {
	case p == nil:
		return "", "", false
	case p.IsPerson() && p.UserID != "":
		return store.MarkOfUser, p.UserID, true
	case p.Kind == auth.KindToken && !p.Login && p.TokenID != "":
		return store.MarkOfToken, p.TokenID, true
	}
	return "", "", false
}

// markTag is the etag of a read mark: the number the caller is shown.
func markTag(through int64) string { return "m" + strconv.FormatInt(through, 10) }

// readMarkOf reads the caller's mark and counts what is newer. The mark it
// shows is the newest notification the caller may read now that the kept
// mark covers, 0 when there is none, and never the kept number itself: that
// one may stand on a notification of a cluster the caller may not read, or
// no longer may, and would tell of it.
func readMarkOf(ctx context.Context, q store.Queries, kind, id string) (server.NotificationReadMark, []store.Notification, error) {
	through, err := q.GetNotificationReadMark(ctx, kind, id)
	if err != nil {
		return server.NotificationReadMark{}, nil, err
	}
	rows, err := visibleNotifications(ctx, q)
	if err != nil {
		return server.NotificationReadMark{}, nil, err
	}
	var unread int32
	for _, r := range rows {
		if r.Seq > through {
			unread++
		}
	}
	shown := newestUpTo(rows, through)
	return server.NotificationReadMark{ReadThrough: shown, Unread: unread, Etag: markTag(shown)}, rows, nil
}

// newestUpTo is the largest sequence number of rows that is not above
// limit, 0 when there is none.
func newestUpTo(rows []store.Notification, limit int64) (newest int64) {
	for _, r := range rows {
		if r.Seq <= limit {
			newest = max(newest, r.Seq)
		}
	}
	return newest
}

const noMark = "this credential has no read mark"

// GetNotificationReadMark reads the caller's read mark.
func (s *Server) GetNotificationReadMark(ctx context.Context, _ server.GetNotificationReadMarkRequestObject) (server.GetNotificationReadMarkResponseObject, error) {
	kind, id, ok := markOwner(auth.From(ctx))
	if !ok {
		return server.GetNotificationReadMark403ApplicationProblemPlusJSONResponse(problem(403, noMark)), nil
	}
	var m server.NotificationReadMark
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		m, _, err = readMarkOf(ctx, q, kind, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return server.GetNotificationReadMark200JSONResponse{Body: m, Headers: server.GetNotificationReadMark200ResponseHeaders{ETag: quoteETag(m.Etag)}}, nil
}

// ReplaceNotificationReadMark moves the caller's read mark forward: to the
// larger of the kept one and the newest notification the caller may read
// that the one sent covers.
func (s *Server) ReplaceNotificationReadMark(ctx context.Context, req server.ReplaceNotificationReadMarkRequestObject) (server.ReplaceNotificationReadMarkResponseObject, error) {
	kind, id, ok := markOwner(auth.From(ctx))
	if !ok {
		return server.ReplaceNotificationReadMark403ApplicationProblemPlusJSONResponse(problem(403, noMark)), nil
	}
	if req.Body == nil {
		return server.ReplaceNotificationReadMark400ApplicationProblemPlusJSONResponse(problem(400, "the request has no body")), nil
	}
	var (
		m     server.NotificationReadMark
		stale bool
	)
	err := s.store.Write(ctx, func(q store.Queries) error {
		stale = false
		cur, visible, err := readMarkOf(ctx, q, kind, id)
		if err != nil {
			return err
		}
		// A mark is never set beyond the newest notification the caller may
		// read: a stray large number would otherwise hide every later one
		// for good, since the mark only moves forward.
		to := newestUpTo(visible, req.Body.ReadThrough)
		// A stale tag is refused unless the mark is already where the
		// request would put it, or beyond: then it has in effect
		// succeeded, and the same request sent twice answers the same.
		if !matchesIfMatch(req.Params.IfMatch, cur.Etag) && cur.ReadThrough < to {
			stale = true
			return nil
		}
		if _, err := q.RaiseNotificationReadMark(ctx, kind, id, to); err != nil {
			return err
		}
		m, _, err = readMarkOf(ctx, q, kind, id)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case stale:
		return server.ReplaceNotificationReadMark412ApplicationProblemPlusJSONResponse(problem(412, "the read mark changed since it was read; read it again")), nil
	}
	return server.ReplaceNotificationReadMark200JSONResponse{Body: m, Headers: server.ReplaceNotificationReadMark200ResponseHeaders{ETag: quoteETag(m.Etag)}}, nil
}
