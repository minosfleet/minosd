package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres/db"
)

// InsertNotification writes the notification unless its key is kept, then
// trims the table to the newest store.NotificationsKeptPerCluster of the
// cluster and the newest store.NotificationsKept of the hub.
func (a queries) InsertNotification(ctx context.Context, n store.Notification) (int64, error) {
	seq, err := a.q.InsertNotification(ctx, db.InsertNotificationParams{NaturalKey: n.Key, At: n.At, ClusterID: n.ClusterID, Kind: n.Kind,
		Outcome: n.Outcome, ApplyRequestID: n.ApplyRequestID, UpgradeRequestID: n.UpgradeRequestID,
		IntentVersion: n.IntentVersion, UpgradeKind: n.UpgradeKind, FromVersion: n.FromVersion, ToVersion: n.ToVersion})
	if errors.Is(err, sql.ErrNoRows) {
		// ON CONFLICT DO NOTHING: another write recorded the same event.
		return 0, nil
	}
	if err != nil {
		return 0, wrap(err)
	}
	if err := a.q.DeleteClusterNotificationsBeyond(ctx, db.DeleteClusterNotificationsBeyondParams{ClusterID: n.ClusterID, Keep: store.NotificationsKeptPerCluster}); err != nil {
		return 0, wrap(err)
	}
	if err := a.q.DeleteNotificationsBeyond(ctx, store.NotificationsKept); err != nil {
		return 0, wrap(err)
	}
	return seq, nil
}

func (a queries) ListNotifications(ctx context.Context) ([]store.Notification, error) {
	rows, err := a.q.ListNotifications(ctx)
	return many(rows, err, func(r db.Notification) store.Notification {
		return store.Notification{Seq: r.Seq, Key: r.NaturalKey, At: r.At, ClusterID: r.ClusterID, Kind: r.Kind, Outcome: r.Outcome,
			ApplyRequestID: r.ApplyRequestID, UpgradeRequestID: r.UpgradeRequestID,
			IntentVersion: r.IntentVersion, UpgradeKind: r.UpgradeKind, FromVersion: r.FromVersion, ToVersion: r.ToVersion}
	})
}

// markOwner returns the columns of a read mark's owner.
func markOwner(kind, id string) (user, token sql.NullString, err error) {
	switch kind {
	case store.MarkOfUser:
		return sql.NullString{String: id, Valid: true}, sql.NullString{}, nil
	case store.MarkOfToken:
		return sql.NullString{}, sql.NullString{String: id, Valid: true}, nil
	}
	return sql.NullString{}, sql.NullString{}, fmt.Errorf("postgres: a read mark of an unknown kind of principal")
}

func (a queries) GetNotificationReadMark(ctx context.Context, kind, id string) (int64, error) {
	user, token, err := markOwner(kind, id)
	if err != nil {
		return 0, err
	}
	var through int64
	if user.Valid {
		through, err = a.q.GetUserNotificationReadMark(ctx, user)
	} else {
		through, err = a.q.GetTokenNotificationReadMark(ctx, token)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return through, wrap(err)
}

func (a queries) RaiseNotificationReadMark(ctx context.Context, kind, id string, through int64) (int64, error) {
	user, token, err := markOwner(kind, id)
	if err != nil {
		return 0, err
	}
	if through < 0 {
		return 0, fmt.Errorf("postgres: a read mark below 0")
	}
	if user.Valid {
		_, err = a.q.GetUserNotificationReadMark(ctx, user)
	} else {
		_, err = a.q.GetTokenNotificationReadMark(ctx, token)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		err = a.q.InsertNotificationReadMark(ctx, db.InsertNotificationReadMarkParams{UserID: user, TokenID: token, ReadThrough: through})
	case err != nil:
		return 0, wrap(err)
	case user.Valid:
		err = a.q.RaiseUserNotificationReadMark(ctx, db.RaiseUserNotificationReadMarkParams{ReadThrough: through, UserID: user})
	default:
		err = a.q.RaiseTokenNotificationReadMark(ctx, db.RaiseTokenNotificationReadMarkParams{ReadThrough: through, TokenID: token})
	}
	if err != nil {
		return 0, wrap(err)
	}
	return a.GetNotificationReadMark(ctx, kind, id)
}
