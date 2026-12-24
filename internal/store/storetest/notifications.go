package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/store"
)

// notifications is the part of the suite about the bell: one row per event
// whoever writes it, the trim, sequence numbers never given twice, and read
// marks that only move forward and go with their person or token.
func notifications(t *testing.T, d Dialect) {
	ctx := context.Background()
	note := func(key, cluster string) store.Notification {
		return store.Notification{Key: key, At: 1, ClusterID: cluster, Kind: store.NotificationDisconnected}
	}
	clusters := func(t *testing.T, s store.Store, ids ...string) {
		t.Helper()
		write(t, s, func(q store.Queries) error {
			for _, id := range ids {
				if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", AttachmentState: "pending"}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	list := func(t *testing.T, s store.Store) []store.Notification {
		t.Helper()
		var got []store.Notification
		read(t, s, func(q store.Queries) (err error) {
			got, err = q.ListNotifications(ctx)
			return err
		})
		return got
	}

	t.Run("two writers of the same event make one notification", func(t *testing.T) {
		s := d.Open(t)
		clusters(t, s, "c-1")
		const writers = 8
		seqs := make([]int64, writers)
		errs := make([]error, writers)
		var wg sync.WaitGroup
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = s.Write(ctx, func(q store.Queries) (err error) {
					seqs[i], err = q.InsertNotification(ctx, note("disconnected/c-1/42", "c-1"))
					return err
				})
			}()
		}
		wg.Wait()
		written := 0
		for i := range writers {
			if errs[i] != nil {
				t.Fatalf("writer %d: %v", i, errs[i])
			}
			if seqs[i] > 0 {
				written++
			}
		}
		if got := list(t, s); written != 1 || len(got) != 1 {
			t.Fatalf("%d writers of one event: %d said they wrote it, the store keeps %d", writers, written, len(got))
		}
		// Another key of the same cluster is another notification.
		write(t, s, func(q store.Queries) error {
			seq, err := q.InsertNotification(ctx, note("disconnected/c-1/43", "c-1"))
			if err == nil && seq <= slices.Max(seqs) {
				err = fmt.Errorf("a later notification got sequence %d", seq)
			}
			return err
		})
		if got := list(t, s); len(got) != 2 {
			t.Fatalf("two events, %d notifications", len(got))
		}
	})

	t.Run("notifications read back as written, the newest first", func(t *testing.T) {
		s := d.Open(t)
		clusters(t, s, "c-1")
		a := store.Notification{Key: "applyEnded/ar-1/done", At: 5, ClusterID: "c-1", Kind: store.NotificationApplyEnded,
			Outcome: sql.NullString{String: "succeeded", Valid: true}, ApplyRequestID: sql.NullString{String: "ar-1", Valid: true}}
		b := store.Notification{Key: "goodbye/c-1/3", At: 6, ClusterID: "c-1", Kind: store.NotificationGoodbye}
		str := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
		more := []store.Notification{
			{Key: "outOfSync/c-1/7", At: 7, ClusterID: "c-1", Kind: store.NotificationOutOfSync},
			{Key: "versionWaits/c-1/7", At: 8, ClusterID: "c-1", Kind: store.NotificationVersionWaits, IntentVersion: sql.NullInt64{Int64: 7, Valid: true}},
			{Key: "upgradeWaits/c-1/kubernetes", At: 9, ClusterID: "c-1", Kind: store.NotificationUpgradeWaits,
				UpgradeKind: str("kubernetes"), FromVersion: str("v1.36.8"), ToVersion: str("v1.37.2")},
			// As a release before these columns wrote it.
			{Key: "upgradeWaits/c-1/4", At: 10, ClusterID: "c-1", Kind: store.NotificationUpgradeWaits},
		}
		write(t, s, func(q store.Queries) (err error) {
			if a.Seq, err = q.InsertNotification(ctx, a); err != nil {
				return err
			}
			if b.Seq, err = q.InsertNotification(ctx, b); err != nil {
				return err
			}
			for i := range more {
				if more[i].Seq, err = q.InsertNotification(ctx, more[i]); err != nil {
					return err
				}
			}
			return nil
		})
		same(t, "notifications", list(t, s), []store.Notification{more[3], more[2], more[1], more[0], b, a})
		// The database holds the closed lists and the shape of a kind.
		for _, bad := range []store.Notification{
			{Key: "x/1", At: 1, ClusterID: "c-1", Kind: "observedChange"},
			{Key: "x/2", At: 1, ClusterID: "c-1", Kind: store.NotificationApplyEnded},
			{Key: "x/3", At: 1, ClusterID: "c-1", Kind: store.NotificationGoodbye, Outcome: sql.NullString{String: "failed", Valid: true}},
			{Key: "x/4", At: 1, ClusterID: "c-1", Kind: store.NotificationApplyEnded, Outcome: sql.NullString{String: "fine", Valid: true},
				ApplyRequestID: sql.NullString{String: "ar-1", Valid: true}},
			{Key: "x/5", At: 1, ClusterID: "c-gone", Kind: store.NotificationGoodbye},
			{Key: "x/6", At: 1, ClusterID: "c-1", Kind: store.NotificationVersionWaits},
			{Key: "x/7", At: 1, ClusterID: "c-1", Kind: store.NotificationOutOfSync, IntentVersion: sql.NullInt64{Int64: 7, Valid: true}},
			{Key: "x/8", At: 1, ClusterID: "c-1", Kind: store.NotificationUpgradeWaits, UpgradeKind: str("kubernetes")},
			{Key: "x/9", At: 1, ClusterID: "c-1", Kind: store.NotificationUpgradeWaits, UpgradeKind: str("etcd"), FromVersion: str("a"), ToVersion: str("b")},
			{Key: "x/10", At: 1, ClusterID: "c-1", Kind: store.NotificationOutOfSync, UpgradeKind: str("talos"), FromVersion: str("a"), ToVersion: str("b")},
		} {
			if err := s.Write(ctx, func(q store.Queries) error { _, err := q.InsertNotification(ctx, bad); return err }); err == nil {
				t.Errorf("the store took %+v", bad)
			}
		}
		if err := d.Exec(ctx, s, `UPDATE notifications SET kind = 'disconnected'`); err == nil {
			t.Error("a notification was updated")
		}
	})

	t.Run("notifications are kept to the newest of the hub", func(t *testing.T) {
		s := d.Open(t)
		// Twenty clusters, so that none reaches its own bound first.
		var ids []string
		for i := range 20 {
			ids = append(ids, fmt.Sprintf("c-%d", i+1))
		}
		clusters(t, s, ids...)
		write(t, s, func(q store.Queries) error {
			// The bound holds inside one transaction too.
			for i := range store.NotificationsKept + 1 {
				if _, err := q.InsertNotification(ctx, note(fmt.Sprintf("k/%d", i), ids[i%len(ids)])); err != nil {
					return err
				}
			}
			return nil
		})
		const extra = 5
		for i := store.NotificationsKept + 1; i < store.NotificationsKept+extra; i++ {
			write(t, s, func(q store.Queries) error {
				_, err := q.InsertNotification(ctx, note(fmt.Sprintf("k/%d", i), "c-1"))
				return err
			})
		}
		got := list(t, s)
		if len(got) != store.NotificationsKept || got[0].Key != fmt.Sprintf("k/%d", store.NotificationsKept+extra-1) ||
			got[len(got)-1].Key != fmt.Sprintf("k/%d", extra) {
			t.Fatalf("after %d notifications the store keeps %d, from %s to %s; want the newest %d", store.NotificationsKept+extra, len(got),
				got[0].Key, got[len(got)-1].Key, store.NotificationsKept)
		}
		for i := 1; i < len(got); i++ {
			if got[i].Seq >= got[i-1].Seq {
				t.Fatalf("not the newest first: %d after %d", got[i].Seq, got[i-1].Seq)
			}
		}
	})

	t.Run("one cluster keeps its newest and no more, and leaves the others theirs", func(t *testing.T) {
		s := d.Open(t)
		clusters(t, s, "c-1", "c-2")
		write(t, s, func(q store.Queries) error {
			_, err := q.InsertNotification(ctx, note("other", "c-2"))
			return err
		})
		const busy = store.NotificationsKeptPerCluster + 5
		write(t, s, func(q store.Queries) error {
			for i := range busy {
				if _, err := q.InsertNotification(ctx, note(fmt.Sprintf("busy/%d", i), "c-1")); err != nil {
					return err
				}
			}
			return nil
		})
		of := map[string]int{}
		got := list(t, s)
		for _, n := range got {
			of[n.ClusterID]++
		}
		if of["c-1"] != store.NotificationsKeptPerCluster || of["c-2"] != 1 {
			t.Fatalf("after %d notifications of one cluster and 1 of another: %v; want %d and 1", busy, of, store.NotificationsKeptPerCluster)
		}
		if got[0].Key != fmt.Sprintf("busy/%d", busy-1) {
			t.Fatalf("the newest kept is %s", got[0].Key)
		}
	})

	t.Run("a sequence number is never given twice", func(t *testing.T) {
		s := d.Open(t)
		clusters(t, s, "c-1", "c-2")
		var newest int64
		write(t, s, func(q store.Queries) (err error) {
			if _, err = q.InsertNotification(ctx, note("k/1", "c-1")); err != nil {
				return err
			}
			newest, err = q.InsertNotification(ctx, note("k/2", "c-2"))
			return err
		})
		// The newest goes with its cluster; the next number is still larger.
		write(t, s, func(q store.Queries) error { _, err := q.DeleteCluster(ctx, "c-2"); return err })
		write(t, s, func(q store.Queries) error {
			seq, err := q.InsertNotification(ctx, note("k/3", "c-1"))
			if err == nil && seq <= newest {
				err = fmt.Errorf("sequence %d given after %d was", seq, newest)
			}
			return err
		})
		if got := list(t, s); len(got) != 2 {
			t.Fatalf("the cluster's notification stayed: %d kept", len(got))
		}
	})

	t.Run("a read mark only moves forward, per person and per token", func(t *testing.T) {
		s := d.Open(t)
		u := user("us-1", "alice")
		tk := store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: "h-tk-1", Description: "ci", Role: "viewer", Scope: "fleet",
			ClusterIds: "[]", ExpiresAt: 70, CreatedAt: 60, CreatedBy: u.ID}
		write(t, s, func(q store.Queries) error { return errors.Join(q.InsertUser(ctx, u), q.InsertToken(ctx, tk)) })
		mark := func(kind, id string) int64 {
			t.Helper()
			var m int64
			read(t, s, func(q store.Queries) (err error) { m, err = q.GetNotificationReadMark(ctx, kind, id); return err })
			return m
		}
		raise := func(kind, id string, to, want int64) {
			t.Helper()
			write(t, s, func(q store.Queries) error {
				got, err := q.RaiseNotificationReadMark(ctx, kind, id, to)
				if err == nil && got != want {
					err = fmt.Errorf("raised to %d: the mark is %d, want %d", to, got, want)
				}
				return err
			})
		}
		if m := mark(store.MarkOfUser, u.ID); m != 0 {
			t.Fatalf("a person without a mark reads %d", m)
		}
		raise(store.MarkOfUser, u.ID, 7, 7)
		raise(store.MarkOfUser, u.ID, 3, 7)
		raise(store.MarkOfUser, u.ID, 7, 7)
		raise(store.MarkOfToken, tk.ID, 2, 2)
		if m := mark(store.MarkOfUser, u.ID); m != 7 {
			t.Errorf("the person's mark is %d after the token's, want 7", m)
		}
		if m := mark(store.MarkOfToken, tk.ID); m != 2 {
			t.Errorf("the token's mark is %d, want 2", m)
		}
		if err := d.Exec(ctx, s, `UPDATE notification_read_marks SET read_through = 1 WHERE user_id = 'us-1'`); err == nil {
			t.Error("raw SQL took a read mark back")
		}
		if err := s.Write(ctx, func(q store.Queries) error {
			_, err := q.RaiseNotificationReadMark(ctx, store.MarkOfUser, "us-none", 1)
			return err
		}); err == nil {
			t.Error("a mark of a person who does not exist was kept")
		}
		if err := s.Write(ctx, func(q store.Queries) error { _, err := q.RaiseNotificationReadMark(ctx, "group", "ops", 1); return err }); err == nil {
			t.Error("a mark of a group was kept")
		}
		// The marks go with their token and their person: the same ids
		// made again (the hub never does) start without one.
		write(t, s, func(q store.Queries) error { _, err := q.DeleteToken(ctx, tk.ID); return err })
		write(t, s, func(q store.Queries) error { _, err := q.DeleteUser(ctx, u.ID); return err })
		write(t, s, func(q store.Queries) error { return errors.Join(q.InsertUser(ctx, u), q.InsertToken(ctx, tk)) })
		if m := mark(store.MarkOfUser, u.ID); m != 0 {
			t.Errorf("a person's read mark outlived the person: %d", m)
		}
		if m := mark(store.MarkOfToken, tk.ID); m != 0 {
			t.Errorf("a token's read mark outlived the token: %d", m)
		}
	})
}
