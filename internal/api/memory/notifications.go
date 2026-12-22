package memory

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/minosfleet/minosd/internal/api/server"
)

// notificationsKept is how many notifications the server keeps, as the hub.
const notificationsKept = 1000

// notify records a notification of a cluster and announces it. The server
// has one caller, whose read mark is readMark.
func (s *Server) notify(clusterID string, kind server.NotificationKind, outcome *server.NotificationOutcome, requestID *string) {
	s.noteSeq++
	n := server.Notification{Id: strconv.FormatInt(s.noteSeq, 10), Sequence: s.noteSeq, At: s.now(), ClusterId: clusterID, Kind: kind,
		Outcome: outcome, ApplyRequestId: requestID}
	s.notifications = append(s.notifications, n)
	if len(s.notifications) > notificationsKept {
		s.notifications = slices.Delete(s.notifications, 0, len(s.notifications)-notificationsKept)
	}
	s.events.publish(server.ResourceKindNotification, n.Id, server.Created, clusterID)
}

// notifyApplyEnded records the end of an apply request, with the word the
// hub gives it.
func (s *Server) notifyApplyEnded(r *server.ApplyRequest) {
	o := server.NotificationFailed
	switch {
	case r.State == server.ApplyDone:
		o = server.NotificationSucceeded
	case r.State == server.ApplyCanceled:
		o = server.NotificationCanceled
	case r.Reason == nil:
	case *r.Reason == server.ApplyReasonAgentLost:
		o = server.NotificationStopped
	case slices.Contains([]server.ApplyRequestReason{server.ApplyReasonUnreachable, server.ApplyReasonMembersUnknown,
		server.ApplyReasonTooManyMachines, server.ApplyReasonBusy, server.ApplyReasonIntentChanged, server.ApplyReasonIntentRefused,
		server.ApplyReasonAgentObserves, server.ApplyReasonNotTaken, server.ApplyReasonChosenMachineGone, server.ApplyReasonAgentCannotChoose,
		server.ApplyReasonAgentCannotLayer, server.ApplyReasonAgentCannotRemove, server.ApplyReasonMachineLayerUnresolved,
		server.ApplyReasonAgentCannotBatch}, *r.Reason) && r.StartedAt == nil:
		// Refused only when the run never began; a run that began and
		// ended so is failed.
		o = server.NotificationRefused
	}
	s.notify(r.ClusterId, server.NotificationApplyEnded, &o, ptr(r.Id))
}

// forgetNotifications removes the notifications of a deleted cluster.
func (s *Server) forgetNotifications(clusterID string) {
	s.notifications = slices.DeleteFunc(s.notifications, func(n server.Notification) bool { return n.ClusterId == clusterID })
}

var notificationSorts = map[server.NotificationSort]sortSpec[server.Notification]{
	server.NotificationAscending:  {key: func(n server.Notification) string { return fmt.Sprintf("%020d", n.Sequence) }},
	server.NotificationDescending: {key: func(n server.Notification) string { return fmt.Sprintf("%020d", n.Sequence) }, desc: true},
}

// ListNotifications lists the notifications, newest first by default.
func (s *Server) ListNotifications(_ context.Context, req server.ListNotificationsRequestObject) (server.ListNotificationsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.NotificationDescending)
	}
	items := clone(s.notifications)
	page, next, err := paginate(items, func(n server.Notification) string { return n.Id }, notificationSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListNotifications400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListNotifications200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

func (s *Server) readMarkView() server.NotificationReadMark {
	var unread int32
	for _, n := range s.notifications {
		if n.Sequence > s.readMark {
			unread++
		}
	}
	shown := s.newestUpTo(s.readMark)
	return server.NotificationReadMark{ReadThrough: shown, Unread: unread, Etag: "m" + strconv.FormatInt(shown, 10)}
}

// newestUpTo is the newest notification kept that is not above limit, 0 when
// there is none: the mark is shown and set on notifications, as the hub does.
func (s *Server) newestUpTo(limit int64) (newest int64) {
	for _, n := range s.notifications {
		if n.Sequence <= limit {
			newest = max(newest, n.Sequence)
		}
	}
	return newest
}

// GetNotificationReadMark reads the one caller's read mark.
func (s *Server) GetNotificationReadMark(_ context.Context, _ server.GetNotificationReadMarkRequestObject) (server.GetNotificationReadMarkResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.readMarkView()
	return server.GetNotificationReadMark200JSONResponse{Body: m, Headers: server.GetNotificationReadMark200ResponseHeaders{ETag: quoteETag(m.Etag)}}, nil
}

// ReplaceNotificationReadMark moves the read mark forward.
func (s *Server) ReplaceNotificationReadMark(_ context.Context, req server.ReplaceNotificationReadMarkRequestObject) (server.ReplaceNotificationReadMarkResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Body == nil {
		return server.ReplaceNotificationReadMark400ApplicationProblemPlusJSONResponse(problem(400, "the request has no body")), nil
	}
	cur, to := s.readMarkView(), s.newestUpTo(req.Body.ReadThrough)
	if !matchesIfMatch(req.Params.IfMatch, cur.Etag) && cur.ReadThrough < to {
		return server.ReplaceNotificationReadMark412ApplicationProblemPlusJSONResponse(problem(412, "the read mark changed since it was read; read it again")), nil
	}
	s.readMark = max(s.readMark, to)
	m := s.readMarkView()
	return server.ReplaceNotificationReadMark200JSONResponse{Body: m, Headers: server.ReplaceNotificationReadMark200ResponseHeaders{ETag: quoteETag(m.Etag)}}, nil
}
