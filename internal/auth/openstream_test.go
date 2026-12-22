package auth

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// checkedAgain is a service on an empty store of its own, with its clock
// stopped at *clock.
func checkedAgain(t *testing.T, clock *time.Time) (*Service, store.Store) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc, err := NewService(Config{SessionLifetime: 24 * time.Hour, SessionIdle: 2 * time.Hour, GroupsMaxAge: time.Hour}, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return *clock }
	return svc, db
}

// An open event stream ends when its credential does: only the check that
// the stream asks for from time to time can end it. Without it a token that
// has expired, or a session past its end or idle too long, would go on
// reading what happens in the clusters.
func TestAnOpenStreamEndsWithItsCredential(t *testing.T) {
	ctx := context.Background()
	start := time.Now().UTC().Truncate(time.Microsecond)
	clock := start
	svc, db := checkedAgain(t, &clock)
	at := func(d time.Duration) int64 { return store.Micros(start.Add(d)) }
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: at(0)}); err != nil {
			return err
		}
		if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: at(0)}); err != nil {
			return err
		}
		if err := q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: "h1", Description: "stream", Role: "viewer", Scope: "fleet",
			ClusterIds: "[]", ExpiresAt: at(time.Hour), CreatedAt: at(0), CreatedBy: "us-1"}); err != nil {
			return err
		}
		if err := q.InsertSession(ctx, store.Session{ID: "se-idle", SecretHash: "s1", UserID: "us-1", CreatedAt: at(0), ExpiresAt: at(24 * time.Hour), LastSeenAt: at(-time.Hour)}); err != nil {
			return err
		}
		return q.InsertSession(ctx, store.Session{ID: "se-old", SecretHash: "s2", UserID: "us-1", CreatedAt: at(0), ExpiresAt: at(time.Hour), LastSeenAt: at(0)})
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		p    *Principal
	}{
		{"a token that expired", &Principal{Kind: KindToken, UserID: "us-1", TokenID: "tk-1"}},
		{"a session idle too long", &Principal{Kind: KindUser, UserID: "us-1", SessionID: "se-idle", sessionHash: "s1"}},
		{"a session past its end", &Principal{Kind: KindUser, UserID: "us-1", SessionID: "se-old", sessionHash: "s2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock = start.Add(time.Hour - time.Second)
			if _, err := svc.Revalidate(ctx, c.p); err != nil {
				t.Fatalf("a second before its end the credential is refused: %v", err)
			}
			clock = start.Add(time.Hour)
			if fresh, err := svc.Revalidate(ctx, c.p); err == nil {
				t.Fatalf("at its end the credential still works on an open stream: %+v", fresh)
			}
		})
	}
}

// An open event stream allows what both the token and its person may do now.
// Here an admin's token of the whole fleet belongs to a person who is left
// with one cluster to view: the stream follows to that one cluster, and
// keeps the token's limit.
func TestAnOpenStreamFollowsWhatItsTokenMayDo(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	svc, db := checkedAgain(t, &now)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: store.Micros(now)}); err != nil {
			return err
		}
		if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "viewer", Scope: "clusters", ClusterIds: `["cl-1"]`, Etag: "e", CreatedAt: store.Micros(now)}); err != nil {
			return err
		}
		return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: "h1", Description: "stream", Role: "admin", Scope: "fleet",
			ClusterIds: "[]", LimitedTo: store.TokenLimitDescription, ExpiresAt: store.Micros(now.Add(time.Hour)), CreatedAt: store.Micros(now), CreatedBy: "us-1"})
	}); err != nil {
		t.Fatal(err)
	}
	p, err := svc.Revalidate(ctx, &Principal{Kind: KindToken, UserID: "us-1", TokenID: "tk-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Grants) != 1 || p.Grants[0].Role != Viewer || p.Grants[0].Fleet {
		t.Errorf("the stream of an admin's token whose person is now a viewer of one cluster allows %+v", p.Grants)
	}
	if p.Limit != store.TokenLimitDescription {
		t.Errorf("the token's limit is %q on the open stream", p.Limit)
	}
}
