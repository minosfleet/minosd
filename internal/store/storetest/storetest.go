// Package storetest is the suite every dialect of the store must pass. A
// dialect's own tests call Run with a way to open an empty store of that
// dialect.
package storetest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/store"
)

// Dialect is what the suite needs of a dialect.
type Dialect struct {
	// Open returns an empty store with its schema in place, closed when
	// the test ends.
	Open func(t *testing.T) store.Store

	// Exec runs one statement of the dialect's SQL as the hub's own
	// database user, outside store.Queries. The suite uses it to try what
	// the interface has no method for.
	Exec func(ctx context.Context, s store.Store, statement string) error

	// One runs a query of one row and one column as the hub's own database
	// user, outside store.Queries, and returns it as text. The suite uses it
	// to count rows no method reads.
	One func(ctx context.Context, s store.Store, query string) (string, error)
}

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
func ni(i int64) sql.NullInt64   { return sql.NullInt64{Int64: i, Valid: true} }

func write(t *testing.T, s store.Store, fn func(q store.Queries) error) {
	t.Helper()
	if err := s.Write(context.Background(), fn); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func read(t *testing.T, s store.Store, fn func(q store.Queries) error) {
	t.Helper()
	if err := s.Read(context.Background(), fn); err != nil {
		t.Fatalf("read: %v", err)
	}
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

func cluster(id, name string) store.Cluster {
	return store.Cluster{ID: id, Name: name, Description: ns("about " + name), Labels: ns(`{"env":"test"}`), Etag: "e-" + id, CreatedAt: 1_700_000_000_000_001, AttachmentState: "pending",
		ApplySetting: store.ApplyReport, AgentMode: store.AgentObserve}
}

func user(id, subject string) store.User {
	return store.User{ID: id, Issuer: "https://idp.example.test", Subject: subject, DisplayName: ns("User " + subject), Etag: "e-" + id, CreatedAt: 1_700_000_000_000_002}
}

// Run runs the suite.
func Run(t *testing.T, d Dialect) {
	ctx := context.Background()

	t.Run("every table has a class", func(t *testing.T) {
		s := d.Open(t)
		if err := store.CheckTableClasses(ctx, s); err != nil {
			t.Fatal(err)
		}
		tables, err := s.Tables(ctx)
		if err != nil || len(tables) == 0 {
			t.Fatalf("tables: %v, %v", tables, err)
		}
	})

	t.Run("a table without a class fails the check", func(t *testing.T) {
		s := d.Open(t)
		if err := d.Exec(ctx, s, `CREATE TABLE cluster_secrets (id TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckTableClasses(ctx, s); err == nil {
			t.Error("a table without a class passes the check")
		}
		if err := d.Exec(ctx, s, `INSERT INTO table_classes (name, class, note) VALUES ('cluster_secrets', 'whatever', 'x')`); err == nil {
			t.Error("a class outside the three was recorded")
		}
		if err := d.Exec(ctx, s, `INSERT INTO table_classes (name, class, note) VALUES ('cluster_secrets', 'cache', 'x')`); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckTableClasses(ctx, s); err != nil {
			t.Errorf("after the table was marked: %v", err)
		}
		if err := d.Exec(ctx, s, `DROP TABLE cluster_secrets`); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckTableClasses(ctx, s); err == nil {
			t.Error("a class recorded for a table that is gone passes the check")
		}
	})

	t.Run("rows read back as written", func(t *testing.T) {
		s := d.Open(t)
		c := cluster("cl-1", "one")
		jt := store.JoinToken{ID: "jt-1", ClusterID: c.ID, SecretHash: "h-jt-1", State: "active", ExpiresAt: 20, CreatedAt: 10}
		obs := store.ClusterObserved{ClusterID: c.ID, LastSeenAt: ni(30), AgentVersion: ns("v0.1.0"), Observed: ns(`{"health":"healthy"}`)}
		m := store.Machine{ID: "mc-1", ClusterID: c.ID, Doc: `{"hostname":"a"}`}
		health := store.ClusterDoc{ClusterID: c.ID, Doc: `{"status":"healthy"}`}
		ch := store.Change{ID: "ch-1", ClusterID: c.ID, ObservedAt: 40, Doc: `{"path":"x"}`}
		u := user("us-1", "alice")
		rb := store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: u.ID, Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: 50}
		tk := store.Token{Kind: store.TokenKindLogin, ID: "tk-1", SecretHash: "h-tk-1", Description: "ci", Role: "viewer", Scope: "clusters", ClusterIds: `["cl-1"]`, ExpiresAt: 70, CreatedAt: 60, CreatedBy: u.ID}
		se := store.Session{ID: "se-1", SecretHash: "h-se-1", UserID: u.ID, CreatedAt: 80, ExpiresAt: 90, LastSeenAt: 85}
		au := store.AuditEvent{ID: "au-1", Time: 110, ActorKind: "user", ActorID: ns(u.ID), SourceAddress: ns("192.0.2.1"), UserAgent: ns("test"), Action: "createCluster", ResourceType: ns("clusters"), ResourceID: ns(c.ID), RequestID: ns("rq-1"), Outcome: "success", Status: 201}
		op := store.Operation{ID: "op-1", Kind: "refresh", TargetType: "clusters", TargetID: c.ID, State: "pending", CreatedAt: 120, UpdatedAt: 120}
		ik := store.IdempotencyKey{Scope: "createCluster", Key: "k-1", RequestHash: "rh", CreatedAt: 130, CreatedID: c.ID, Response: `{}`}

		write(t, s, func(q store.Queries) error {
			return errors.Join(
				q.InsertCluster(ctx, c), q.InsertJoinToken(ctx, jt), q.UpsertClusterObserved(ctx, obs), q.UpsertMachine(ctx, m),
				q.UpsertClusterHealth(ctx, health), q.InsertChange(ctx, ch),
				q.InsertUser(ctx, u), q.ReplaceUserGroups(ctx, u.ID, []string{"ops", "dev", "ops"}), q.InsertRoleBinding(ctx, rb),
				q.InsertToken(ctx, tk), q.InsertSession(ctx, se), q.InsertAuditEvent(ctx, au),
				q.InsertOperation(ctx, op), q.PutIdempotencyKey(ctx, ik),
			)
		})
		read(t, s, func(q store.Queries) error {
			check := func(what string, want any) func(got any, err error) {
				return func(got any, err error) {
					t.Helper()
					if err != nil {
						t.Errorf("%s: %v", what, err)
						return
					}
					same(t, what, got, want)
				}
			}
			gc, err := q.GetCluster(ctx, c.ID)
			check("cluster", c)(gc, err)
			gc, err = q.GetClusterByName(ctx, c.Name)
			check("cluster by name", c)(gc, err)
			lc, err := q.ListClusters(ctx)
			check("clusters", []store.Cluster{c})(lc, err)
			gj, err := q.GetJoinToken(ctx, jt.ID)
			check("join token", jt)(gj, err)
			gj, err = q.GetJoinTokenByHash(ctx, jt.SecretHash)
			check("join token by hash", jt)(gj, err)
			lj, err := q.ListJoinTokens(ctx, c.ID)
			check("join tokens", []store.JoinToken{jt})(lj, err)
			go_, err := q.GetClusterObserved(ctx, c.ID)
			check("observed", obs)(go_, err)
			lo, err := q.ListClusterObserved(ctx)
			check("observed list", []store.ClusterObserved{obs})(lo, err)
			gm, err := q.GetMachine(ctx, m.ID)
			check("machine", m)(gm, err)
			lm, err := q.ListMachines(ctx)
			check("machines", []store.Machine{m})(lm, err)
			lm, err = q.ListClusterMachines(ctx, c.ID)
			check("machines of the cluster", []store.Machine{m})(lm, err)
			gh, err := q.GetClusterHealth(ctx, c.ID)
			check("health", health)(gh, err)
			gch, err := q.GetChange(ctx, ch.ID)
			check("change", ch)(gch, err)
			lch, err := q.ListClusterChanges(ctx, c.ID, store.ChangesFromStart(true, 2))
			check("changes", []store.Change{ch})(lch, err)
			gu, err := q.GetUser(ctx, u.ID)
			check("user", u)(gu, err)
			gu, err = q.GetUserByIdentity(ctx, u.Issuer, u.Subject)
			check("user by identity", u)(gu, err)
			lu, err := q.ListUsers(ctx)
			check("users", []store.User{u})(lu, err)
			lg, err := q.ListUserGroups(ctx, u.ID)
			check("groups", []string{"dev", "ops"})(lg, err)
			lug, err := q.ListAllUserGroups(ctx)
			check("groups of every user", []store.UserGroup{{UserID: u.ID, GroupName: "dev"}, {UserID: u.ID, GroupName: "ops"}})(lug, err)
			gr, err := q.GetRoleBinding(ctx, rb.ID)
			check("role binding", rb)(gr, err)
			lr, err := q.ListRoleBindings(ctx)
			check("role bindings", []store.RoleBinding{rb})(lr, err)
			lr, err = q.ListRoleBindingsOfSubject(ctx, "user", u.ID)
			check("role bindings of the user", []store.RoleBinding{rb})(lr, err)
			gt, err := q.GetToken(ctx, tk.ID)
			check("token", tk)(gt, err)
			gt, err = q.GetTokenByHash(ctx, tk.SecretHash)
			check("token by hash", tk)(gt, err)
			lt, err := q.ListTokens(ctx)
			check("tokens", []store.Token{tk})(lt, err)
			lt, err = q.ListTokensOfUser(ctx, u.ID)
			check("tokens of the user", []store.Token{tk})(lt, err)
			gs, err := q.GetSessionByHash(ctx, se.SecretHash)
			check("session", se)(gs, err)
			ga, err := q.GetAuditEvent(ctx, au.ID)
			check("audit event", au)(ga, err)
			window := func(since, until int64) store.AuditQuery {
				w := store.AuditFromStart(false, 10)
				w.Since, w.Until = since, until
				return w
			}
			la, err := q.ListAuditEvents(ctx, window(110, 111))
			check("audit events in the window", []store.AuditEvent{au})(la, err)
			la, err = q.ListAuditEvents(ctx, window(111, 1000))
			check("audit events after the window", []store.AuditEvent{})(la, err)
			la, err = q.ListAuditEvents(ctx, window(0, 110))
			check("audit events before the window", []store.AuditEvent{})(la, err)
			gop, err := q.GetOperation(ctx, op.ID)
			check("operation", op)(gop, err)
			lop, err := q.ListOperations(ctx)
			check("operations", []store.Operation{op})(lop, err)
			lop, err = q.ListOperationsInState(ctx, "pending")
			check("pending operations", []store.Operation{op})(lop, err)
			gik, err := q.GetIdempotencyKey(ctx, ik.Scope, ik.Key)
			check("idempotency key", ik)(gik, err)
			return nil
		})

		// Updates write the fields they name and nothing else.
		c2 := c
		c2.Name, c2.Description, c2.Labels, c2.Etag = "renamed", sql.NullString{}, sql.NullString{}, "e2"
		c3 := c2
		c3.AttachmentState, c3.AttachedAt = "connected", ni(140)
		u2 := u
		u2.DisplayName, u2.Disabled, u2.Etag = sql.NullString{}, true, "e2"
		u3 := u2
		u3.Email, u3.LastSignInAt = ns("alice@example.test"), ni(150)
		u3.GroupsClaim, u3.GroupsDropped = ns("distributed"), 3
		rb2 := rb
		rb2.Role, rb2.Scope, rb2.ClusterIds, rb2.Etag = "viewer", "clusters", `["cl-1"]`, "e2"
		op2 := op
		op2.State, op2.UpdatedAt, op2.Error = "failed", 160, ns(`{"status":409}`)
		write(t, s, func(q store.Queries) error {
			for what, fn := range map[string]func() (bool, error){
				"cluster":            func() (bool, error) { return q.UpdateCluster(ctx, c2) },
				"cluster attachment": func() (bool, error) { return q.UpdateClusterAttachment(ctx, c3) },
				"user":               func() (bool, error) { return q.UpdateUser(ctx, u2) },
				"user sign-in":       func() (bool, error) { return q.UpdateUserSignIn(ctx, u3) },
				"role binding":       func() (bool, error) { return q.UpdateRoleBinding(ctx, rb2) },
				"operation":          func() (bool, error) { return q.UpdateOperation(ctx, op2) },
				"token":              func() (bool, error) { return q.TouchToken(ctx, tk.ID, 170) },
				"session":            func() (bool, error) { return q.TouchSession(ctx, se.ID, 180) },
			} {
				if ok, err := fn(); err != nil || !ok {
					t.Errorf("update of the %s: %v, %v", what, ok, err)
				}
			}
			if ok, err := q.UpdateCluster(ctx, cluster("cl-none", "none")); err != nil || ok {
				t.Errorf("update of a cluster that is not there: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			gc, _ := q.GetCluster(ctx, c.ID)
			same(t, "cluster after updates", gc, c3)
			gu, _ := q.GetUser(ctx, u.ID)
			same(t, "user after updates", gu, u3)
			gr, _ := q.GetRoleBinding(ctx, rb.ID)
			same(t, "role binding after update", gr, rb2)
			gop, _ := q.GetOperation(ctx, op.ID)
			same(t, "operation after update", gop, op2)
			gt, _ := q.GetToken(ctx, tk.ID)
			same(t, "token last used", gt.LastUsedAt, ni(170))
			gs, _ := q.GetSessionByHash(ctx, se.SecretHash)
			same(t, "session last seen", gs.LastSeenAt, int64(180))
			return nil
		})

		// The database holds the state of the groups claim to its four
		// values and the count of values left out to zero or more.
		for what, bad := range map[string]store.User{
			"a state of the groups claim it does not know": func() store.User { b := u3; b.GroupsClaim = ns("unknown"); return b }(),
			"a negative count of groups left out":          func() store.User { b := u3; b.GroupsDropped = -1; return b }(),
		} {
			if err := s.Write(ctx, func(q store.Queries) error { _, err := q.UpdateUserSignIn(ctx, bad); return err }); err == nil {
				t.Errorf("the store takes %s", what)
			}
		}
		read(t, s, func(q store.Queries) error {
			gu, _ := q.GetUser(ctx, u.ID)
			same(t, "user after refused updates", gu, u3)
			return nil
		})
	})

	t.Run("what is not there is ErrNotFound", func(t *testing.T) {
		s := d.Open(t)
		read(t, s, func(q store.Queries) error {
			for what, fn := range map[string]func() error{
				"cluster":         func() error { _, err := q.GetCluster(ctx, "x"); return err },
				"cluster by name": func() error { _, err := q.GetClusterByName(ctx, "x"); return err },
				"join token":      func() error { _, err := q.GetJoinToken(ctx, "x"); return err },
				"join token hash": func() error { _, err := q.GetJoinTokenByHash(ctx, "x"); return err },
				"observed":        func() error { _, err := q.GetClusterObserved(ctx, "x"); return err },
				"read failure":    func() error { _, err := q.GetClusterReadFailure(ctx, "x"); return err },
				"machine":         func() error { _, err := q.GetMachine(ctx, "x"); return err },
				"health":          func() error { _, err := q.GetClusterHealth(ctx, "x"); return err },
				"change":          func() error { _, err := q.GetChange(ctx, "x"); return err },
				"user":            func() error { _, err := q.GetUser(ctx, "x"); return err },
				"user identity":   func() error { _, err := q.GetUserByIdentity(ctx, "x", "y"); return err },
				"role binding":    func() error { _, err := q.GetRoleBinding(ctx, "x"); return err },
				"token":           func() error { _, err := q.GetToken(ctx, "x"); return err },
				"token hash":      func() error { _, err := q.GetTokenByHash(ctx, "x"); return err },
				"session":         func() error { _, err := q.GetSessionByHash(ctx, "x"); return err },
				"audit event":     func() error { _, err := q.GetAuditEvent(ctx, "x"); return err },
				"operation":       func() error { _, err := q.GetOperation(ctx, "x"); return err },
				"idempotency key": func() error { _, err := q.GetIdempotencyKey(ctx, "x", "y"); return err },
			} {
				if err := fn(); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("%s: %v, want ErrNotFound", what, err)
				}
			}
			return nil
		})
	})

	t.Run("what must be unique is, and a duplicate is ErrConflict", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")), q.InsertUser(ctx, user("us-1", "alice")),
				q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-1", ClusterID: "cl-1", SecretHash: "h", State: "active"}),
				q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: "h", ClusterIds: "[]", CreatedBy: "us-1"}),
				q.InsertSession(ctx, store.Session{ID: "se-1", SecretHash: "h", UserID: "us-1"}))
		})
		for what, fn := range map[string]func(q store.Queries) error{
			"cluster id":    func(q store.Queries) error { return q.InsertCluster(ctx, cluster("cl-1", "other")) },
			"cluster name":  func(q store.Queries) error { return q.InsertCluster(ctx, cluster("cl-2", "one")) },
			"user identity": func(q store.Queries) error { return q.InsertUser(ctx, user("us-2", "alice")) },
			"join token hash": func(q store.Queries) error {
				return q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-2", ClusterID: "cl-1", SecretHash: "h", State: "active"})
			},
			"token hash": func(q store.Queries) error {
				return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-2", SecretHash: "h", ClusterIds: "[]", CreatedBy: "us-1"})
			},
			"session hash": func(q store.Queries) error {
				return q.InsertSession(ctx, store.Session{ID: "se-2", SecretHash: "h", UserID: "us-1"})
			},
		} {
			if err := s.Write(ctx, fn); !errors.Is(err, store.ErrConflict) {
				t.Errorf("a second %s: %v, want ErrConflict", what, err)
			}
		}
		// What refers to something must refer to something that exists.
		for what, fn := range map[string]func(q store.Queries) error{
			"join token of no cluster": func(q store.Queries) error {
				return q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-3", ClusterID: "cl-none", SecretHash: "h3", State: "active"})
			},
			"token of no user": func(q store.Queries) error {
				return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-3", SecretHash: "h3", ClusterIds: "[]", CreatedBy: "us-none"})
			},
			"session of no user": func(q store.Queries) error {
				return q.InsertSession(ctx, store.Session{ID: "se-3", SecretHash: "h3", UserID: "us-none"})
			},
			"machine of no cluster": func(q store.Queries) error {
				return q.UpsertMachine(ctx, store.Machine{ID: "mc-3", ClusterID: "cl-none", Doc: "{}"})
			},
		} {
			if err := s.Write(ctx, fn); err == nil {
				t.Errorf("a %s was stored", what)
			}
		}
	})

	t.Run("a failed write leaves nothing", func(t *testing.T) {
		s := d.Open(t)
		boom := errors.New("boom")
		err := s.Write(ctx, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("write: %v", err)
		}
		read(t, s, func(q store.Queries) error {
			if l, err := q.ListClusters(ctx); err != nil || len(l) != 0 {
				t.Errorf("after a failed write: %v, %v", l, err)
			}
			return nil
		})
	})

	t.Run("a read cannot write", func(t *testing.T) {
		s := d.Open(t)
		err := s.Read(ctx, func(q store.Queries) error { return q.InsertCluster(ctx, cluster("cl-1", "one")) })
		if err == nil {
			t.Error("a write made in Read was accepted")
		}
		read(t, s, func(q store.Queries) error {
			if l, _ := q.ListClusters(ctx); len(l) != 0 {
				t.Errorf("a write made in Read was stored: %v", l)
			}
			return nil
		})
	})

	t.Run("a read failure heard again keeps when it began, and goes", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")),
				q.UpsertClusterReadFailure(ctx, store.ClusterReadFailure{ClusterID: "cl-1", Reason: "noMachinesListed", Since: 10, HeardAt: 10}),
				q.UpsertClusterReadFailure(ctx, store.ClusterReadFailure{ClusterID: "cl-1", Reason: "talosUnreachable", Since: 20, HeardAt: 20}))
		})
		read(t, s, func(q store.Queries) error {
			f, err := q.GetClusterReadFailure(ctx, "cl-1")
			if want := (store.ClusterReadFailure{ClusterID: "cl-1", Reason: "talosUnreachable", Since: 10, HeardAt: 20}); err != nil || f != want {
				t.Errorf("kept %+v, %v; want %+v", f, err, want)
			}
			if all, err := q.ListClusterReadFailures(ctx); err != nil || len(all) != 1 {
				t.Errorf("listed %+v, %v", all, err)
			}
			return nil
		})
		write(t, s, func(q store.Queries) error { return q.DeleteClusterReadFailure(ctx, "cl-1") })
		read(t, s, func(q store.Queries) error {
			if _, err := q.GetClusterReadFailure(ctx, "cl-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("after the delete: %v", err)
			}
			return nil
		})
	})

	t.Run("a match of a layer's keys is kept in place of the last, and goes with its layer", func(t *testing.T) {
		s := d.Open(t)
		layer := func(id string) store.IntentLayer {
			return store.IntentLayer{ID: id, ClusterID: "cl-1", Target: `{"kind":"match","match":{"hostname":"w-1"}}`, Patches: "x", SavedByKind: "anonymous", Etag: "e"}
		}
		matched := store.IntentMatch{LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "sha256:a", State: store.IntentMatchMatched,
			Machines: `["10.5.0.3"]`, HeardAt: 10}
		several := store.IntentMatch{LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "sha256:b", State: store.IntentMatchSeveral,
			Machines: `["10.5.0.3","10.5.0.4"]`, HeardAt: 20}
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")),
				q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Version: 1, SavedByKind: "anonymous", Etag: "e"}),
				q.PutIntentLayer(ctx, layer("ly-1")), q.PutIntentLayer(ctx, layer("ly-2")),
				q.UpsertIntentMatch(ctx, matched),
				q.UpsertIntentMatch(ctx, store.IntentMatch{LayerID: "ly-2", ClusterID: "cl-1", KeysDigest: "sha256:c", State: store.IntentMatchNone, Machines: "[]", HeardAt: 10}),
				q.UpsertIntentMatch(ctx, several))
		})
		read(t, s, func(q store.Queries) error {
			all, err := q.ListIntentMatches(ctx, "cl-1")
			if err != nil || len(all) != 2 || all[0] != several || all[1].State != store.IntentMatchNone {
				t.Errorf("listed %+v, %v", all, err)
			}
			return nil
		})
		// The one machine of another role than the layer says.
		otherRole := store.IntentMatch{LayerID: "ly-2", ClusterID: "cl-1", KeysDigest: "sha256:d", State: store.IntentMatchOtherRole,
			Machines: `["10.5.0.2"]`, HeardAt: 30}
		write(t, s, func(q store.Queries) error { return q.UpsertIntentMatch(ctx, otherRole) })
		read(t, s, func(q store.Queries) error {
			all, err := q.ListIntentMatches(ctx, "cl-1")
			if err != nil || len(all) != 2 || all[1] != otherRole {
				t.Errorf("listed %+v, %v", all, err)
			}
			return nil
		})
		// The hub's own word for an agent that matches keys only.
		outdated := store.IntentMatch{LayerID: "ly-2", ClusterID: "cl-1", KeysDigest: "sha256:e", State: store.IntentMatchAgentOutdated,
			Machines: "[]", HeardAt: 40}
		write(t, s, func(q store.Queries) error { return q.UpsertIntentMatch(ctx, outdated) })
		read(t, s, func(q store.Queries) error {
			all, err := q.ListIntentMatches(ctx, "cl-1")
			if err != nil || len(all) != 2 || all[1] != outdated {
				t.Errorf("listed %+v, %v", all, err)
			}
			return nil
		})
		// What firmware or a bug would write against the checks is refused.
		for name, bad := range map[string]store.IntentMatch{
			"matched without a machine": {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchMatched, Machines: "[]", HeardAt: 1},
			"matched with two":          {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchMatched, Machines: `["a","b"]`, HeardAt: 1},
			"several of one":            {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchSeveral, Machines: `["a"]`, HeardAt: 1},
			"none with a machine":       {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchNone, Machines: `["a"]`, HeardAt: 1},
			"a state off the list":      {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: "maybe", Machines: "[]", HeardAt: 1},
			"a layer that is not":       {LayerID: "ly-9", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchNone, Machines: "[]", HeardAt: 1},
			"other role, no machine":    {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchOtherRole, Machines: "[]", HeardAt: 1},
			"other role, two":           {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchOtherRole, Machines: `["a","b"]`, HeardAt: 1},
			"outdated with a machine":   {LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "d", State: store.IntentMatchAgentOutdated, Machines: `["a"]`, HeardAt: 1},
		} {
			if err := s.Write(ctx, func(q store.Queries) error { return q.UpsertIntentMatch(ctx, bad) }); err == nil {
				t.Errorf("%s: kept", name)
			}
		}
		write(t, s, func(q store.Queries) error {
			if _, err := q.DeleteIntentLayer(ctx, "cl-1", "ly-1"); err != nil {
				return err
			}
			if ok, err := q.SetClusterAgentIntentMatch(ctx, "cl-1", 7); err != nil || !ok {
				t.Errorf("the epoch: %v %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			if all, err := q.ListIntentMatches(ctx, "cl-1"); err != nil || len(all) != 1 || all[0].LayerID != "ly-2" {
				t.Errorf("after the layer went: %+v, %v", all, err)
			}
			if c, err := q.GetCluster(ctx, "cl-1"); err != nil || c.AgentIntentMatchEpoch != 7 {
				t.Errorf("the epoch: %d, %v", c.AgentIntentMatchEpoch, err)
			}
			return nil
		})
	})

	t.Run("an intent's members and how it covers are kept with it and each version; none written reads none and import", func(t *testing.T) {
		s := d.Open(t)
		row := func(version int64) store.ClusterIntent {
			return store.ClusterIntent{ClusterID: "cl-m", ID: "in-m", Patches: "machine: {}", Version: version, Digest: "sha256:x",
				SavedByKind: "user", Etag: "e", Form: "settings", Contract: "1.14"}
		}
		described := row(2)
		described.Members, described.CoversBy = `[{"id":"cp-1","target":{"kind":"match"}}]`, store.CoversMatch
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-m", "cl-m")), q.PutClusterIntent(ctx, row(1)), q.PutClusterIntent(ctx, described))
		})
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetClusterIntent(ctx, "cl-m"); err != nil || got.Members != described.Members || got.CoversBy != store.CoversMatch {
				t.Errorf("intent: %q %q, %v", got.Members, got.CoversBy, err)
			}
			for v, want := range map[int64][2]string{1: {"[]", store.CoversImport}, 2: {described.Members, store.CoversMatch}} {
				if got, err := q.GetIntentVersion(ctx, "cl-m", v); err != nil || got.Members != want[0] || got.CoversBy != want[1] {
					t.Errorf("version %d: %q %q, %v; want %v", v, got.Members, got.CoversBy, err, want)
				}
			}
			return nil
		})
		bad := row(3)
		bad.CoversBy = "guess"
		if err := s.Write(ctx, func(q store.Queries) error { return q.PutClusterIntent(ctx, bad) }); err == nil {
			t.Error("a covers_by of neither kind was written")
		}
	})

	t.Run("a match of a member is kept in place of the last, dropped when asked, and goes with its cluster", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "cl-1")), q.InsertCluster(ctx, cluster("cl-2", "cl-2")))
		})
		matched := store.IntentMemberMatch{ClusterID: "cl-1", MemberID: "cp-1", KeysDigest: "sha256:a", State: store.IntentMatchMatched, Machines: `["m-1"]`, HeardAt: 5}
		several := store.IntentMemberMatch{ClusterID: "cl-1", MemberID: "cp-1", KeysDigest: "sha256:b", State: store.IntentMatchSeveral, Machines: `["m-1","m-2"]`, HeardAt: 6}
		write(t, s, func(q store.Queries) error {
			return errors.Join(
				q.UpsertIntentMemberMatch(ctx, matched),
				q.UpsertIntentMemberMatch(ctx, store.IntentMemberMatch{ClusterID: "cl-1", MemberID: "wk-1", KeysDigest: "sha256:c", State: store.IntentMatchNone, Machines: "[]", HeardAt: 5}),
				q.UpsertIntentMemberMatch(ctx, store.IntentMemberMatch{ClusterID: "cl-2", MemberID: "cp-1", KeysDigest: "sha256:d", State: store.IntentMatchNone, Machines: "[]", HeardAt: 5}),
				q.UpsertIntentMemberMatch(ctx, several))
		})
		read(t, s, func(q store.Queries) error {
			all, err := q.ListIntentMemberMatches(ctx, "cl-1")
			if err != nil || len(all) != 2 || all[0] != several || all[1].MemberID != "wk-1" {
				t.Errorf("list: %+v, %v", all, err)
			}
			return nil
		})
		for name, bad := range map[string]store.IntentMemberMatch{
			"matched without a machine": {ClusterID: "cl-1", MemberID: "x", KeysDigest: "d", State: store.IntentMatchMatched, Machines: "[]", HeardAt: 1},
			"matched with two":          {ClusterID: "cl-1", MemberID: "x", KeysDigest: "d", State: store.IntentMatchMatched, Machines: `["a","b"]`, HeardAt: 1},
			"several of one":            {ClusterID: "cl-1", MemberID: "x", KeysDigest: "d", State: store.IntentMatchSeveral, Machines: `["a"]`, HeardAt: 1},
			"none with a machine":       {ClusterID: "cl-1", MemberID: "x", KeysDigest: "d", State: store.IntentMatchNone, Machines: `["a"]`, HeardAt: 1},
			"a state of neither kind":   {ClusterID: "cl-1", MemberID: "x", KeysDigest: "d", State: "guess", Machines: "[]", HeardAt: 1},
			"a cluster that is not":     {ClusterID: "cl-9", MemberID: "x", KeysDigest: "d", State: store.IntentMatchNone, Machines: "[]", HeardAt: 1},
		} {
			if err := s.Write(ctx, func(q store.Queries) error { return q.UpsertIntentMemberMatch(ctx, bad) }); err == nil {
				t.Errorf("%s was written", name)
			}
		}
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteIntentMemberMatch(ctx, "cl-1", "wk-1"); err != nil || !ok {
				t.Errorf("delete: %v %v", ok, err)
			}
			if ok, err := q.DeleteIntentMemberMatch(ctx, "cl-1", "wk-1"); err != nil || ok {
				t.Errorf("second delete: %v %v", ok, err)
			}
			if ok, err := q.SetClusterAgentIntentMembers(ctx, "cl-1", 9); err != nil || !ok {
				t.Errorf("the epoch: %v %v", ok, err)
			}
			// Which Kubernetes cluster the agent is in: written once, no
			// longer than the bound.
			for _, want := range []bool{true, false} {
				if ok, err := q.SetClusterAgentKubeCA(ctx, "cl-1", "ab"); err != nil || ok != want {
					t.Errorf("the cluster's CA: %v %v, want %v", ok, err, want)
				}
			}
			_, err := q.DeleteCluster(ctx, "cl-2")
			return err
		})
		if err := s.Write(ctx, func(q store.Queries) error {
			_, err := q.SetClusterAgentKubeCA(ctx, "cl-1", strings.Repeat("a", 520))
			return err
		}); err == nil {
			t.Error("a CA past the bound was written")
		}
		read(t, s, func(q store.Queries) error {
			if c, err := q.GetCluster(ctx, "cl-1"); err != nil || c.AgentKubeCa != "ab" {
				t.Errorf("the cluster's CA: %q, %v", c.AgentKubeCa, err)
			}
			if all, err := q.ListIntentMemberMatches(ctx, "cl-1"); err != nil || len(all) != 1 || all[0].MemberID != "cp-1" {
				t.Errorf("after the delete: %+v, %v", all, err)
			}
			if all, err := q.ListIntentMemberMatches(ctx, "cl-2"); err != nil || len(all) != 0 {
				t.Errorf("of the deleted cluster: %+v, %v", all, err)
			}
			if c, err := q.GetCluster(ctx, "cl-1"); err != nil || c.AgentIntentMembersEpoch != 9 {
				t.Errorf("the epoch: %d, %v", c.AgentIntentMembersEpoch, err)
			}
			return nil
		})
	})

	t.Run("a cluster takes its join tokens and its cache with it", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			var errs []error
			for _, id := range []string{"cl-gone", "cl-kept"} {
				errs = append(errs, q.InsertCluster(ctx, cluster(id, id)),
					q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-" + id, ClusterID: id, SecretHash: "h-" + id, State: "active"}),
					q.InsertAttachLink(ctx, store.AttachLink{ID: "al-" + id, ClusterID: id, SecretHash: "hl-" + id, State: "active", CreatedByKind: "user"}),
					q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: id}),
					q.UpsertClusterReadFailure(ctx, store.ClusterReadFailure{ClusterID: id, Reason: "readFailed", Since: 1, HeardAt: 1}),
					q.UpsertMachine(ctx, store.Machine{ID: "mc-" + id, ClusterID: id, Doc: "{}"}),
					q.UpsertClusterHealth(ctx, store.ClusterDoc{ClusterID: id, Doc: "{}"}),
					q.InsertChange(ctx, store.Change{ID: "ch-" + id, ClusterID: id, Doc: "{}"}))
			}
			return errors.Join(errs...)
		})
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteCluster(ctx, "cl-gone"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			if ok, err := q.DeleteCluster(ctx, "cl-gone"); err != nil || ok {
				t.Errorf("second delete: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			for what, fn := range map[string]func(id string) error{
				"join token":   func(id string) error { _, err := q.GetJoinTokenByHash(ctx, "h-"+id); return err },
				"attach link":  func(id string) error { _, err := q.GetAttachLinkByHash(ctx, "hl-"+id); return err },
				"observed":     func(id string) error { _, err := q.GetClusterObserved(ctx, id); return err },
				"read failure": func(id string) error { _, err := q.GetClusterReadFailure(ctx, id); return err },
				"machine":      func(id string) error { _, err := q.GetMachine(ctx, "mc-"+id); return err },
				"health":       func(id string) error { _, err := q.GetClusterHealth(ctx, id); return err },
				"change":       func(id string) error { _, err := q.GetChange(ctx, "ch-"+id); return err },
			} {
				if err := fn("cl-gone"); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("%s of the deleted cluster: %v, want ErrNotFound", what, err)
				}
				if err := fn("cl-kept"); err != nil {
					t.Errorf("%s of the other cluster: %v", what, err)
				}
			}
			return nil
		})
	})

	t.Run("an intent's version is never given twice, and goes with its cluster", func(t *testing.T) {
		s := d.Open(t)
		intent := func(id string, version int64) store.ClusterIntent {
			return store.ClusterIntent{ClusterID: "cl-i", ID: id, Patches: "machine: {}", Version: version, Digest: "sha256:x", SavedByKind: "user", Etag: "e" + id, Form: "patches", Members: "[]", CoversBy: store.CoversImport}
		}
		next := func(q store.Queries, want int64) {
			if v, err := q.NextClusterIntentVersion(ctx, "cl-i"); err != nil || v != want {
				t.Errorf("next version: %d, %v; want %d", v, err, want)
			}
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-i", "cl-i")); err != nil {
				return err
			}
			next(q, 1)
			if err := q.PutClusterIntent(ctx, intent("in-1", 1)); err != nil {
				return err
			}
			next(q, 2)
			if err := q.PutClusterIntent(ctx, intent("in-1", 2)); err != nil {
				return err
			}
			if ok, err := q.DeleteClusterIntent(ctx, "cl-i"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			if ok, err := q.DeleteClusterIntent(ctx, "cl-i"); err != nil || ok {
				t.Errorf("second delete: %v, %v", ok, err)
			}
			if _, err := q.GetClusterIntent(ctx, "cl-i"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("deleted intent: %v, want ErrNotFound", err)
			}
			next(q, 3) // after the delete: not 1 again
			if err := q.PutClusterIntent(ctx, intent("in-2", 3)); err != nil {
				return err
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetClusterIntent(ctx, "cl-i")
			if err != nil || got != intent("in-2", 3) {
				t.Errorf("read back %+v, %v", got, err)
			}
			return nil
		})
		write(t, s, func(q store.Queries) error {
			if _, err := q.DeleteCluster(ctx, "cl-i"); err != nil {
				return err
			}
			if _, err := q.GetClusterIntent(ctx, "cl-i"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("intent of a deleted cluster: %v, want ErrNotFound", err)
			}
			return nil
		})
	})

	t.Run("a lead reads back as written; an external one without its token or source is refused; it goes with its cluster", func(t *testing.T) {
		s := d.Open(t)
		lead := store.ClusterLead{ClusterID: "cl-l", LeadBy: store.LeadExternal, State: store.LeadPending, Source: "git: lab", TokenID: "tk-1",
			ChangedByKind: "user", ChangedByID: sql.NullString{String: "u-1", Valid: true}, ChangedAt: 10, Etag: "e1",
			OfferAt: 20, OfferDifferences: `["layer 1 (role worker) has another text"]`, OfferFingerprint: "f1", TakenFingerprint: "f1", OfferReference: "r1"}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-l", "cl-l")); err != nil {
				return err
			}
			if _, err := q.GetClusterLead(ctx, "cl-l"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a lead never changed: %v, want ErrNotFound", err)
			}
			if err := q.PutClusterLead(ctx, lead); err != nil {
				return err
			}
			lead.State, lead.Etag = store.LeadActive, "e2"
			return q.PutClusterLead(ctx, lead)
		})
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetClusterLead(ctx, "cl-l"); err != nil || got != lead {
				t.Errorf("read back %+v, %v", got, err)
			}
			return nil
		})
		for what, bad := range map[string]store.ClusterLead{
			"external without a token":  {LeadBy: store.LeadExternal, State: store.LeadActive, Source: "git: lab"},
			"external without a source": {LeadBy: store.LeadExternal, State: store.LeadActive, TokenID: "tk-1"},
			"the hub with a token":      {LeadBy: store.LeadHub, State: store.LeadActive, TokenID: "tk-1"},
			"the hub pending":           {LeadBy: store.LeadHub, State: store.LeadPending},
		} {
			bad.ClusterID, bad.ChangedByKind, bad.Etag = "cl-l", "user", "e3"
			if err := s.Write(ctx, func(q store.Queries) error { return q.PutClusterLead(ctx, bad) }); err == nil {
				t.Errorf("%s was written", what)
			}
		}
		write(t, s, func(q store.Queries) error {
			if _, err := q.DeleteCluster(ctx, "cl-l"); err != nil {
				return err
			}
			if _, err := q.GetClusterLead(ctx, "cl-l"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("lead of a deleted cluster: %v, want ErrNotFound", err)
			}
			return nil
		})
	})

	t.Run("a description reads back as written, its version is never given twice, and it goes with its cluster", func(t *testing.T) {
		s := d.Open(t)
		desc := func(id string, version int64, files string) store.ClusterDescription {
			return store.ClusterDescription{ClusterID: "cl-d", ID: id, File: "cluster.yaml", Files: files, Version: version,
				SavedByKind: "user", SavedByID: sql.NullString{String: "u-1", Valid: true}, SavedAt: 10 * version, CreatedAt: 10, Etag: "e" + id}
		}
		// The text byte for byte: comments, a tab, a line without its end.
		const files = `[{"path":"cluster.yaml","text":"# kept\napiVersion: minosd.io/v1alpha1\n"},{"path":"p/all.yaml","text":"a:\tb"}]`
		next := func(q store.Queries, want int64) {
			if v, err := q.NextClusterDescriptionVersion(ctx, "cl-d"); err != nil || v != want {
				t.Errorf("next version: %d, %v; want %d", v, err, want)
			}
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-d", "cl-d")); err != nil {
				return err
			}
			next(q, 1)
			if err := q.PutClusterDescription(ctx, desc("ds-1", 1, files)); err != nil {
				return err
			}
			next(q, 2)
			if ok, err := q.DeleteClusterDescription(ctx, "cl-d"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			if ok, err := q.DeleteClusterDescription(ctx, "cl-d"); err != nil || ok {
				t.Errorf("second delete: %v, %v", ok, err)
			}
			if _, err := q.GetClusterDescription(ctx, "cl-d"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("deleted description: %v, want ErrNotFound", err)
			}
			next(q, 3) // after the delete: not 1 again
			return q.PutClusterDescription(ctx, desc("ds-2", 3, files))
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetClusterDescription(ctx, "cl-d")
			if err != nil || got != desc("ds-2", 3, files) {
				t.Errorf("read back %+v, %v", got, err)
			}
			return nil
		})
		// No file, or more than 101: refused, each in a write of its own.
		many := "[" + strings.Repeat(`{"path":"a","text":""},`, 101) + `{"path":"a","text":""}]`
		for _, bad := range []string{"[]", many} {
			if err := s.Write(ctx, func(q store.Queries) error { return q.PutClusterDescription(ctx, desc("ds-3", 4, bad)) }); err == nil {
				t.Errorf("files %.20s... were written", bad)
			}
		}
		write(t, s, func(q store.Queries) error {
			if _, err := q.DeleteCluster(ctx, "cl-d"); err != nil {
				return err
			}
			if _, err := q.GetClusterDescription(ctx, "cl-d"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("description of a deleted cluster: %v, want ErrNotFound", err)
			}
			return nil
		})
	})

	t.Run("an intent's form is kept with it and with each version; none written reads patches", func(t *testing.T) {
		s := d.Open(t)
		row := func(version int64, form string) store.ClusterIntent {
			return store.ClusterIntent{ClusterID: "cl-f", ID: "in-f", Patches: "machine: {}", Version: version, Digest: "sha256:x", SavedByKind: "user", Etag: "e", Form: form}
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-f", "cl-f")); err != nil {
				return err
			}
			if err := q.PutClusterIntent(ctx, row(1, "")); err != nil {
				return err
			}
			return q.PutClusterIntent(ctx, row(2, "whole"))
		})
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetClusterIntent(ctx, "cl-f"); err != nil || got.Form != "whole" {
				t.Errorf("intent: %q, %v", got.Form, err)
			}
			for v, want := range map[int64]string{1: "patches", 2: "whole"} {
				if got, err := q.GetIntentVersion(ctx, "cl-f", v); err != nil || got.Form != want {
					t.Errorf("version %d: %q, %v; want %s", v, got.Form, err, want)
				}
			}
			list, err := q.ListIntentVersions(ctx, "cl-f")
			if err != nil || len(list) != 2 || list[0].Form != "patches" || list[1].Form != "whole" {
				t.Errorf("list: %+v, %v", list, err)
			}
			return nil
		})
		// Each refusal in a write of its own: a refused statement ends a
		// PostgreSQL transaction.
		if err := s.Write(ctx, func(q store.Queries) error { return q.PutClusterIntent(ctx, row(3, "neither")) }); err == nil {
			t.Error("a form of neither kind was written")
		}
		// The settings form is kept with its contract, on the intent and
		// on the version; the contract belongs to that form alone.
		settings := row(4, "settings")
		settings.Contract = "1.14"
		write(t, s, func(q store.Queries) error { return q.PutClusterIntent(ctx, settings) })
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetClusterIntent(ctx, "cl-f"); err != nil || got.Form != "settings" || got.Contract != "1.14" {
				t.Errorf("a settings intent: %q %q, %v", got.Form, got.Contract, err)
			}
			if got, err := q.GetIntentVersion(ctx, "cl-f", 4); err != nil || got.Form != "settings" || got.Contract != "1.14" {
				t.Errorf("a settings version: %q %q, %v", got.Form, got.Contract, err)
			}
			list, err := q.ListIntentVersions(ctx, "cl-f")
			if err != nil || len(list) != 3 || list[2].Contract != "1.14" || list[0].Contract != "" {
				t.Errorf("list: %+v, %v", list, err)
			}
			return nil
		})
		noContract := row(5, "settings")
		wholeContract := row(6, "whole")
		wholeContract.Contract = "1.14"
		for name, r := range map[string]store.ClusterIntent{"settings without a contract": noContract, "a contract beside the whole form": wholeContract} {
			if err := s.Write(ctx, func(q store.Queries) error { return q.PutClusterIntent(ctx, r) }); err == nil {
				t.Errorf("%s was written", name)
			}
		}
	})

	t.Run("checks of upgrades read back as written, keep an answer only while ready, and the newest 20 of a cluster", func(t *testing.T) {
		s := d.Open(t)
		chk := func(id string, at int64) store.UpgradeCheck {
			c := store.UpgradeCheck{ID: id, ClusterID: "cl-c", Kind: "kubernetes", ToVersion: "v1.38.0", AllowPreRelease: at%2 == 1, State: "pending",
				RequestedByKind: "user", RequestedByID: sql.NullString{String: "u-1", Valid: true}, CreatedAt: at}
			if at%2 == 0 {
				c.ChosenMachines = sql.NullString{String: `["10.5.0.2"]`, Valid: true}
			}
			return c
		}
		write(t, s, func(q store.Queries) error {
			for _, c := range []string{"cl-c", "cl-d"} {
				if err := q.InsertCluster(ctx, cluster(c, c)); err != nil {
					return err
				}
			}
			other := chk("uc-other", 50)
			other.ClusterID = "cl-d"
			if err := q.InsertUpgradeCheck(ctx, other); err != nil {
				return err
			}
			for i := range store.UpgradeChecksKept + 2 {
				if err := q.InsertUpgradeCheck(ctx, chk(fmt.Sprintf("uc-%02d", i), int64(100+i))); err != nil {
					return err
				}
			}
			return nil
		})
		ready := chk("uc-21", 121)
		ready.State, ready.SentEpoch = "ready", 3
		ready.CheckedAt = sql.NullInt64{Int64: 200, Valid: true}
		ready.ExpiresAt = sql.NullInt64{Int64: 300, Valid: true}
		ready.Answer = sql.NullString{String: `{"manifestsRead":true}`, Valid: true}
		write(t, s, func(q store.Queries) error {
			list, err := q.ListUpgradeChecks(ctx, "cl-c")
			if err != nil || len(list) != store.UpgradeChecksKept || list[0] != chk("uc-02", 102) || list[1] != chk("uc-03", 103) {
				t.Errorf("kept: %d, %+v, %v", len(list), list, err)
			}
			if open, err := q.ListOpenUpgradeChecks(ctx); err != nil || len(open) != store.UpgradeChecksKept+1 {
				t.Errorf("open: %d, %v", len(open), err)
			}
			if ok, err := q.UpdateUpgradeCheck(ctx, ready); err != nil || !ok {
				t.Errorf("update: %v, %v", ok, err)
			}
			gone := chk("uc-00", 100)
			if ok, err := q.UpdateUpgradeCheck(ctx, gone); err != nil || ok {
				t.Errorf("an update of a check that is not there: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			list, err := q.ListUpgradeChecks(ctx, "cl-c")
			if err != nil || list[len(list)-1] != ready {
				t.Errorf("read back %+v, %v", list[len(list)-1], err)
			}
			if open, err := q.ListOpenUpgradeChecks(ctx); err != nil || len(open) != store.UpgradeChecksKept {
				t.Errorf("open beside a ready one: %d, %v", len(open), err)
			}
			return nil
		})
		// Each refusal in a write of its own.
		for name, edit := range map[string]func(c *store.UpgradeCheck){
			"failed without a failure":     func(c *store.UpgradeCheck) { c.State = "failed" },
			"a failure off the list":       func(c *store.UpgradeCheck) { c.State, c.Failure = "failed", store.NullString(new("noSuchFailure")) },
			"an answer on a pending check": func(c *store.UpgradeCheck) { c.Answer = sql.NullString{String: "{}", Valid: true} },
			"a state off the list":         func(c *store.UpgradeCheck) { c.State = "noSuchState" },
		} {
			c := chk("uc-20", 120)
			edit(&c)
			if err := s.Write(ctx, func(q store.Queries) error { _, err := q.UpdateUpgradeCheck(ctx, c); return err }); err == nil {
				t.Errorf("%s was written", name)
			}
		}
		write(t, s, func(q store.Queries) error {
			if n, err := q.ExpireUpgradeChecks(ctx, 299); err != nil || n != 0 {
				t.Errorf("expired before its time: %d, %v", n, err)
			}
			if n, err := q.ExpireUpgradeChecks(ctx, 300); err != nil || n != 1 {
				t.Errorf("expired: %d, %v", n, err)
			}
			list, err := q.ListUpgradeChecks(ctx, "cl-c")
			if last := list[len(list)-1]; err != nil || last.State != "expired" || last.Answer.Valid {
				t.Errorf("after its hour: %+v, %v", last, err)
			}
			if ok, err := q.DeleteUpgradeCheck(ctx, "cl-d", "uc-21"); err != nil || ok {
				t.Errorf("deleted through another cluster: %v, %v", ok, err)
			}
			if ok, err := q.DeleteUpgradeCheck(ctx, "cl-c", "uc-21"); err != nil || !ok {
				t.Errorf("deleted: %v, %v", ok, err)
			}
			return nil
		})
	})

	t.Run("config imports read back as written, keep their values only while ready, and the newest 20 of a cluster", func(t *testing.T) {
		s := d.Open(t)
		// The odd ones ask for a contract, the even ones leave it to the agent.
		imp := func(id string, at int64) store.ConfigImport {
			i := store.ConfigImport{ID: id, ClusterID: "cl-c", State: "pending", Machines: "[]", RequestedByKind: "user",
				RequestedByID: sql.NullString{String: "u-1", Valid: true}, CreatedAt: at}
			if at%2 == 1 {
				i.Contract = "1.13"
			}
			return i
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-c", "cl-c")); err != nil {
				return err
			}
			for i := range store.ConfigImportsKept + 2 {
				if err := q.InsertConfigImport(ctx, imp(fmt.Sprintf("ci-%02d", i), int64(100+i))); err != nil {
					return err
				}
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			list, err := q.ListConfigImports(ctx, "cl-c")
			if err != nil || len(list) != store.ConfigImportsKept || list[0].ID != "ci-02" {
				t.Errorf("kept: %d, first %v, %v", len(list), list, err)
			}
			if len(list) > 1 && (list[0].Contract != "" || list[1].Contract != "1.13") {
				t.Errorf("listed contracts: %q, %q", list[0].Contract, list[1].Contract)
			}
			open, err := q.ListOpenConfigImports(ctx)
			if err != nil || len(open) != store.ConfigImportsKept {
				t.Errorf("open: %d, %v", len(open), err)
			}
			if len(open) > 1 && (open[0].Contract != "" || open[1].Contract != "1.13") {
				t.Errorf("open contracts: %q, %q", open[0].Contract, open[1].Contract)
			}
			return nil
		})
		ready := imp("ci-21", 121)
		ready.State, ready.Machines = "ready", `[{"machineId":"m-1","read":true}]`
		ready.ReadAt = sql.NullInt64{Int64: 200, Valid: true}
		ready.ExpiresAt = sql.NullInt64{Int64: 200 + store.ConfigImportValuesFor, Valid: true}
		ready.Reading = sql.NullString{String: `{"m-1":"version: v1alpha1"}`, Valid: true}
		ready.SentEpoch = 3
		write(t, s, func(q store.Queries) error {
			if ok, err := q.UpdateConfigImport(ctx, ready); err != nil || !ok {
				t.Errorf("update: %v, %v", ok, err)
			}
			return nil
		})
		// Each refusal in a write of its own: a refused statement ends a
		// PostgreSQL transaction.
		failed := imp("ci-20", 120)
		failed.State = "failed"
		if err := s.Write(ctx, func(q store.Queries) error { _, err := q.UpdateConfigImport(ctx, failed); return err }); err == nil {
			t.Error("failed without a failure was written")
		}
		failed.Failure = store.NullString(new("noSuchFailure"))
		if err := s.Write(ctx, func(q store.Queries) error { _, err := q.UpdateConfigImport(ctx, failed); return err }); err == nil {
			t.Error("a failure off the list was written")
		}
		for _, why := range []string{"importForbidden", "agentTooOld", "agentLost", "noMachineRead", "tooLarge", "readRefused"} {
			failed.Failure = store.NullString(&why)
			write(t, s, func(q store.Queries) error { _, err := q.UpdateConfigImport(ctx, failed); return err })
		}
		pending := imp("ci-19", 119)
		pending.Reading = sql.NullString{String: "x", Valid: true}
		if err := s.Write(ctx, func(q store.Queries) error { _, err := q.UpdateConfigImport(ctx, pending); return err }); err == nil {
			t.Error("values on a pending import were written")
		}
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetConfigImport(ctx, "cl-c", "ci-21"); err != nil || got != ready {
				t.Errorf("read back %+v, %v", got, err)
			}
			if _, err := q.GetConfigImport(ctx, "cl-other", "ci-21"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("another cluster's import: %v", err)
			}
			return nil
		})
		write(t, s, func(q store.Queries) error {
			if n, err := q.ExpireConfigImports(ctx, 200+store.ConfigImportValuesFor-1); err != nil || n != 0 {
				t.Errorf("expired early: %d, %v", n, err)
			}
			if n, err := q.ExpireConfigImports(ctx, 200+store.ConfigImportValuesFor); err != nil || n != 1 {
				t.Errorf("expire: %d, %v", n, err)
			}
			got, err := q.GetConfigImport(ctx, "cl-c", "ci-21")
			if err != nil || got.State != "expired" || got.Reading.Valid {
				t.Errorf("after expiry: %+v, %v", got, err)
			}
			if ok, err := q.DeleteConfigImport(ctx, "cl-c", "ci-21"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			if _, err := q.DeleteCluster(ctx, "cl-c"); err != nil {
				return err
			}
			if list, err := q.ListConfigImports(ctx, "cl-c"); err != nil || len(list) != 0 {
				t.Errorf("imports of a deleted cluster: %d, %v", len(list), err)
			}
			return nil
		})
	})

	t.Run("the layers of an intent are kept with each version, go with the intent and with the cluster", func(t *testing.T) {
		s := d.Open(t)
		const cl = "cl-l"
		intent := func(version int64) store.ClusterIntent {
			// The intent of a version that holds only layers has no text.
			return store.ClusterIntent{ClusterID: cl, ID: "in-l", Version: version, SavedByKind: "user", SavedAt: 2000 + version, CreatedAt: 2000, Etag: fmt.Sprint("e", version), Form: "patches", Members: "[]", CoversBy: store.CoversImport}
		}
		layer := func(id, target string, position int64) store.IntentLayer {
			return store.IntentLayer{ID: id, ClusterID: cl, Target: target, Patches: "machine:\n  sysctls:\n    " + id + ": \"1\"\n", Position: position,
				SavedByKind: "user", SavedByID: ns("us-1"), SavedAt: 3000 + position, Etag: "e-" + id}
		}
		role := layer("ly-b", `{"kind":"role","role":"worker"}`, 0)
		machine := layer("ly-a", `{"kind":"machine","machineId":"mc-1"}`, 7)
		layers := func(q store.Queries) []store.IntentLayer {
			t.Helper()
			got, err := q.ListIntentLayers(ctx, cl)
			if err != nil {
				t.Fatalf("list layers: %v", err)
			}
			return got
		}
		keptLayers := func(q store.Queries, version int64) []store.IntentLayer {
			t.Helper()
			v, err := q.GetIntentVersion(ctx, cl, version)
			if err != nil {
				t.Fatalf("version %d: %v", version, err)
			}
			return v.Layers
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster(cl, cl)); err != nil {
				return err
			}
			if err := q.InsertCluster(ctx, cluster("cl-l2", "cl-l2")); err != nil {
				return err
			}
			if err := q.PutClusterIntent(ctx, intent(1)); err != nil {
				return err
			}
			if err := q.PutIntentLayer(ctx, role); err != nil {
				return err
			}
			if err := q.PutClusterIntent(ctx, intent(2)); err != nil {
				return err
			}
			if err := q.PutIntentLayer(ctx, machine); err != nil {
				return err
			}
			return q.PutClusterIntent(ctx, intent(3))
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetClusterIntent(ctx, cl)
			if err != nil || got != intent(3) {
				t.Errorf("the intent without a text: %+v, %v", got, err)
			}
			same(t, "the layers, by id", layers(q), []store.IntentLayer{machine, role})
			if g, err := q.GetIntentLayer(ctx, cl, "ly-a"); err != nil || g != machine {
				t.Errorf("layer ly-a: %+v, %v", g, err)
			}
			if _, err := q.GetIntentLayer(ctx, "cl-l2", "ly-a"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a layer read as another cluster's: %v, want ErrNotFound", err)
			}
			same(t, "the layers of version 1", keptLayers(q, 1), []store.IntentLayer{})
			same(t, "the layers of version 2", keptLayers(q, 2), []store.IntentLayer{role})
			same(t, "the layers of version 3", keptLayers(q, 3), []store.IntentLayer{machine, role})
			v, err := q.GetIntentVersion(ctx, cl, 3)
			if err != nil || v.Patches != "" || v.Digest != "" {
				t.Errorf("version 3 without a text: %+v, %v", v, err)
			}
			return nil
		})

		// A replaced layer is the layer's new form, and the versions kept
		// before it are not changed. A put under another cluster leaves
		// the layer alone.
		moved := machine
		moved.Patches, moved.Position, moved.Etag = "machine: {}\n", 9, "e-moved"
		// A revert's removals, of the layer and of the text, read back as
		// written, in the layer, the intent and the kept version.
		moved.Removals = `[{"names":["machine","nodeLabels","b"]}]`
		four := intent(4)
		four.Removals = `[{"names":["machine","nodeLabels","c"]}]`
		write(t, s, func(q store.Queries) error {
			if err := q.PutIntentLayer(ctx, moved); err != nil {
				return err
			}
			stolen := moved
			stolen.ClusterID, stolen.Patches = "cl-l2", "# another cluster's\nmachine: {}\n"
			if err := q.PutIntentLayer(ctx, stolen); err != nil {
				return err
			}
			return q.PutClusterIntent(ctx, four)
		})
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetClusterIntent(ctx, cl); err != nil || got != four {
				t.Errorf("the intent with removals: %+v, %v", got, err)
			}
			if v, err := q.GetIntentVersion(ctx, cl, 4); err != nil || v.Removals != four.Removals {
				t.Errorf("version 4's removals: %+v, %v", v, err)
			}
			same(t, "the layers after a replace", layers(q), []store.IntentLayer{moved, role})
			same(t, "version 3 after the replace", keptLayers(q, 3), []store.IntentLayer{machine, role})
			same(t, "version 4", keptLayers(q, 4), []store.IntentLayer{moved, role})
			return nil
		})

		// A deleted layer is gone, also a second time.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteIntentLayer(ctx, cl, "ly-b"); err != nil || !ok {
				t.Errorf("delete ly-b: %v, %v", ok, err)
			}
			if ok, err := q.DeleteIntentLayer(ctx, cl, "ly-b"); err != nil || ok {
				t.Errorf("delete ly-b again: %v, %v", ok, err)
			}
			if ok, err := q.DeleteIntentLayer(ctx, "cl-l2", "ly-a"); err != nil || ok {
				t.Errorf("delete ly-a as another cluster's: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			same(t, "the layers after a delete", layers(q), []store.IntentLayer{moved})
			return nil
		})

		// The intent's delete takes its layers and keeps its versions.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteClusterIntent(ctx, cl); err != nil || !ok {
				t.Errorf("delete the intent: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			same(t, "the layers after the intent's delete", layers(q), []store.IntentLayer{})
			same(t, "version 4 after the intent's delete", keptLayers(q, 4), []store.IntentLayer{moved, role})
			return nil
		})

		// The cluster's delete takes its layers.
		write(t, s, func(q store.Queries) error {
			if err := q.PutClusterIntent(ctx, intent(5)); err != nil {
				return err
			}
			if err := q.PutIntentLayer(ctx, role); err != nil {
				return err
			}
			_, err := q.DeleteCluster(ctx, cl)
			return err
		})
		read(t, s, func(q store.Queries) error {
			same(t, "the layers of a deleted cluster", layers(q), []store.IntentLayer{})
			if _, err := q.GetIntentLayer(ctx, cl, "ly-b"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a layer of a deleted cluster: %v, want ErrNotFound", err)
			}
			return nil
		})
	})

	t.Run("every saved version of an intent is kept, the newest 100, after the intent and not after the cluster", func(t *testing.T) {
		s := d.Open(t)
		const cl = "cl-h"
		intent := func(version int64) store.ClusterIntent {
			return store.ClusterIntent{ClusterID: cl, ID: "in-h", Patches: fmt.Sprintf("# %d\nmachine: {}\n", version), Version: version,
				Digest: fmt.Sprintf("sha256:%d", version), SavedByKind: "user", SavedByID: ns("us-1"), SavedAt: 1000 + version, CreatedAt: 1000, Etag: fmt.Sprint("e", version), Form: "patches", Members: "[]", CoversBy: store.CoversImport}
		}
		kept := func(intent store.ClusterIntent) store.IntentVersion {
			return store.IntentVersion{ClusterID: intent.ClusterID, Version: intent.Version, Patches: intent.Patches, Digest: intent.Digest,
				SavedByKind: intent.SavedByKind, SavedByID: intent.SavedByID, SavedAt: intent.SavedAt, Layers: []store.IntentLayer{}, Form: intent.Form, Members: intent.Members, CoversBy: intent.CoversBy}
		}
		versions := func(q store.Queries) []int64 {
			t.Helper()
			rows, err := q.ListIntentVersions(ctx, cl)
			if err != nil {
				t.Fatalf("list versions: %v", err)
			}
			out := make([]int64, len(rows))
			for i, r := range rows {
				if r.Patches != "" {
					t.Errorf("the list of versions carries version %d's text", r.Version)
				}
				out[i] = r.Version
			}
			return out
		}
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster(cl, cl)); err != nil {
				return err
			}
			return q.PutClusterIntent(ctx, intent(1))
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetIntentVersion(ctx, cl, 1)
			same(t, "version 1", got, kept(intent(1)))
			if err != nil {
				t.Errorf("version 1: %v", err)
			}
			list, err := q.ListIntentVersions(ctx, cl)
			want := kept(intent(1))
			// The list carries no text, no layers and no members.
			want.Patches, want.Layers, want.Members, want.CoversBy = "", nil, "", ""
			if err != nil || len(list) != 1 {
				t.Fatalf("list: %v, %v", list, err)
			}
			same(t, "listed version 1", list[0], want)
			if _, err := q.GetIntentVersion(ctx, cl, 2); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a version never saved: %v, want ErrNotFound", err)
			}
			return nil
		})

		// A save that fails with its transaction keeps no version.
		failed := errors.New("the save's transaction fails")
		if err := s.Write(ctx, func(q store.Queries) error {
			if err := q.PutClusterIntent(ctx, intent(2)); err != nil {
				return err
			}
			return failed
		}); !errors.Is(err, failed) {
			t.Fatalf("the failed write: %v", err)
		}
		read(t, s, func(q store.Queries) error {
			same(t, "versions after a failed save", versions(q), []int64{1})
			return nil
		})

		// A version once kept is never changed: the same version put again
		// keeps the first text.
		write(t, s, func(q store.Queries) error {
			again := intent(1)
			again.Patches, again.Digest = "machine: {}\n", "sha256:other"
			return q.PutClusterIntent(ctx, again)
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetIntentVersion(ctx, cl, 1)
			if err != nil || !reflect.DeepEqual(got, kept(intent(1))) {
				t.Errorf("version 1 after it was put again: %+v, %v", got, err)
			}
			return nil
		})

		// Saves up to 100 keep everything; the 101st drops the oldest.
		write(t, s, func(q store.Queries) error {
			for v := int64(2); v <= store.IntentVersionsKept; v++ {
				if err := q.PutClusterIntent(ctx, intent(v)); err != nil {
					return err
				}
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			got := versions(q)
			if len(got) != store.IntentVersionsKept || got[0] != 1 || got[len(got)-1] != store.IntentVersionsKept {
				t.Errorf("after %d saves: %d versions, %v to %v", store.IntentVersionsKept, len(got), first(got), last(got))
			}
			return nil
		})
		write(t, s, func(q store.Queries) error { return q.PutClusterIntent(ctx, intent(store.IntentVersionsKept+1)) })
		read(t, s, func(q store.Queries) error {
			got := versions(q)
			if len(got) != store.IntentVersionsKept || got[0] != 2 || got[len(got)-1] != store.IntentVersionsKept+1 {
				t.Errorf("after %d saves: %d versions, %v to %v; want 2 to %d", store.IntentVersionsKept+1, len(got), first(got), last(got), store.IntentVersionsKept+1)
			}
			if _, err := q.GetIntentVersion(ctx, cl, 1); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the trimmed version 1: %v, want ErrNotFound", err)
			}
			return nil
		})

		// The last two versions an apply left a machine holding stay beyond
		// the bound: a revert reads them. A request that changed no machine
		// holds none, and an older one of the two goes once another apply
		// comes after it.
		const kept100 = int64(store.IntentVersionsKept)
		apply := func(id string, version, at int64, state, machine string) {
			t.Helper()
			write(t, s, func(q store.Queries) error {
				return q.InsertApplyRequest(ctx, store.ApplyRequest{ID: id, ClusterID: cl, IntentVersion: version, IntentDigest: "sha256:" + strings.Repeat("a", 64), State: state,
					RequestedByKind: "user", CreatedAt: at, UpdatedAt: at, Machines: `[{"machine":"10.0.0.1","controlPlane":true,"state":"` + machine + `"}]`})
			})
		}
		save := func(v int64) (got []int64) {
			t.Helper()
			write(t, s, func(q store.Queries) error { return q.PutClusterIntent(ctx, intent(v)) })
			read(t, s, func(q store.Queries) error { got = versions(q); return nil })
			return got
		}
		apply("ar-h2", 2, 10, "done", "confirmed")
		apply("ar-h3", 3, 20, "failed", "confirmed")
		apply("ar-h3b", 3, 25, "canceled", "confirmed")
		apply("ar-h4", 4, 30, "failed", "failed")
		var got []int64
		for v := kept100 + 2; v <= kept100+5; v++ {
			got = save(v)
		}
		if len(got) != store.IntentVersionsKept+2 || got[0] != 2 || got[1] != 3 || got[2] != 6 {
			t.Errorf("two versions held, then saves: %d versions, first %v; want 2, 3, then from 6", len(got), got[:3])
		}
		apply("ar-h9", 9, 40, "done", "refused")
		for v := kept100 + 6; v <= kept100+9; v++ {
			got = save(v)
		}
		if len(got) != store.IntentVersionsKept+2 || got[0] != 3 || got[1] != 9 || got[2] != 10 {
			t.Errorf("a later version held: %d versions, first %v; want 3, 9, then from 10", len(got), got[:3])
		}

		// So do the last two marked held, which an import read from the
		// machines, beside those; the newest below a version is found.
		held := func(before int64) (v int64) {
			t.Helper()
			read(t, s, func(q store.Queries) (err error) { v, err = q.HeldIntentVersionBefore(ctx, cl, before); return err })
			return v
		}
		if v := held(1 << 40); v != 0 {
			t.Errorf("no version marked, and %d is held", v)
		}
		write(t, s, func(q store.Queries) error {
			for _, v := range []int64{12, 14, 16} {
				if ok, err := q.MarkIntentVersionHeld(ctx, cl, v); err != nil || !ok {
					return fmt.Errorf("mark of version %d: %v, %w", v, ok, err)
				}
			}
			if ok, err := q.MarkIntentVersionHeld(ctx, cl, 1); err != nil || ok {
				return fmt.Errorf("mark of a version not kept: %v, %w", ok, err)
			}
			return nil
		})
		if a, b, c := held(1<<40), held(16), held(12); a != 16 || b != 14 || c != 0 {
			t.Errorf("held below the newest, 16 and 12: %d, %d, %d; want 16, 14, 0", a, b, c)
		}
		for v := kept100 + 10; v <= kept100+17; v++ {
			got = save(v)
		}
		if want := []int64{3, 9, 14, 16, 18}; len(got) != store.IntentVersionsKept+2*store.IntentVersionsHeldKept || !slices.Equal(got[:5], want) {
			t.Errorf("two versions marked held, then saves: %d versions, first %v; want %v", len(got), got[:5], want)
		}

		// The intent's delete keeps them; another cluster's versions are
		// its own; the cluster's delete takes them.
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-h2", "cl-h2")); err != nil {
				return err
			}
			other := intent(1)
			other.ClusterID, other.ID = "cl-h2", "in-h2"
			if err := q.PutClusterIntent(ctx, other); err != nil {
				return err
			}
			_, err := q.DeleteClusterIntent(ctx, cl)
			return err
		})
		read(t, s, func(q store.Queries) error {
			if got := versions(q); len(got) != store.IntentVersionsKept+2*store.IntentVersionsHeldKept {
				t.Errorf("after the intent's delete: %d versions, want %d", len(got), store.IntentVersionsKept+2*store.IntentVersionsHeldKept)
			}
			return nil
		})
		write(t, s, func(q store.Queries) error {
			_, err := q.DeleteCluster(ctx, cl)
			return err
		})
		read(t, s, func(q store.Queries) error {
			if got := versions(q); len(got) != 0 {
				t.Errorf("after the cluster's delete: %d versions, want none", len(got))
			}
			if _, err := q.GetIntentVersion(ctx, cl, store.IntentVersionsKept); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a version of a deleted cluster: %v, want ErrNotFound", err)
			}
			if rows, err := q.ListIntentVersions(ctx, "cl-h2"); err != nil || len(rows) != 1 {
				t.Errorf("the other cluster's versions: %v, %v", rows, err)
			}
			return nil
		})
	})

	t.Run("a machine's newest intent report replaces the one before whole", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		first := store.IntentReport{MachineID: "mc-1", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: "sha256:" + strings.Repeat("a", 64), TalosVersion: "v1.13.12",
			ReportedAt: 5, Paths: `[]`, UnnamedExtra: 1, Reached: `["ly-1"]`, ValuesDigest: "0123456789abcdef:" + strings.Repeat("c", 64)}
		next := store.IntentReport{MachineID: "mc-1", ClusterID: "cl-1", IntentVersion: 2, IntentDigest: "sha256:" + strings.Repeat("b", 64), TalosVersion: "v1.14.6",
			ReportedAt: 6, Paths: `[{"document":"v1alpha1","path":"machine.a","state":"differs"}]`, UnnamedExtra: 2, Reached: `["ly-2"]`, ValuesDigest: "0123456789abcdef:" + strings.Repeat("d", 64)}
		none := next
		none.ReportedAt, none.Reached, none.ValuesDigest = 7, "", ""
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")), q.UpsertMachine(ctx, store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: "{}"}))
		})
		for i, r := range []store.IntentReport{first, next, none} {
			write(t, s, func(q store.Queries) error { return q.PutIntentReport(ctx, r) })
			read(t, s, func(q store.Queries) error {
				got, err := q.GetIntentReport(ctx, "mc-1")
				if err != nil || got != r {
					t.Errorf("report %d: %+v, %v, want %+v", i, got, err, r)
				}
				rows, err := q.ListIntentReports(ctx, "cl-1")
				if err != nil || len(rows) != 1 || rows[0] != r {
					t.Errorf("the cluster's reports after report %d: %+v, %v", i, rows, err)
				}
				return nil
			})
		}
	})

	t.Run("a report set aside is no report, stays until the machine's next one, and goes with its machine", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		r := func(machine string, version int64) store.IntentReport {
			return store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: version, IntentDigest: "sha256:" + strings.Repeat("a", 64), TalosVersion: "v1.14.6",
				ReportedAt: 5 + version, Paths: `[{"document":"v1alpha1","path":"machine.a","state":"differs"}]`, UnnamedExtra: 1, Reached: `["ly-1"]`, ValuesDigest: "0123456789abcdef:" + strings.Repeat("c", 64)}
		}
		held := func(when string, reports, aside []store.IntentReport) {
			t.Helper()
			read(t, s, func(q store.Queries) error {
				got, err := q.ListIntentReports(ctx, "cl-1")
				if err != nil || !slices.Equal(got, reports) {
					t.Errorf("%s: the reports: %+v, %v, want %+v", when, got, err, reports)
				}
				got = nil
				for _, m := range []string{"mc-1", "mc-2"} {
					switch one, err := q.GetIntentReportAside(ctx, m); {
					case err == nil:
						got = append(got, one)
					case !errors.Is(err, store.ErrNotFound):
						t.Errorf("%s: %s set aside: %v", when, m, err)
					}
				}
				if !slices.Equal(got, aside) {
					t.Errorf("%s: set aside: %+v, want %+v", when, got, aside)
				}
				return nil
			})
		}
		setAside := func(machine string, want bool) {
			t.Helper()
			write(t, s, func(q store.Queries) error {
				moved, err := q.SetIntentReportAside(ctx, machine)
				if err != nil || moved != want {
					t.Errorf("set %s aside: %v, %v, want %v", machine, moved, err, want)
				}
				return nil
			})
		}
		put := func(rs ...store.IntentReport) {
			t.Helper()
			write(t, s, func(q store.Queries) error {
				for _, r := range rs {
					if err := q.PutIntentReport(ctx, r); err != nil {
						return err
					}
				}
				return nil
			})
		}
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")), q.UpsertMachine(ctx, store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: "{}"}),
				q.UpsertMachine(ctx, store.Machine{ID: "mc-2", ClusterID: "cl-1", Doc: "{}"}))
		})
		put(r("mc-1", 1), r("mc-2", 1))
		setAside("mc-1", true)
		held("one aside", []store.IntentReport{r("mc-2", 1)}, []store.IntentReport{r("mc-1", 1)})
		setAside("mc-1", false)
		held("aside again without a report", []store.IntentReport{r("mc-2", 1)}, []store.IntentReport{r("mc-1", 1)})
		// Why a machine was not compared stays until its next comparison.
		why := func(machine, reason string, since int64) store.IntentNotCompared {
			return store.IntentNotCompared{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, Reason: reason, Since: since}
		}
		said := func(when string, want ...store.IntentNotCompared) {
			t.Helper()
			read(t, s, func(q store.Queries) error {
				if got, err := q.ListIntentNotCompared(ctx, "cl-1"); err != nil || !slices.Equal(got, want) {
					t.Errorf("%s: why not compared: %+v, %v, want %+v", when, got, err, want)
				}
				return nil
			})
		}
		say := func(n store.IntentNotCompared) {
			t.Helper()
			write(t, s, func(q store.Queries) error { return q.PutIntentNotCompared(ctx, n) })
		}
		say(why("mc-1", "notRead", 5))
		say(why("mc-1", "tooLarge", 6))
		say(why("mc-2", "notRead", 7))
		said("said twice of one", why("mc-1", "tooLarge", 6), why("mc-2", "notRead", 7))
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetIntentNotCompared(ctx, "mc-1"); err != nil || got != why("mc-1", "tooLarge", 6) {
				t.Errorf("why mc-1 was not compared: %+v, %v", got, err)
			}
			return nil
		})
		put(r("mc-1", 2))
		held("compared again", []store.IntentReport{r("mc-1", 2), r("mc-2", 1)}, nil)
		said("compared again", why("mc-2", "notRead", 7))
		read(t, s, func(q store.Queries) error {
			if _, err := q.GetIntentNotCompared(ctx, "mc-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("why, of a machine compared since: %v, want ErrNotFound", err)
			}
			return nil
		})
		say(why("mc-1", "notRead", 8))
		setAside("mc-1", true)
		setAside("mc-2", true)
		write(t, s, func(q store.Queries) error { _, err := q.DeleteMachine(ctx, "mc-2"); return err })
		held("a machine gone", nil, []store.IntentReport{r("mc-1", 2)})
		said("a machine gone", why("mc-1", "notRead", 8))
		write(t, s, func(q store.Queries) error { _, err := q.DeleteIntentReports(ctx, "cl-1"); return err })
		held("the intent gone", nil, nil)
		said("the intent gone")
	})

	t.Run("apply requests read back as written, change, and go with their cluster", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		req := func(id, cluster, state string, created int64) store.ApplyRequest {
			return store.ApplyRequest{ID: id, ClusterID: cluster, IntentVersion: 3, IntentDigest: "sha256:" + strings.Repeat("a", 64), State: state,
				RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: created, UpdatedAt: created, Machines: "[]"}
		}
		a, b, c := req("ar-a", "cl-1", "pending", 10), req("ar-b", "cl-1", "done", 5), req("ar-c", "cl-2", "running", 7)
		// A request limited to chosen machines keeps them as written.
		a.ChosenMachines = ns(`["10.5.0.3","10.5.0.2"]`)
		// What the machines had before, for a revert, as written.
		a.PathsBefore = ns(`{"complete":true,"paths":[{"document":"v1alpha1","path":"machine.nodeLabels.a","present":false}]}`)
		// What a request of the whole form was judged on, as written.
		a.Shown = ns(`{"10.5.0.2":"` + strings.Repeat("b", 64) + `"}`)
		// And the digests of the values its machines were compared with.
		a.ShownValues = ns(`{"10.5.0.2":"0123456789abcdef:` + strings.Repeat("c", 64) + `"}`)
		b.Reason = ns("chosenMachineGone")
		write(t, s, func(q store.Queries) error {
			for _, cl := range []store.Cluster{cluster("cl-1", "one"), cluster("cl-2", "two")} {
				if err := q.InsertCluster(ctx, cl); err != nil {
					return err
				}
			}
			for _, r := range []store.ApplyRequest{a, b, c} {
				if err := q.InsertApplyRequest(ctx, r); err != nil {
					return err
				}
			}
			if ok, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil || !ok {
				t.Errorf("the setting: %v, %v", ok, err)
			}
			if ok, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 7, 11); err != nil || !ok {
				t.Errorf("the mode: %v, %v", ok, err)
			}
			if ok, err := q.SetClusterApply(ctx, "cl-none", store.ApplyOnRequest); err != nil || ok {
				t.Errorf("the setting of a cluster that is not there: %v, %v", ok, err)
			}
			return nil
		})
		// The database holds the values to their lists.
		for what, fn := range map[string]func(q store.Queries) error{
			"a setting off the list": func(q store.Queries) error { _, err := q.SetClusterApply(ctx, "cl-1", "always"); return err },
			"a mode off the list": func(q store.Queries) error {
				_, err := q.SetClusterAgentMode(ctx, "cl-1", "admin", false, 0, 0)
				return err
			},
			"a state off the list": func(q store.Queries) error { return q.InsertApplyRequest(ctx, req("ar-x", "cl-1", "kept", 1)) },
			"a reason off the list": func(q store.Queries) error {
				r := req("ar-x", "cl-1", "failed", 1)
				r.Reason = ns("talosSaid")
				return q.InsertApplyRequest(ctx, r)
			},
			"an actor off the list": func(q store.Queries) error {
				r := req("ar-x", "cl-1", "pending", 1)
				r.RequestedByKind = "root"
				return q.InsertApplyRequest(ctx, r)
			},
			"a canceler off the list": func(q store.Queries) error {
				r := req("ar-x", "cl-1", "pending", 1)
				r.CanceledByKind = ns("root")
				return q.InsertApplyRequest(ctx, r)
			},
		} {
			if err := s.Write(ctx, fn); err == nil {
				t.Errorf("%s was written", what)
			}
		}
		read(t, s, func(q store.Queries) error {
			gc, _ := q.GetCluster(ctx, "cl-1")
			if gc.ApplySetting != store.ApplyOnRequest || gc.AgentMode != store.AgentManage || !gc.AgentChooses || gc.AgentLayersEpoch != 7 || gc.AgentBatchesEpoch != 11 {
				t.Errorf("the cluster's setting and mode: %q %q %v %v", gc.ApplySetting, gc.AgentMode, gc.AgentChooses, gc.AgentLayersEpoch)
			}
			if other, _ := q.GetCluster(ctx, "cl-2"); other.AgentChooses || other.AgentLayersEpoch != 0 {
				t.Error("a cluster whose agent said nothing takes chosen machines or layers")
			}
			got, err := q.GetApplyRequest(ctx, "ar-a")
			same(t, "a request", got, a)
			if err != nil {
				t.Error(err)
			}
			list, err := q.ListApplyRequests(ctx, "cl-1")
			same(t, "the cluster's requests, oldest first", list, []store.ApplyRequest{b, a})
			if err != nil {
				t.Error(err)
			}
			head := func(r store.ApplyRequest) store.ApplyRequestHead {
				return store.ApplyRequestHead{ID: r.ID, ClusterID: r.ClusterID, State: r.State, CreatedAt: r.CreatedAt, SentAt: r.SentAt, HeardAt: r.HeardAt}
			}
			heads, err := q.ListApplyRequestHeads(ctx, "cl-1")
			same(t, "the heads of the cluster's requests, oldest first", heads, []store.ApplyRequestHead{head(b), head(a)})
			if err != nil {
				t.Error(err)
			}
			open, err := q.ListOpenApplyRequests(ctx)
			same(t, "the open requests, oldest first", open, []store.ApplyRequest{c, a})
			if err != nil {
				t.Error(err)
			}
			ofOne, err := q.ListOpenApplyRequestsOfCluster(ctx, "cl-1")
			same(t, "the cluster's open requests", ofOne, []store.ApplyRequest{a})
			if err != nil {
				t.Error(err)
			}
			if _, err := q.GetApplyRequest(ctx, "ar-none"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a request that is not there: %v", err)
			}
			return nil
		})
		a2 := a
		a2.State, a2.Reason, a2.CancelRequested = "canceled", ns("canceled"), true
		a2.CanceledByKind, a2.CanceledByID = ns("token"), ns("tk-1")
		a2.UpdatedAt, a2.SentAt, a2.StartedAt, a2.EndedAt, a2.HeardAt = 20, ni(11), ni(12), ni(20), ni(19)
		a2.SentEpoch, a2.AgentEnded = ni(7), true
		a2.Machines = `[{"machine":"10.5.0.2","controlPlane":true,"state":"confirmed"}]`
		write(t, s, func(q store.Queries) error {
			if ok, err := q.UpdateApplyRequest(ctx, a2); err != nil || !ok {
				t.Errorf("update: %v, %v", ok, err)
			}
			// What is set once stays.
			moved := a2
			moved.ClusterID, moved.IntentVersion, moved.RequestedByKind, moved.CreatedAt = "cl-2", 9, "token", 1
			moved.ChosenMachines = ns(`["10.5.0.9"]`)
			if _, err := q.UpdateApplyRequest(ctx, moved); err != nil {
				t.Error(err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			got, _ := q.GetApplyRequest(ctx, "ar-a")
			same(t, "a request after its update", got, a2)
			return nil
		})
		// Ended requests beyond the newest kept go; the open ones stay.
		write(t, s, func(q store.Queries) error {
			ids, err := q.DeleteApplyRequestsBeyond(ctx, "cl-1", 1)
			if err == nil && !slices.Equal(ids, []string{"ar-b"}) {
				t.Errorf("deleted %v of cl-1 beyond the newest one, want [ar-b]", ids)
			}
			return err
		})
		read(t, s, func(q store.Queries) error {
			if _, err := q.GetApplyRequest(ctx, "ar-b"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the oldest ended request was kept: %v", err)
			}
			if _, err := q.GetApplyRequest(ctx, "ar-a"); err != nil {
				t.Errorf("the newest request went: %v", err)
			}
			return nil
		})
		write(t, s, func(q store.Queries) error {
			_, err := q.DeleteCluster(ctx, "cl-1")
			return err
		})
		read(t, s, func(q store.Queries) error {
			for _, id := range []string{"ar-a", "ar-b"} {
				if _, err := q.GetApplyRequest(ctx, id); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("%s of the deleted cluster: %v", id, err)
				}
			}
			if _, err := q.GetApplyRequest(ctx, "ar-c"); err != nil {
				t.Errorf("the other cluster's request: %v", err)
			}
			return nil
		})
	})

	t.Run("upgrade requests keep what a takeover needs, and one that holds the cluster is not deleted", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		req := func(id, state string, created int64) store.UpgradeRequest {
			return store.UpgradeRequest{ID: id, ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", Drain: true, DrainTimeoutSeconds: 600,
				State: state, RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: created, UpdatedAt: created, Machines: "[]"}
		}
		// held: ended by the hub after the agent began it, without the
		// agent's own end. The others hold nothing: the agent ended one,
		// the agent never began one, one ended before the bound.
		held, ended, never, old, open := req("up-held", "failed", 10), req("up-ended", "failed", 5), req("up-never", "canceled", 6), req("up-old", "failed", 4), req("up-open", "running", 20)
		held.StartedAt, held.EndedAt, held.Reason = ni(11), ni(100), ns("agentLost")
		ended.StartedAt, ended.EndedAt, ended.AgentEnded = ni(6), ni(100), true
		// Never begun: later than the others, and not the end of a run.
		never.EndedAt = ni(120)
		old.StartedAt, old.EndedAt = ni(5), ni(49)
		kube := req("up-kube", "done", 7)
		kube.Kind, kube.StartedAt, kube.EndedAt, kube.AgentEnded = "kubernetes", ni(8), ni(110), true
		open.FrozenMachines, open.Resumed, open.TakeoverSent, open.PauseHeld = ns(`["10.5.0.2","10.5.0.3"]`), true, true, true
		open.SentAt, open.HeardAt, open.ResumeAsked, open.CancelRequested, open.CancelAt = ni(21), ni(22), true, true, ni(23)
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			for _, r := range []store.UpgradeRequest{held, ended, never, old, open, kube} {
				if err := q.InsertUpgradeRequest(ctx, r); err != nil {
					return err
				}
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetUpgradeRequest(ctx, "up-open")
			same(t, "a request with a frozen list, a resume and a takeover", got, open)
			if err != nil {
				t.Error(err)
			}
			heads, err := q.ListUpgradeRequestHeads(ctx, "cl-1")
			same(t, "the heads of the cluster's upgrade requests, oldest first", heads,
				[]store.UpgradeRequestHead{old.Head(), ended.Head(), never.Head(), kube.Head(), held.Head(), open.Head()})
			if other, oerr := q.ListUpgradeRequestHeads(ctx, "cl-2"); err != nil || oerr != nil || len(other) != 0 {
				t.Errorf("the heads: %v; of another cluster: %v, %v", err, other, oerr)
			}
			list, err := q.ListHeldUpgradeRequestsOfCluster(ctx, "cl-1", 50)
			same(t, "the requests that hold the cluster", list, []store.UpgradeRequest{held})
			if err != nil {
				return err
			}
			at, err := q.LastTalosUpgradeEnd(ctx, "cl-1")
			if _, none := q.LastTalosUpgradeEnd(ctx, "cl-none"); err != nil || at != 100 || !errors.Is(none, store.ErrNotFound) {
				t.Errorf("the last end of a Talos upgrade: %d, %v; of a cluster without one: %v", at, err, none)
			}
			return nil
		})
		moved := open
		moved.FrozenMachines, moved.Resumed, moved.TakeoverSent, moved.PauseHeld, moved.UpdatedAt = ns(`["10.5.0.2"]`), false, false, false, 30
		write(t, s, func(q store.Queries) error {
			if ok, err := q.UpdateUpgradeRequest(ctx, moved); err != nil || !ok {
				t.Errorf("update: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			got, _ := q.GetUpgradeRequest(ctx, "up-open")
			same(t, "a request after its update", got, moved)
			return nil
		})
		// Beyond the newest one, every ended request goes but the one that
		// holds the cluster.
		write(t, s, func(q store.Queries) error {
			ids, err := q.DeleteUpgradeRequestsBeyond(ctx, "cl-1", 1, 50)
			slices.Sort(ids)
			if err == nil && !slices.Equal(ids, []string{"up-ended", "up-kube", "up-never", "up-old"}) {
				t.Errorf("deleted %v beyond the newest one, want up-ended, up-kube, up-never, up-old", ids)
			}
			return err
		})
		read(t, s, func(q store.Queries) error {
			if _, err := q.GetUpgradeRequest(ctx, "up-held"); err != nil {
				t.Errorf("the request that holds the cluster went: %v", err)
			}
			return nil
		})
		// Past its bound it goes too.
		write(t, s, func(q store.Queries) error {
			ids, err := q.DeleteUpgradeRequestsBeyond(ctx, "cl-1", 1, 101)
			if err == nil && !slices.Equal(ids, []string{"up-held"}) {
				t.Errorf("deleted %v past the bound, want up-held", ids)
			}
			return err
		})
	})

	t.Run("an upgrade request's schematic is 64 lowercase hex digits or none; the agent's word for it is its session's", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		const schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
		req := func(id string, sc sql.NullString) store.UpgradeRequest {
			return store.UpgradeRequest{ID: id, ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", Drain: true, DrainTimeoutSeconds: 600,
				State: "pending", RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: 1, UpdatedAt: 1, Machines: "[]", Schematic: sc, SchematicOverride: sc.Valid}
		}
		named := req("up-named", ns(schematic))
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			return q.InsertUpgradeRequest(ctx, named)
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetUpgradeRequest(ctx, "up-named")
			same(t, "a request that names a schematic", got, named)
			return err
		})
		for name, bad := range map[string]string{
			"upper case": strings.ToUpper(schematic),
			"short":      schematic[:63],
			"long":       schematic + "0",
			"empty":      "",
			"not hex":    schematic[:63] + "g",
			"a NUL":      schematic[:63] + "\x00",
		} {
			err := s.Write(ctx, func(q store.Queries) error { return q.InsertUpgradeRequest(ctx, req("up-bad", ns(bad))) })
			if err == nil {
				t.Errorf("a schematic %s was kept", name)
			}
		}
		write(t, s, func(q store.Queries) error {
			for _, c := range []struct {
				epoch     int64
				schematic bool
				want      int64
			}{{7, true, 7}, {8, false, 0}, {0, true, 0}} {
				if _, err := q.SetClusterAgentUpgrades(ctx, "cl-1", c.epoch, c.schematic, false, false, false, false); err != nil {
					return err
				}
				got, err := q.GetCluster(ctx, "cl-1")
				if err != nil {
					return err
				}
				if got.AgentUpgradesEpoch != c.epoch || got.AgentUpgradeSchematicEpoch != c.want {
					t.Errorf("epoch %d, schematic %v: %d, %d", c.epoch, c.schematic, got.AgentUpgradesEpoch, got.AgentUpgradeSchematicEpoch)
				}
			}
			return nil
		})
	})

	t.Run("an upgrade request is of kind talos or kubernetes, and one of kind kubernetes holds no option of talos; the agent's word for it is its session's", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		req := func(id, kind string) store.UpgradeRequest {
			return store.UpgradeRequest{ID: id, ClusterID: "cl-1", Kind: kind, ToVersion: "v1.37.2", Drain: true, DrainTimeoutSeconds: 600,
				State: "pending", RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: 1, UpdatedAt: 1, Machines: "[]"}
		}
		kube := req("up-kube", "kubernetes")
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			return q.InsertUpgradeRequest(ctx, kube)
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetUpgradeRequest(ctx, "up-kube")
			same(t, "a request of kind kubernetes", got, kube)
			return err
		})
		const schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
		for name, bad := range map[string]func(r *store.UpgradeRequest){
			"another kind":                               func(r *store.UpgradeRequest) { r.Kind = "etcd" },
			"no kind":                                    func(r *store.UpgradeRequest) { r.Kind = "" },
			"kubernetes with a schematic":                func(r *store.UpgradeRequest) { r.Schematic = ns(schematic) },
			"kubernetes with its override":               func(r *store.UpgradeRequest) { r.SchematicOverride = true },
			"kubernetes with two control planes allowed": func(r *store.UpgradeRequest) { r.AllowTwoControlPlanes = true },
		} {
			r := req("up-bad", "kubernetes")
			bad(&r)
			if err := s.Write(ctx, func(q store.Queries) error { return q.InsertUpgradeRequest(ctx, r) }); err == nil {
				t.Errorf("a request with %s was kept", name)
			}
		}
		// Each of the options stays a kind talos may hold.
		talos := req("up-talos", "talos")
		talos.Schematic, talos.SchematicOverride, talos.AllowTwoControlPlanes = ns(schematic), true, true
		write(t, s, func(q store.Queries) error { return q.InsertUpgradeRequest(ctx, talos) })
		write(t, s, func(q store.Queries) error {
			for _, c := range []struct {
				epoch      int64
				kubernetes bool
				want       int64
			}{{7, true, 7}, {8, false, 0}, {0, true, 0}} {
				if _, err := q.SetClusterAgentUpgrades(ctx, "cl-1", c.epoch, false, c.kubernetes, false, false, false); err != nil {
					return err
				}
				got, err := q.GetCluster(ctx, "cl-1")
				if err != nil {
					return err
				}
				if got.AgentUpgradesEpoch != c.epoch || got.AgentUpgradeKubernetesEpoch != c.want || got.AgentUpgradeSchematicEpoch != 0 {
					t.Errorf("epoch %d, kubernetes %v: %d, %d, schematic %d", c.epoch, c.kubernetes, got.AgentUpgradesEpoch, got.AgentUpgradeKubernetesEpoch, got.AgentUpgradeSchematicEpoch)
				}
			}
			return nil
		})
	})

	t.Run("an upgrade request keeps its step mode and the step a pause waits before; the agent's word for steps is its session's", func(t *testing.T) {
		s := d.Open(t)
		ctx := context.Background()
		req := func(id string) store.UpgradeRequest {
			return store.UpgradeRequest{ID: id, ClusterID: "cl-1", Kind: "kubernetes", ToVersion: "v1.37.2", Drain: true, DrainTimeoutSeconds: 600,
				State: "pending", RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: 1, UpdatedAt: 1, Machines: "[]"}
		}
		stepped := req("up-steps")
		stepped.PauseAfterEachStep = true
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			return q.InsertUpgradeRequest(ctx, stepped)
		})
		stepped.State, stepped.WithoutPauses, stepped.NextMachine, stepped.NextPart = "paused", true, ns("10.5.0.3"), ns("controlPlaneImages")
		stepped.Manifests = ns(`{"state":"pending"}`)
		write(t, s, func(q store.Queries) error {
			ok, err := q.UpdateUpgradeRequest(ctx, stepped)
			if !ok && err == nil {
				t.Error("the request was not found")
			}
			return err
		})
		read(t, s, func(q store.Queries) error {
			got, err := q.GetUpgradeRequest(ctx, "up-steps")
			same(t, "a request in steps, paused before a step", got, stepped)
			return err
		})
		// Paused before the sync of the bootstrap manifests, then ended
		// with the sync failed.
		for _, c := range []func(){
			func() {
				stepped.NextPart, stepped.Manifests = ns("manifests"), ns(`{"state":"pending","machine":"10.5.0.3"}`)
			},
			func() {
				stepped.State, stepped.Reason, stepped.NextMachine, stepped.NextPart = "failed", ns("manifestsSyncFailed"), sql.NullString{}, sql.NullString{}
				stepped.Manifests = ns(`{"state":"failed","reason":"manifestsNotReady","machine":"10.5.0.3"}`)
			},
		} {
			c()
			write(t, s, func(q store.Queries) error { _, err := q.UpdateUpgradeRequest(ctx, stepped); return err })
			read(t, s, func(q store.Queries) error {
				got, err := q.GetUpgradeRequest(ctx, "up-steps")
				same(t, "a request with its manifests step", got, stepped)
				return err
			})
		}
		// Paused for a held drain, with pods picked: the word, the
		// deletions and the resume's picks round-trip.
		stepped.State, stepped.Reason, stepped.NextMachine, stepped.NextPart = "paused", sql.NullString{}, ns("10.5.0.4"), ns("kubelet")
		stepped.PausedFor = ns("drainHeld")
		stepped.PodDeletions = ns(`[{"machine":"10.5.0.4","namespace":"istio-system","pod":"istiod-1","podUid":"6f0c1a52-6d3b-4a7e-9a55-0d1f9b2c3e4f","byKind":"user","byId":"us-1","at":1}]`)
		stepped.ResumePicks = ns(`[{"namespace":"istio-system","pod":"istiod-1","podUid":"6f0c1a52-6d3b-4a7e-9a55-0d1f9b2c3e4f"}]`)
		write(t, s, func(q store.Queries) error { _, err := q.UpdateUpgradeRequest(ctx, stepped); return err })
		read(t, s, func(q store.Queries) error {
			got, err := q.GetUpgradeRequest(ctx, "up-steps")
			same(t, "a request paused for a held drain", got, stepped)
			return err
		})
		for name, bad := range map[string]func(r *store.UpgradeRequest){
			"another pause":  func(r *store.UpgradeRequest) { r.PausedFor = ns("drain") },
			"another part":   func(r *store.UpgradeRequest) { r.NextPart = ns("etcd") },
			"an empty part":  func(r *store.UpgradeRequest) { r.NextPart = ns("") },
			"an empty step":  func(r *store.UpgradeRequest) { r.NextMachine = ns("") },
			"a long machine": func(r *store.UpgradeRequest) { r.NextMachine = ns(strings.Repeat("a", 65)) },
		} {
			r := req("up-bad")
			bad(&r)
			if err := s.Write(ctx, func(q store.Queries) error { return q.InsertUpgradeRequest(ctx, r) }); err == nil {
				t.Errorf("a request with %s was kept", name)
			}
		}
		write(t, s, func(q store.Queries) error {
			for _, c := range []struct {
				epoch           int64
				steps, holds    bool
				want, wantHolds int64
			}{{7, true, false, 7, 0}, {8, false, true, 0, 0}, {0, true, true, 0, 0}, {9, true, true, 9, 9}} {
				if _, err := q.SetClusterAgentUpgrades(ctx, "cl-1", c.epoch, false, false, c.steps, c.holds, false); err != nil {
					return err
				}
				got, err := q.GetCluster(ctx, "cl-1")
				if err != nil {
					return err
				}
				if got.AgentUpgradesEpoch != c.epoch || got.AgentUpgradeStepsEpoch != c.want || got.AgentUpgradeDrainHoldsEpoch != c.wantHolds ||
					got.AgentUpgradeKubernetesEpoch != 0 || got.AgentUpgradeSchematicEpoch != 0 {
					t.Errorf("epoch %d, steps %v, holds %v: %d, %d, %d", c.epoch, c.steps, c.holds, got.AgentUpgradesEpoch, got.AgentUpgradeStepsEpoch, got.AgentUpgradeDrainHoldsEpoch)
				}
			}
			return nil
		})
	})

	t.Run("a user takes their sessions, tokens, groups and bindings with them", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			var errs []error
			for _, id := range []string{"us-gone", "us-kept"} {
				errs = append(errs, q.InsertUser(ctx, user(id, id)), q.ReplaceUserGroups(ctx, id, []string{"ops"}),
					q.InsertSession(ctx, store.Session{ID: "se-" + id, SecretHash: "hs-" + id, UserID: id}),
					q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-" + id, SecretHash: "ht-" + id, ClusterIds: "[]", CreatedBy: id}),
					q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-" + id, SubjectKind: "user", SubjectID: id, ClusterIds: "[]"}))
			}
			// A group that happens to be named like the user's id is not theirs.
			errs = append(errs, q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-group", SubjectKind: "group", SubjectID: "us-gone", ClusterIds: "[]"}))
			return errors.Join(errs...)
		})
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteUser(ctx, "us-gone"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			if _, err := q.GetSessionByHash(ctx, "hs-us-gone"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("session of the deleted user: %v", err)
			}
			if _, err := q.GetTokenByHash(ctx, "ht-us-gone"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("token of the deleted user: %v", err)
			}
			if g, _ := q.ListUserGroups(ctx, "us-gone"); len(g) != 0 {
				t.Errorf("groups of the deleted user: %v", g)
			}
			bindings, _ := q.ListRoleBindings(ctx)
			var ids []string
			for _, b := range bindings {
				ids = append(ids, b.ID)
			}
			same(t, "role bindings left", ids, []string{"rb-group", "rb-us-kept"})
			if _, err := q.GetSessionByHash(ctx, "hs-us-kept"); err != nil {
				t.Errorf("session of the other user: %v", err)
			}
			if _, err := q.GetTokenByHash(ctx, "ht-us-kept"); err != nil {
				t.Errorf("token of the other user: %v", err)
			}
			return nil
		})
	})

	t.Run("a role binding of scope fleet or clusters has no labels", func(t *testing.T) {
		s := d.Open(t)
		rb := func(id, scope, labels string) store.RoleBinding {
			return store.RoleBinding{ID: id, SubjectKind: "group", SubjectID: "ops", Role: "viewer", Scope: scope, ClusterIds: "[]", ClusterLabels: labels, Etag: "e-" + id}
		}
		for _, scope := range []string{"fleet", "clusters"} {
			if err := s.Write(ctx, func(q store.Queries) error { return q.InsertRoleBinding(ctx, rb("rb-"+scope, scope, `{"env":"prod"}`)) }); err == nil {
				t.Errorf("a binding of scope %q with labels was written", scope)
			}
		}
		write(t, s, func(q store.Queries) error {
			// A scope this hub does not know may select by labels (a newer
			// hub's): the store leaves it alone.
			return errors.Join(q.InsertRoleBinding(ctx, rb("rb-labels", "labels", `{"env":"prod"}`)), q.InsertRoleBinding(ctx, rb("rb-fleet", "fleet", "")),
				q.InsertRoleBinding(ctx, rb("rb-selector", "selector", `{"env":"prod"}`)))
		})
		// What an older hub process that does not know the column writes
		// when it replaces a binding of scope labels: the scope changes and
		// the labels stay. Refused.
		if err := d.Exec(ctx, s, `UPDATE role_bindings SET role = 'operator', scope = 'fleet', cluster_ids = '[]', etag = 'e-old' WHERE id = 'rb-labels'`); err == nil {
			t.Error("a binding was given scope fleet and kept its labels")
		}
		// So is labels added to a binding of another scope.
		if err := d.Exec(ctx, s, `UPDATE role_bindings SET cluster_labels = '{"env":"prod"}' WHERE id = 'rb-fleet'`); err == nil {
			t.Error("a binding of scope fleet was given labels")
		}
		// The hub's own replace, which clears the labels, is written.
		write(t, s, func(q store.Queries) error {
			ok, err := q.UpdateRoleBinding(ctx, store.RoleBinding{ID: "rb-labels", Role: "operator", Scope: "fleet", ClusterIds: "[]", ClusterLabels: "", Etag: "e-new"})
			if err == nil && !ok {
				err = errors.New("not found")
			}
			return err
		})
		read(t, s, func(q store.Queries) error {
			bindings, err := q.ListRoleBindings(ctx)
			var got []string
			for _, b := range bindings {
				got = append(got, b.ID+" "+b.Role+" "+b.Scope+" "+b.ClusterLabels)
			}
			same(t, "role bindings", got, []string{"rb-fleet viewer fleet ", "rb-labels operator fleet ", `rb-selector viewer selector {"env":"prod"}`})
			return err
		})
	})

	t.Run("the audit log is append-only", func(t *testing.T) {
		s := d.Open(t)
		e := store.AuditEvent{ID: "au-1", Time: 1, ActorKind: "user", Action: "createCluster", Outcome: "success", Status: 201}
		write(t, s, func(q store.Queries) error { return q.InsertAuditEvent(ctx, e) })
		for _, statement := range []string{
			`UPDATE audit_events SET outcome = 'failed'`,
			`UPDATE audit_events SET actor_id = 'someone-else' WHERE id = 'au-1'`,
			`DELETE FROM audit_events`,
			`DELETE FROM audit_events WHERE id = 'au-1'`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted: %s", statement)
			}
		}
		read(t, s, func(q store.Queries) error {
			got, err := q.GetAuditEvent(ctx, e.ID)
			if err != nil {
				t.Fatal(err)
			}
			same(t, "the entry afterwards", got, e)
			return nil
		})
		// The interface has no way to change an entry either.
		typ := reflect.TypeOf((*store.Queries)(nil)).Elem()
		for i := 0; i < typ.NumMethod(); i++ {
			switch name := typ.Method(i).Name; name {
			case "InsertAuditEvent", "GetAuditEvent", "ListAuditEvents":
			default:
				if containsFold(name, "Audit") {
					t.Errorf("store.Queries has %s: the audit log has an insert and reads, and nothing else", name)
				}
			}
		}
	})

	t.Run("the audit log is read in order, a bounded part at a time", func(t *testing.T) {
		s := d.Open(t)
		// Two entries share a time: the id decides between them, ascending
		// in both orders.
		times := map[string]int64{"au-a": 10, "au-b": 20, "au-c": 20, "au-d": 30, "au-e": 40}
		write(t, s, func(q store.Queries) error {
			for _, id := range []string{"au-d", "au-a", "au-c", "au-e", "au-b"} {
				if err := q.InsertAuditEvent(ctx, store.AuditEvent{ID: id, Time: times[id], ActorKind: "system", Action: "x", Outcome: "success", Status: 200}); err != nil {
					return err
				}
			}
			return nil
		})
		walk := func(query store.AuditQuery) (ids []string) {
			read(t, s, func(q store.Queries) error {
				for {
					rows, err := q.ListAuditEvents(ctx, query)
					if err != nil {
						t.Fatal(err)
					}
					if len(rows) > query.Limit {
						t.Fatalf("%d entries for a limit of %d", len(rows), query.Limit)
					}
					for _, r := range rows {
						ids = append(ids, r.ID)
						query.AfterTime, query.AfterID = r.Time, r.ID
					}
					if len(rows) < query.Limit {
						return nil
					}
				}
			})
			return ids
		}
		same(t, "oldest first, two at a time", walk(store.AuditFromStart(false, 2)), []string{"au-a", "au-b", "au-c", "au-d", "au-e"})
		same(t, "newest first, two at a time", walk(store.AuditFromStart(true, 2)), []string{"au-e", "au-d", "au-b", "au-c", "au-a"})
		same(t, "newest first, one at a time", walk(store.AuditFromStart(true, 1)), []string{"au-e", "au-d", "au-b", "au-c", "au-a"})
		inWindow := store.AuditFromStart(true, 2)
		inWindow.Since, inWindow.Until = 20, 40
		same(t, "a window, newest first", walk(inWindow), []string{"au-d", "au-b", "au-c"})
		read(t, s, func(q store.Queries) error {
			if rows, err := q.ListAuditEvents(ctx, store.AuditQuery{Until: 1000}); err == nil {
				t.Errorf("the log was read without a limit: %d entries", len(rows))
			}
			return nil
		})
	})

	t.Run("the oldest changes of a cluster are deleted beyond a number, and no others", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			for _, c := range []store.Cluster{cluster("cl-1", "one"), cluster("cl-2", "two")} {
				if err := q.InsertCluster(ctx, c); err != nil {
					return err
				}
			}
			for _, c := range []store.Change{
				{ID: "ch-a", ClusterID: "cl-1", ObservedAt: 40}, {ID: "ch-b", ClusterID: "cl-1", ObservedAt: 10},
				{ID: "ch-c", ClusterID: "cl-1", ObservedAt: 30}, {ID: "ch-d", ClusterID: "cl-1", ObservedAt: 20},
				{ID: "ch-e", ClusterID: "cl-2", ObservedAt: 1}, {ID: "ch-f", ClusterID: "cl-2", ObservedAt: 2},
			} {
				c.Doc = "{}"
				if err := q.InsertChange(ctx, c); err != nil {
					return err
				}
			}
			return nil
		})
		var gone []string
		write(t, s, func(q store.Queries) (err error) {
			gone, err = q.DeleteChangesBeyond(ctx, "cl-1", 2)
			return err
		})
		slices.Sort(gone)
		same(t, "the changes deleted", gone, []string{"ch-b", "ch-d"})
		write(t, s, func(q store.Queries) (err error) {
			gone, err = q.DeleteChangesBeyond(ctx, "cl-1", 2)
			return err
		})
		same(t, "deleted when nothing is beyond the number", len(gone), 0)
		read(t, s, func(q store.Queries) error {
			var ids []string
			for _, cl := range []string{"cl-1", "cl-2"} {
				left, err := q.ListClusterChanges(ctx, cl, store.ChangesFromStart(true, 10))
				if err != nil {
					return err
				}
				for _, c := range left {
					ids = append(ids, c.ID)
				}
			}
			same(t, "the changes left", ids, []string{"ch-a", "ch-c", "ch-f", "ch-e"})
			return nil
		})
	})

	t.Run("the changes of a cluster are read a part at a time, by time and then id", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			for _, c := range []store.Cluster{cluster("cl-1", "one"), cluster("cl-2", "two")} {
				if err := q.InsertCluster(ctx, c); err != nil {
					return err
				}
			}
			// Three observed at one time, in an order of ids that is not the
			// order they are written in; upper case comes first.
			for _, c := range []store.Change{
				{ID: "ch-c", ClusterID: "cl-1", ObservedAt: 20}, {ID: "ch-a", ClusterID: "cl-1", ObservedAt: 20},
				{ID: "ch-B", ClusterID: "cl-1", ObservedAt: 20}, {ID: "ch-z", ClusterID: "cl-1", ObservedAt: 10},
				{ID: "ch-0", ClusterID: "cl-1", ObservedAt: 30}, {ID: "ch-x", ClusterID: "cl-2", ObservedAt: 20},
			} {
				c.Doc = "{}"
				if err := q.InsertChange(ctx, c); err != nil {
					return err
				}
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			for _, tc := range []struct {
				newest bool
				want   []string
			}{
				{true, []string{"ch-0", "ch-B", "ch-a", "ch-c", "ch-z"}},
				{false, []string{"ch-z", "ch-B", "ch-a", "ch-c", "ch-0"}},
			} {
				for limit := 1; limit <= 6; limit++ {
					var ids []string
					for from := store.ChangesFromStart(tc.newest, limit); ; {
						rows, err := q.ListClusterChanges(ctx, "cl-1", from)
						if err != nil {
							return err
						}
						for _, c := range rows {
							ids = append(ids, c.ID)
							from.AfterTime, from.AfterID = c.ObservedAt, c.ID
						}
						if len(rows) > limit {
							t.Fatalf("%d changes were read with the limit %d", len(rows), limit)
						}
						if len(rows) < limit {
							break
						}
					}
					same(t, fmt.Sprintf("newest first %v, %d at a time", tc.newest, limit), ids, tc.want)
				}
			}
			if _, err := q.ListClusterChanges(ctx, "cl-1", store.ChangesFromStart(true, 0)); err == nil {
				t.Error("the changes of a cluster were read without a limit")
			}
			return nil
		})
	})

	t.Run("a join token is used once", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")),
				q.InsertJoinToken(ctx, store.JoinToken{ID: "jt-1", ClusterID: "cl-1", SecretHash: "h", State: "active"}))
		})
		write(t, s, func(q store.Queries) error {
			if ok, err := q.UseJoinToken(ctx, "jt-1", 5); err != nil || !ok {
				t.Errorf("first use: %v, %v", ok, err)
			}
			if ok, err := q.UseJoinToken(ctx, "jt-1", 6); err != nil || ok {
				t.Errorf("second use: %v, %v", ok, err)
			}
			got, _ := q.GetJoinToken(ctx, "jt-1")
			same(t, "state", got.State, "used")
			same(t, "used at", got.UsedAt, ni(5))
			return nil
		})
	})

	t.Run("an attach link reads back as written and is used once", func(t *testing.T) {
		s := d.Open(t)
		l := store.AttachLink{ID: "al-1", ClusterID: "cl-1", SecretHash: "h-al", State: "active", ExpiresAt: 20, CreatedAt: 10,
			CreatedByKind: "user", CreatedByID: ns("us-1")}
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertCluster(ctx, cluster("cl-1", "one")), q.InsertAttachLink(ctx, l))
		})
		write(t, s, func(q store.Queries) error {
			got, err := q.GetAttachLink(ctx, "al-1")
			same(t, "by id", got, l)
			if err != nil {
				t.Error(err)
			}
			got, err = q.GetAttachLinkByHash(ctx, "h-al")
			same(t, "by hash", got, l)
			if err != nil {
				t.Error(err)
			}
			all, err := q.ListAttachLinks(ctx, "cl-1")
			same(t, "list", all, []store.AttachLink{l})
			if err != nil {
				t.Error(err)
			}
			return nil
		})
		// In a write of its own: PostgreSQL ends a transaction at a
		// refused statement.
		if err := s.Write(ctx, func(q store.Queries) error {
			return q.InsertAttachLink(ctx, store.AttachLink{ID: "al-2", ClusterID: "cl-1", SecretHash: "h-al", State: "active", CreatedByKind: "user"})
		}); !errors.Is(err, store.ErrConflict) {
			t.Errorf("a second link with the same hash: %v, want ErrConflict", err)
		}
		write(t, s, func(q store.Queries) error {
			if ok, err := q.SetAttachLinkProgress(ctx, "al-1", `[{"step":"x"}]`); err != nil || ok {
				t.Errorf("progress of an unclaimed link: %v, %v", ok, err)
			}
			c := store.AttachClaim{Key: "key-1", ClaimedAt: 12, Host: "laptop", Source: "192.0.2.7"}
			if ok, err := q.ClaimAttachLink(ctx, "al-1", c); err != nil || !ok {
				t.Errorf("first claim: %v, %v", ok, err)
			}
			if ok, err := q.ClaimAttachLink(ctx, "al-1", store.AttachClaim{Key: "key-2", ClaimedAt: 13, Host: "other", Source: "192.0.2.8"}); err != nil || ok {
				t.Errorf("second claim: %v, %v", ok, err)
			}
			if ok, err := q.ClaimAttachLink(ctx, "al-404", c); err != nil || ok {
				t.Errorf("claim of no link: %v, %v", ok, err)
			}
			if ok, err := q.SetAttachLinkProgress(ctx, "al-1", `[{"step":"x"}]`); err != nil || !ok {
				t.Errorf("progress: %v, %v", ok, err)
			}
			got, _ := q.GetAttachLink(ctx, "al-1")
			same(t, "claim key", got.ClaimKey, ns("key-1"))
			same(t, "claimed at", got.ClaimedAt, ni(12))
			same(t, "claim host", got.ClaimHost, ns("laptop"))
			same(t, "claim source", got.ClaimSource, ns("192.0.2.7"))
			same(t, "progress", got.Progress, ns(`[{"step":"x"}]`))
			same(t, "state after a claim", got.State, "active")
			return nil
		})
		write(t, s, func(q store.Queries) error {
			if ok, err := q.UseAttachLink(ctx, "al-1", 15, "jt-9"); err != nil || !ok {
				t.Errorf("first use: %v, %v", ok, err)
			}
			if ok, err := q.UseAttachLink(ctx, "al-1", 16, "jt-10"); err != nil || ok {
				t.Errorf("second use: %v, %v", ok, err)
			}
			got, _ := q.GetAttachLink(ctx, "al-1")
			same(t, "state", got.State, "used")
			same(t, "claim kept by the use", got.ClaimKey, ns("key-1"))
			if ok, err := q.ClaimAttachLink(ctx, "al-1", store.AttachClaim{Key: "key-1", ClaimedAt: 17}); err != nil || ok {
				t.Errorf("claim of a used link: %v, %v", ok, err)
			}
			same(t, "used at", got.UsedAt, ni(15))
			same(t, "join token", got.JoinTokenID, ns("jt-9"))
			for i, want := range []bool{true, true, false} {
				if ok, err := q.NoteDeniedAttachLinkFetch(ctx, "al-1", 2); err != nil || ok != want {
					t.Errorf("refused fetch %d counted: %v, %v, want %v", i+1, ok, err, want)
				}
			}
			got, _ = q.GetAttachLink(ctx, "al-1")
			same(t, "refused fetches counted", got.DeniedFetches, int64(2))
			if ok, err := q.DeleteAttachLink(ctx, "al-1"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			if _, err := q.GetAttachLink(ctx, "al-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("read after delete: %v", err)
			}
			return nil
		})
	})

	t.Run("what has expired is deleted, and nothing else", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return errors.Join(q.InsertUser(ctx, user("us-1", "alice")),
				q.InsertSession(ctx, store.Session{ID: "se-expired", SecretHash: "h1", UserID: "us-1", ExpiresAt: 100, LastSeenAt: 90}),
				q.InsertSession(ctx, store.Session{ID: "se-idle", SecretHash: "h2", UserID: "us-1", ExpiresAt: 1000, LastSeenAt: 50}),
				q.InsertSession(ctx, store.Session{ID: "se-live", SecretHash: "h3", UserID: "us-1", ExpiresAt: 1000, LastSeenAt: 90}),
				q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: "s", Key: "old", CreatedAt: 10}),
				q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: "s", Key: "new", CreatedAt: 99}))
		})
		write(t, s, func(q store.Queries) error {
			// A login token that ends at the time given has ended.
			for _, k := range []store.Token{
				{ID: "tk-ended", Kind: store.TokenKindLogin, ExpiresAt: 100}, {ID: "tk-works", Kind: store.TokenKindLogin, ExpiresAt: 101},
				{ID: "tk-api", Kind: "api", ExpiresAt: 1},
			} {
				k.SecretHash, k.Role, k.Scope, k.ClusterIds, k.CreatedBy = "h-"+k.ID, "viewer", "fleet", "[]", "us-1"
				if err := q.InsertToken(ctx, k); err != nil {
					return err
				}
			}
			if ids, err := q.DeleteExpiredLoginTokens(ctx, 100); err != nil || !slices.Equal(ids, []string{"tk-ended"}) {
				t.Errorf("login tokens deleted: %v, %v", ids, err)
			}
			if n, err := q.DeleteExpiredSessions(ctx, 100, 60); err != nil || n != 2 {
				t.Errorf("sessions deleted: %d, %v", n, err)
			}
			// Of the operations only those that ended, by the time of the end.
			for _, o := range []store.Operation{
				{ID: "op-old", State: "succeeded", UpdatedAt: 99}, {ID: "op-old-failed", State: "failed", UpdatedAt: 99},
				{ID: "op-kept", State: "succeeded", UpdatedAt: 100}, {ID: "op-runs", State: "running", UpdatedAt: 1}, {ID: "op-waits", State: "pending", UpdatedAt: 1},
			} {
				o.Kind, o.TargetType, o.TargetID = "refresh", "clusters", "cl-1"
				if err := q.InsertOperation(ctx, o); err != nil {
					return err
				}
			}
			if n, err := q.DeleteFinishedOperationsBefore(ctx, 100); err != nil || n != 2 {
				t.Errorf("finished operations deleted: %d, %v", n, err)
			}
			var ops []string
			left, err := q.ListOperations(ctx)
			for _, o := range left {
				ops = append(ops, o.ID)
			}
			if want := []string{"op-kept", "op-runs", "op-waits"}; err != nil || !slices.Equal(ops, want) {
				t.Errorf("operations left: %v, %v, want %v", ops, err, want)
			}
			if n, err := q.DeleteIdempotencyKeysBefore(ctx, 10); err != nil || n != 1 {
				t.Errorf("idempotency keys deleted: %d, %v", n, err)
			}
			if _, err := q.GetSessionByHash(ctx, "h3"); err != nil {
				t.Errorf("the live session: %v", err)
			}
			if _, err := q.GetIdempotencyKey(ctx, "s", "new"); err != nil {
				t.Errorf("the recent idempotency key: %v", err)
			}
			return nil
		})
	})

	t.Run("an idempotency scope is the digest of a caller that may hold any byte", func(t *testing.T) {
		// The API stores the scope of a key as the hexadecimal SHA-256 of
		// the caller and the operation, so that a caller's name with a NUL
		// byte in it, which PostgreSQL text cannot hold, is stored all the
		// same, and two callers never share a scope.
		s := d.Open(t)
		scope := func(caller, operation string) string {
			sum := sha256.Sum256([]byte(caller + "\x00" + operation))
			return hex.EncodeToString(sum[:])
		}
		a, b := scope("token:to-\x00a", "createToken"), scope("token:to-\x00b", "createToken")
		write(t, s, func(q store.Queries) error {
			return errors.Join(
				q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: a, Key: "k", RequestHash: "ra", CreatedAt: 1, CreatedID: "to-1", Response: "{}"}),
				q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: b, Key: "k", RequestHash: "rb", CreatedAt: 1, CreatedID: "to-2", Response: "{}"}))
		})
		read(t, s, func(q store.Queries) error {
			for sc, want := range map[string]string{a: "to-1", b: "to-2"} {
				got, err := q.GetIdempotencyKey(ctx, sc, "k")
				if err != nil || got.CreatedID != want || got.Scope != sc {
					t.Errorf("the key of scope %s: %+v, %v; want the one created as %s", sc, got, err, want)
				}
			}
			return nil
		})
	})

	t.Run("a lease has one holder until it expires or is released", func(t *testing.T) {
		s := d.Open(t)
		acquire := func(holder string, now, until int64) bool {
			var got bool
			write(t, s, func(q store.Queries) error {
				var err error
				got, err = q.AcquireLease(ctx, "jobs", holder, now, until)
				return err
			})
			return got
		}
		if !acquire("a", 0, 10) {
			t.Error("a free lease was not given")
		}
		if acquire("b", 5, 15) {
			t.Error("a held lease was given to another holder")
		}
		if !acquire("a", 5, 20) {
			t.Error("the holder could not renew")
		}
		if acquire("b", 19, 30) {
			t.Error("a renewed lease was given to another holder before it expired")
		}
		lease := func() (l store.Lease, err error) {
			read(t, s, func(q store.Queries) error { l, err = q.GetLease(ctx, "jobs"); return nil })
			return l, err
		}
		if l, err := lease(); err != nil || l != (store.Lease{Name: "jobs", Holder: "a", ExpiresAt: 20}) {
			t.Errorf("the lease reads %+v, %v", l, err)
		}
		if !acquire("b", 20, 30) {
			t.Error("an expired lease was not given")
		}
		write(t, s, func(q store.Queries) error {
			if ok, err := q.ReleaseLease(ctx, "jobs", "a"); err != nil || ok {
				t.Errorf("release by a former holder: %v, %v", ok, err)
			}
			if ok, err := q.ReleaseLease(ctx, "jobs", "b"); err != nil || !ok {
				t.Errorf("release by the holder: %v, %v", ok, err)
			}
			return nil
		})
		if _, err := lease(); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a released lease reads %v", err)
		}
		if !acquire("a", 21, 40) {
			t.Error("a released lease was not given")
		}
	})

	t.Run("writes from many goroutines do not fail and do not interleave", func(t *testing.T) {
		s := d.Open(t)
		write(t, s, func(q store.Queries) error {
			return q.InsertOperation(ctx, store.Operation{ID: "counter", State: "0"})
		})
		const workers, each = 8, 25
		var wg sync.WaitGroup
		errs := make(chan error, 2*workers*each)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < each; i++ {
					// Read, then write what was read plus one: lost
					// when two transactions overlap.
					errs <- s.Write(ctx, func(q store.Queries) error {
						op, err := q.GetOperation(ctx, "counter")
						if err != nil {
							return err
						}
						var n int
						if _, err := fmt.Sscan(op.State, &n); err != nil {
							return err
						}
						op.State = fmt.Sprint(n + 1)
						_, err = q.UpdateOperation(ctx, op)
						return err
					})
					// Reads go on meanwhile.
					errs <- s.Read(ctx, func(q store.Queries) error { _, err := q.ListOperations(ctx); return err })
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("under concurrent use: %v", err)
			}
		}
		read(t, s, func(q store.Queries) error {
			op, _ := q.GetOperation(ctx, "counter")
			same(t, "the counter", op.State, fmt.Sprint(workers*each))
			return nil
		})
	})

	t.Run("link bindings", func(t *testing.T) {
		s := d.Open(t)
		const b1, b2, b3 = "000000000000000000000000000000b1", "000000000000000000000000000000b2", "000000000000000000000000000000b3"
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
				return err
			}
			if err := q.InsertCluster(ctx, cluster("cl-2", "two")); err != nil {
				return err
			}
			if _, err := q.GetCurrentLinkBinding(ctx, "cl-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the binding of a cluster that was never attached: %v", err)
			}
			if ok, err := q.RevokeLinkBindings(ctx, "cl-1", 5); err != nil || ok {
				t.Errorf("revoking where there is nothing: %v, %v", ok, err)
			}
			return q.InsertLinkBinding(ctx, b1, "cl-1", 10)
		})
		// A new binding is pending, and the cluster's only one.
		read(t, s, func(q store.Queries) error {
			got, err := q.GetCurrentLinkBinding(ctx, "cl-1")
			same(t, "the pending binding", got, store.LinkBinding{Binding: b1, ClusterID: "cl-1", State: store.LinkBindingPending, CreatedAt: 10,
				Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach})
			if _, err2 := q.GetCurrentLinkBinding(ctx, "cl-2"); err != nil || !errors.Is(err2, store.ErrNotFound) {
				t.Errorf("current bindings: %v, and of another cluster %v", err, err2)
			}
			if _, err := q.GetLinkBinding(ctx, b2); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a binding that was never made: %v", err)
			}
			return nil
		})
		// A second binding beside one that is not revoked is a conflict,
		// pending or active; the first stays as it was.
		for _, state := range []string{store.LinkBindingPending, store.LinkBindingActive} {
			err := s.Write(ctx, func(q store.Queries) error { return q.InsertLinkBinding(ctx, b2, "cl-1", 11) })
			if !errors.Is(err, store.ErrConflict) {
				t.Errorf("a second binding beside a %s one: %v, want ErrConflict", state, err)
			}
			write(t, s, func(q store.Queries) error {
				ok, err := q.ActivateLinkBinding(ctx, b1)
				if want := state == store.LinkBindingPending; err != nil || ok != want {
					t.Errorf("activating a %s binding: %v, %v", state, ok, err)
				}
				return nil
			})
		}
		for name, fn := range map[string]func(q store.Queries) error{
			"a binding of a cluster that does not exist": func(q store.Queries) error { return q.InsertLinkBinding(ctx, b3, "cl-none", 1) },
			"a binding that is not 32 characters":        func(q store.Queries) error { return q.InsertLinkBinding(ctx, "short", "cl-2", 1) },
			"a binding in upper case": func(q store.Queries) error {
				return q.InsertLinkBinding(ctx, "000000000000000000000000000000B9", "cl-2", 1)
			},
			"a binding that is not hexadecimal": func(q store.Queries) error {
				return q.InsertLinkBinding(ctx, "00000000000000000000000000000 g9", "cl-2", 1)
			},
			// SQLite's length() and GLOB stop at a NUL byte.
			"a binding with more after a NUL byte": func(q store.Queries) error {
				return q.InsertLinkBinding(ctx, "000000000000000000000000000000b9\x00ZZ not hex", "cl-2", 1)
			},
			"a binding of 32 bytes with a NUL byte": func(q store.Queries) error {
				return q.InsertLinkBinding(ctx, "0000000000000000\x00"+"0000000000000b9", "cl-2", 1)
			},
			"the same binding for another cluster": func(q store.Queries) error { return q.InsertLinkBinding(ctx, b1, "cl-2", 1) },
		} {
			if err := s.Write(ctx, fn); err == nil {
				t.Errorf("%s was recorded", name)
			}
		}
		// Detach, then a new attach: the old binding is revoked and stays
		// known, the new one is the current one.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.RevokeLinkBindings(ctx, "cl-1", 20); err != nil || !ok {
				t.Errorf("revoke: %v, %v", ok, err)
			}
			if ok, err := q.RevokeLinkBindings(ctx, "cl-1", 21); err != nil || ok {
				t.Errorf("a second revoke: %v, %v", ok, err)
			}
			if _, err := q.GetCurrentLinkBinding(ctx, "cl-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the current binding of a detached cluster: %v", err)
			}
			return q.InsertLinkBinding(ctx, b2, "cl-1", 30)
		})
		read(t, s, func(q store.Queries) error {
			old, err := q.GetLinkBinding(ctx, b1)
			same(t, "the revoked binding", old, store.LinkBinding{Binding: b1, ClusterID: "cl-1", State: store.LinkBindingRevoked, CreatedAt: 10, RevokedAt: ni(20),
				Form: store.LinkFormDeployment, BoundBy: store.LinkBoundByAttach})
			cur, err2 := q.GetCurrentLinkBinding(ctx, "cl-1")
			if err != nil || err2 != nil || cur.Binding != b2 || cur.State != store.LinkBindingPending {
				t.Errorf("after a new attach: %+v, %v, %v", cur, err, err2)
			}
			return nil
		})
		// A revoked binding is final, through the interface and around it.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.ActivateLinkBinding(ctx, b1); err != nil || ok {
				t.Errorf("activating a revoked binding: %v, %v", ok, err)
			}
			return nil
		})
		for _, statement := range []string{
			`UPDATE link_bindings SET state = 'active', revoked_at = NULL WHERE binding = '` + b1 + `'`,
			`UPDATE link_bindings SET state = 'pending', revoked_at = NULL WHERE binding = '` + b1 + `'`,
			`UPDATE link_bindings SET revoked_at = 99 WHERE binding = '` + b1 + `'`,
			`UPDATE link_bindings SET cluster_id = 'cl-2' WHERE binding = '` + b2 + `'`,
			`UPDATE link_bindings SET binding = '` + b3 + `' WHERE binding = '` + b2 + `'`,
			`UPDATE link_bindings SET state = 'revoked' WHERE binding = '` + b2 + `'`,
			`UPDATE link_bindings SET state = 'gone' WHERE binding = '` + b2 + `'`,
			// cl-2 has no binding, so only "a binding starts pending" stands
			// in the way of these two.
			`INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('` + b3 + `', 'cl-2', 'active', 1)`,
			`INSERT INTO link_bindings (binding, cluster_id, state, created_at, revoked_at) VALUES ('` + b3 + `', 'cl-2', 'revoked', 1, 2)`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted: %s", statement)
			}
		}
		// A cluster whose only binding is revoked: nothing but the rule
		// that a revoked binding is final stands in the way.
		const b4 = "000000000000000000000000000000b4"
		write(t, s, func(q store.Queries) error {
			if err := q.InsertLinkBinding(ctx, b4, "cl-2", 40); err != nil {
				return err
			}
			_, err := q.RevokeLinkBindings(ctx, "cl-2", 41)
			return err
		})
		for _, state := range []string{"active", "pending"} {
			if err := d.Exec(ctx, s, `UPDATE link_bindings SET state = '`+state+`', revoked_at = NULL WHERE binding = '`+b4+`'`); err == nil {
				t.Errorf("the database made the only, revoked binding of a cluster %s again", state)
			}
		}
		write(t, s, func(q store.Queries) error {
			if ok, err := q.ActivateLinkBinding(ctx, b2); err != nil || !ok {
				t.Errorf("activate: %v, %v", ok, err)
			}
			return nil
		})
		if err := d.Exec(ctx, s, `UPDATE link_bindings SET state = 'pending' WHERE binding = '`+b2+`'`); err == nil {
			t.Error("the database took an active binding back to pending")
		}

		// Marks: one per stream of a binding, never lower than it was.
		write(t, s, func(q store.Queries) error {
			if _, err := q.GetLinkStreamMark(ctx, b2, "s-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the mark of a stream nothing was committed for: %v", err)
			}
			for _, mark := range []int64{7, 3, 9, 9, 8} {
				if err := q.RaiseLinkStreamMark(ctx, b2, "s-1", mark); err != nil {
					return err
				}
			}
			if err := q.RaiseLinkStreamMark(ctx, b2, strings.Repeat("s", 64), 1); err != nil {
				return err
			}
			return q.RaiseLinkStreamMark(ctx, b2, "s-2", 0)
		})
		// A mark is taken only for an active binding, under a name of 1 to
		// 64 characters. b1 is revoked; b5 is pending.
		const b5 = "000000000000000000000000000000b5"
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-3", "three")); err != nil {
				return err
			}
			return q.InsertLinkBinding(ctx, b5, "cl-3", 50)
		})
		for name, fn := range map[string]func(q store.Queries) error{
			"a mark for a revoked binding": func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b1, "s-1", 4) },
			"a mark for a pending binding": func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b5, "s-1", 4) },
			"a mark for a stream with a megabyte after a NUL byte": func(q store.Queries) error {
				return q.RaiseLinkStreamMark(ctx, b2, "s\x00"+strings.Repeat("x", 1<<20), 1)
			},
			"a mark for a short stream with a NUL byte":  func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b2, "s\x00x", 1) },
			"a mark for a stream of 33 two-byte letters": func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b2, strings.Repeat("é", 33), 1) },
			"a mark for a stream without a name":         func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b2, "", 4) },
			"a mark for a stream of 65 characters":       func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b2, strings.Repeat("s", 65), 4) },
		} {
			if err := s.Write(ctx, fn); err == nil {
				t.Errorf("%s was recorded", name)
			}
		}
		read(t, s, func(q store.Queries) error {
			for _, c := range []struct {
				binding, stream string
				want            int64
			}{{b2, "s-1", 9}, {b2, "s-2", 0}} {
				got, err := q.GetLinkStreamMark(ctx, c.binding, c.stream)
				if err != nil || got != c.want {
					t.Errorf("the mark of %s of %s: %d, %v, want %d", c.stream, c.binding, got, err, c.want)
				}
			}
			return nil
		})
		for _, statement := range []string{
			`UPDATE link_stream_marks SET mark = 8 WHERE binding = '` + b2 + `' AND stream = 's-1'`,
			`UPDATE link_stream_marks SET stream = 's-9' WHERE binding = '` + b2 + `' AND stream = 's-1'`,
			`INSERT INTO link_stream_marks (binding, stream, mark) VALUES ('` + b2 + `', 's-3', -1)`,
			`INSERT INTO link_stream_marks (binding, stream, mark) VALUES ('` + b3 + `', 's-1', 1)`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted: %s", statement)
			}
		}
		// A binding that is revoked keeps its marks and takes no more: not
		// a new stream, and not a higher position of one it has.
		write(t, s, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, cluster("cl-4", "four")); err != nil {
				return err
			}
			const b6 = "000000000000000000000000000000b6"
			if err := q.InsertLinkBinding(ctx, b6, "cl-4", 60); err != nil {
				return err
			}
			if _, err := q.ActivateLinkBinding(ctx, b6); err != nil {
				return err
			}
			if err := q.RaiseLinkStreamMark(ctx, b6, "s-1", 5); err != nil {
				return err
			}
			_, err := q.RevokeLinkBindings(ctx, "cl-4", 61)
			return err
		})
		for _, stream := range []string{"s-1", "s-2"} {
			if err := s.Write(ctx, func(q store.Queries) error {
				return q.RaiseLinkStreamMark(ctx, "000000000000000000000000000000b6", stream, 6)
			}); err == nil {
				t.Errorf("a mark of %s was taken for a binding after it was revoked", stream)
			}
		}
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetLinkStreamMark(ctx, "000000000000000000000000000000b6", "s-1"); err != nil || got != 5 {
				t.Errorf("the mark of a revoked binding: %d, %v, want 5", got, err)
			}
			return nil
		})
		if err := d.Exec(ctx, s, `UPDATE link_stream_marks SET mark = 7 WHERE binding = '000000000000000000000000000000b6'`); err == nil {
			t.Error("the database raised a mark of a revoked binding")
		}

		// Bindings and marks go with the record of their cluster, and only
		// with it.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.DeleteCluster(ctx, "cl-1"); err != nil || !ok {
				t.Errorf("delete: %v, %v", ok, err)
			}
			return nil
		})
		read(t, s, func(q store.Queries) error {
			for _, b := range []string{b1, b2} {
				if _, err := q.GetLinkBinding(ctx, b); !errors.Is(err, store.ErrNotFound) {
					t.Errorf("binding %s after its cluster was deleted: %v", b, err)
				}
			}
			if _, err := q.GetLinkStreamMark(ctx, b2, "s-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a mark after its cluster was deleted: %v", err)
			}
			return nil
		})
	})

	t.Run("the epoch of the agent link", func(t *testing.T) {
		s := d.Open(t)
		const (
			b1 = "000000000000000000000000000000e1"
			b2 = "000000000000000000000000000000e2"
			b3 = "000000000000000000000000000000e3"
		)
		session := func(clusterID string) (got store.LinkSession, err error) {
			rerr := s.Read(ctx, func(q store.Queries) error {
				got, err = q.GetLinkSession(ctx, clusterID)
				return nil
			})
			if rerr != nil {
				t.Fatal(rerr)
			}
			return got, err
		}
		open := func(clusterID, binding, stream string) (epoch int64, err error) {
			err = s.Write(ctx, func(q store.Queries) error {
				epoch, err = q.OpenLinkSession(ctx, clusterID, binding, stream)
				return err
			})
			return epoch, err
		}
		write(t, s, func(q store.Queries) error {
			for _, c := range []store.Cluster{cluster("cl-1", "one"), cluster("cl-2", "two")} {
				if err := q.InsertCluster(ctx, c); err != nil {
					return err
				}
			}
			if err := q.InsertLinkBinding(ctx, b1, "cl-1", 10); err != nil {
				return err
			}
			return q.InsertLinkBinding(ctx, b3, "cl-2", 10)
		})
		if _, err := session("cl-1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the session of a cluster that never had one: %v, want ErrNotFound", err)
		}
		// Only the active binding of the cluster is granted a session.
		if _, err := open("cl-1", b1, "s-1"); err == nil {
			t.Error("a session was granted to a pending binding")
		}
		write(t, s, func(q store.Queries) error {
			for _, b := range []string{b1, b3} {
				if ok, err := q.ActivateLinkBinding(ctx, b); err != nil || !ok {
					t.Errorf("activate %s: %v, %v", b, ok, err)
				}
			}
			return nil
		})
		for name, try := range map[string]func() (int64, error){
			"the active binding of another cluster": func() (int64, error) { return open("cl-1", b3, "s-1") },
			"a binding that does not exist":         func() (int64, error) { return open("cl-1", b2, "s-1") },
			"a cluster that does not exist":         func() (int64, error) { return open("cl-none", b1, "s-1") },
			"a stream without a name":               func() (int64, error) { return open("cl-1", b1, "") },
			"a stream of 65 bytes":                  func() (int64, error) { return open("cl-1", b1, strings.Repeat("s", 65)) },
			"a stream with a NUL byte":              func() (int64, error) { return open("cl-1", b1, "s\x00x") },
		} {
			if epoch, err := try(); err == nil {
				t.Errorf("%s: a session was granted, epoch %d", name, epoch)
			}
		}
		if _, err := session("cl-1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a refused session left a record: %v", err)
		}
		// Every session has the next epoch, whichever stream asks.
		for i, stream := range []string{"s-1", "s-1", "s-2"} {
			epoch, err := open("cl-1", b1, stream)
			if err != nil || epoch != int64(i+1) {
				t.Errorf("session %d: epoch %d, %v", i+1, epoch, err)
			}
		}
		got, err := session("cl-1")
		same(t, "the session", got, store.LinkSession{ClusterID: "cl-1", Epoch: 3, Binding: ns(b1), Stream: ns("s-2")})
		if err != nil {
			t.Error(err)
		}
		// The database holds the epoch up also against a statement that
		// goes around the interface.
		for _, statement := range []string{
			`UPDATE link_sessions SET epoch = 3 WHERE cluster_id = 'cl-1'`,
			`UPDATE link_sessions SET epoch = 2 WHERE cluster_id = 'cl-1'`,
			`UPDATE link_sessions SET stream = 's-9' WHERE cluster_id = 'cl-1'`,
			`UPDATE link_sessions SET epoch = 9, cluster_id = 'cl-2' WHERE cluster_id = 'cl-1'`,
			`UPDATE link_sessions SET epoch = 9, stream = NULL WHERE cluster_id = 'cl-1'`,
			`UPDATE link_sessions SET epoch = 9, binding = '` + b3 + `' WHERE cluster_id = 'cl-1'`,
			`INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES ('cl-2', 1, '` + b1 + `', 's-1')`,
			`INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES ('cl-2', -1, NULL, NULL)`,
			`INSERT INTO link_sessions (cluster_id, epoch, binding, stream) VALUES ('cl-2', 'x', NULL, NULL)`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted: %s", statement)
			}
		}
		// A revoked binding takes its session with it: the epoch is ended in
		// the statement that revokes, and the session is nobody's.
		write(t, s, func(q store.Queries) error {
			if ok, err := q.RevokeLinkBindings(ctx, "cl-1", 20); err != nil || !ok {
				t.Errorf("revoke: %v, %v", ok, err)
			}
			return nil
		})
		got, err = session("cl-1")
		same(t, "the session after its binding was revoked", got, store.LinkSession{ClusterID: "cl-1", Epoch: 4})
		if err != nil {
			t.Error(err)
		}
		if epoch, err := open("cl-1", b1, "s-1"); err == nil {
			t.Errorf("a session was granted to a revoked binding, epoch %d", epoch)
		}
		// A new binding goes on from the epoch; it does not start it again.
		write(t, s, func(q store.Queries) error {
			if err := q.InsertLinkBinding(ctx, b2, "cl-1", 30); err != nil {
				return err
			}
			_, err := q.ActivateLinkBinding(ctx, b2)
			return err
		})
		if epoch, err := open("cl-1", b2, "s-3"); err != nil || epoch != 5 {
			t.Errorf("the first session of a new binding: epoch %d, %v, want 5", epoch, err)
		}
		// A binding that is revoked before it ever had a session ends an
		// epoch as well: the cluster's first.
		write(t, s, func(q store.Queries) error {
			_, err := q.RevokeLinkBindings(ctx, "cl-2", 40)
			return err
		})
		got, err = session("cl-2")
		same(t, "the session of a cluster whose binding was revoked unused", got, store.LinkSession{ClusterID: "cl-2", Epoch: 1})
		if err != nil {
			t.Error(err)
		}
		// The epoch goes with the record of its cluster, and only with it.
		write(t, s, func(q store.Queries) error {
			_, err := q.DeleteCluster(ctx, "cl-1")
			return err
		})
		if _, err := session("cl-1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the session after its cluster was deleted: %v", err)
		}
	})

	t.Run("the agents of a cluster: one binding each, none revoked by another, one for today's form", func(t *testing.T) { agents(t, d) })
	t.Run("the agents' status is a cache of active bindings that never goes back in time", func(t *testing.T) { agentStatus(t, d) })

	t.Run("the view of the agent link", func(t *testing.T) {
		s := d.Open(t)
		const b1 = "000000000000000000000000000000f1"
		write := func(fn func(q store.Queries) error) error { return s.Write(ctx, fn) }
		if err := write(func(q store.Queries) error {
			for _, id := range []string{"c-view", "c-other"} {
				if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", AttachmentState: "pending"}); err != nil {
					return err
				}
			}
			if err := q.InsertLinkBinding(ctx, b1, "c-view", 1); err != nil {
				return err
			}
			_, err := q.ActivateLinkBinding(ctx, b1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		view := func(stream string, position int64) store.LinkView {
			return store.LinkView{ClusterID: "c-view", Binding: b1, Stream: stream, Position: position, KeyGeneration: "k1",
				Snapshot: "snap-1", SnapshotAsOf: position, SnapshotChunks: 2, PublishedAt: 7}
		}
		if err := s.Read(ctx, func(q store.Queries) error {
			if _, err := q.GetLinkView(ctx, "c-view"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a cluster without a view: %v, want ErrNotFound", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// A view stands at the mark of its stream, and nowhere else.
		for what, fn := range map[string]func(q store.Queries) error{
			"a view without a mark": func(q store.Queries) error { return q.PutLinkView(ctx, view("s-1", 4)) },
			"a view above its mark": func(q store.Queries) error {
				if err := q.RaiseLinkStreamMark(ctx, b1, "s-1", 3); err != nil {
					return err
				}
				return q.PutLinkView(ctx, view("s-1", 4))
			},
			"a view below its mark": func(q store.Queries) error {
				if err := q.RaiseLinkStreamMark(ctx, b1, "s-1", 5); err != nil {
					return err
				}
				return q.PutLinkView(ctx, view("s-1", 4))
			},
			"a view of a cluster without an active binding": func(q store.Queries) error {
				v := view("s-1", 4)
				v.ClusterID = "c-other"
				return q.PutLinkView(ctx, v)
			},
			"a view under another binding than the active one": func(q store.Queries) error {
				if err := q.RaiseLinkStreamMark(ctx, b1, "s-1", 4); err != nil {
					return err
				}
				v := view("s-1", 4)
				v.Binding = "000000000000000000000000000000f2"
				return q.PutLinkView(ctx, v)
			},
			"a gap without a reason of the protocol": func(q store.Queries) error {
				return q.InsertLinkGap(ctx, store.LinkGap{ClusterID: "c-view", Binding: b1, Stream: "s-1", Position: 4, Reason: "Because", At: 1})
			},
			"a first view that names a view before it": func(q store.Queries) error {
				return q.InsertLinkGap(ctx, store.LinkGap{ClusterID: "c-view", Binding: b1, Stream: "s-1", Position: 4, Reason: store.LinkGapNoPreviousView, At: 1,
					FromStream: sql.NullString{String: "s-0", Valid: true}, FromPosition: sql.NullInt64{Int64: 1, Valid: true}})
			},
			"a jump that names no view before it": func(q store.Queries) error {
				return q.InsertLinkGap(ctx, store.LinkGap{ClusterID: "c-view", Binding: b1, Stream: "s-1", Position: 4, Reason: store.LinkGapNewStream, At: 1})
			},
			"objects of another cluster": func(q store.Queries) error {
				return q.ReplaceLinkViewObjects(ctx, "c-view", []store.LinkViewObjects{{ClusterID: "c-other", Machine: "10.0.0.1", Objects: []byte{1}}})
			},
		} {
			if err := write(fn); err == nil {
				t.Errorf("%s was written", what)
			}
		}
		publish := func(stream string, position int64, machines ...string) {
			t.Helper()
			if err := write(func(q store.Queries) error {
				if err := q.RaiseLinkStreamMark(ctx, b1, stream, position); err != nil {
					return err
				}
				if err := q.PutLinkView(ctx, view(stream, position)); err != nil {
					return err
				}
				var rows []store.LinkViewObjects
				for _, m := range machines {
					rows = append(rows, store.LinkViewObjects{ClusterID: "c-view", Machine: m, Objects: []byte(stream + m)})
				}
				return q.ReplaceLinkViewObjects(ctx, "c-view", rows)
			}); err != nil {
				t.Fatal(err)
			}
		}
		publish("s-1", 4, "10.0.0.2", "10.0.0.1", "")
		publish("s-1", 6, "10.0.0.3", "10.0.0.1")
		if err := write(func(q store.Queries) error {
			if err := q.InsertLinkGap(ctx, store.LinkGap{ClusterID: "c-view", Binding: b1, Stream: "s-1", Position: 4, Reason: store.LinkGapNoPreviousView, At: 1}); err != nil {
				return err
			}
			return q.InsertLinkGap(ctx, store.LinkGap{ClusterID: "c-view", Binding: b1, Stream: "s-1", Position: 6, Reason: store.LinkGapOverflow, At: 2,
				FromStream: sql.NullString{String: "s-1", Valid: true}, FromPosition: sql.NullInt64{Int64: 4, Valid: true}})
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.Read(ctx, func(q store.Queries) error {
			got, err := q.GetLinkView(ctx, "c-view")
			if err != nil || got != view("s-1", 6) {
				t.Errorf("the view is %+v, %v", got, err)
			}
			rows, err := q.ListLinkViewObjects(ctx, "c-view")
			if err != nil || len(rows) != 2 || rows[0].Machine != "10.0.0.1" || rows[1].Machine != "10.0.0.3" || string(rows[1].Objects) != "s-110.0.0.3" {
				t.Errorf("the objects of the view are %+v, %v; want those of the last publication only, by machine", rows, err)
			}
			gaps, err := q.ListLinkGaps(ctx, "c-view")
			if err != nil || len(gaps) != 2 || gaps[0].Reason != store.LinkGapNoPreviousView || gaps[1].Reason != store.LinkGapOverflow ||
				gaps[1].FromPosition.Int64 != 4 || gaps[0].ID >= gaps[1].ID {
				t.Errorf("the gap markers are %+v, %v", gaps, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// Statements that go around the interface are held to the same.
		if d.Exec != nil {
			for what, statement := range map[string]string{
				"a view moved off its mark": `UPDATE link_views SET position = 5 WHERE cluster_id = 'c-view'`,
				// A change no CHECK refuses, so that only the trigger can.
				"a gap marker changed": `UPDATE link_gaps SET at = at + 1`,
			} {
				if err := d.Exec(ctx, s, statement); err == nil {
					t.Errorf("%s by a raw statement", what)
				}
			}
		}
		// A cluster takes its view with it.
		if err := write(func(q store.Queries) error { _, err := q.DeleteCluster(ctx, "c-view"); return err }); err != nil {
			t.Fatal(err)
		}
		if err := s.Read(ctx, func(q store.Queries) error {
			rows, _ := q.ListLinkViewObjects(ctx, "c-view")
			gaps, _ := q.ListLinkGaps(ctx, "c-view")
			if _, err := q.GetLinkView(ctx, "c-view"); !errors.Is(err, store.ErrNotFound) || len(rows)+len(gaps) != 0 {
				t.Errorf("a deleted cluster left its view: %v, %d rows of objects, %d gaps", err, len(rows), len(gaps))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("gap markers are kept to the newest of each cluster", func(t *testing.T) {
		s := d.Open(t)
		gap := func(cluster string, position int64) store.LinkGap {
			return store.LinkGap{ClusterID: cluster, Binding: "000000000000000000000000000000f1", Stream: "s-1", Position: position,
				Reason: store.LinkGapNoPreviousView, At: position}
		}
		write(t, s, func(q store.Queries) error {
			for _, id := range []string{"c-many", "c-few"} {
				if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", AttachmentState: "pending"}); err != nil {
					return err
				}
			}
			for p := int64(0); p < 3; p++ {
				if err := q.InsertLinkGap(ctx, gap("c-few", p)); err != nil {
					return err
				}
			}
			// The bound holds inside one transaction too.
			for p := int64(0); p < store.LinkGapsKept+1; p++ {
				if err := q.InsertLinkGap(ctx, gap("c-many", p)); err != nil {
					return err
				}
			}
			return nil
		})
		const extra = 5
		for p := int64(store.LinkGapsKept + 1); p < store.LinkGapsKept+extra; p++ {
			write(t, s, func(q store.Queries) error { return q.InsertLinkGap(ctx, gap("c-many", p)) })
		}
		positions := func(cluster string) []int64 {
			t.Helper()
			var got []int64
			if err := s.Read(ctx, func(q store.Queries) error {
				gaps, err := q.ListLinkGaps(ctx, cluster)
				for _, g := range gaps {
					got = append(got, g.Position)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return got
		}
		newest := func() {
			t.Helper()
			got := positions("c-many")
			if len(got) != store.LinkGapsKept || got[0] != extra || got[len(got)-1] != store.LinkGapsKept+extra-1 {
				t.Fatalf("after %d markers the store keeps %d, from %v to %v; want the newest %d, from %d",
					store.LinkGapsKept+extra, len(got), first(got), last(got), store.LinkGapsKept, extra)
			}
			for i := 1; i < len(got); i++ {
				if got[i] != got[i-1]+1 {
					t.Fatalf("the kept markers skip from %d to %d", got[i-1], got[i])
				}
			}
		}
		newest()
		if got := positions("c-few"); len(got) != 3 {
			t.Errorf("another cluster's markers are %v; want its 3", got)
		}
		// The only delete the store allows is of markers beyond the bound:
		// the oldest marker kept, a marker of a cluster with few, or all of
		// them are refused, and no marker is changed.
		if d.Exec != nil {
			// In this order: a statement that removed every marker would let
			// the ones after it pass on no rows.
			for _, c := range []struct{ what, statement string }{
				{"a marker changed", `UPDATE link_gaps SET at = at + 1 WHERE cluster_id = 'c-many' AND position = 7`},
				{"the oldest marker kept deleted", `DELETE FROM link_gaps WHERE id = (SELECT min(id) FROM link_gaps WHERE cluster_id = 'c-many')`},
				{"a marker of a cluster with few deleted", `DELETE FROM link_gaps WHERE cluster_id = 'c-few' AND position = 0`},
				{"every marker deleted", `DELETE FROM link_gaps`},
			} {
				if err := d.Exec(ctx, s, c.statement); err == nil {
					t.Errorf("%s by a raw statement", c.what)
				}
			}
			newest()
			if got := positions("c-few"); len(got) != 3 || got[0] != 0 {
				t.Errorf("another cluster's markers are %v after the refused statements; want 0, 1, 2", got)
			}
		}
		// A deleted cluster still takes all its markers with it.
		write(t, s, func(q store.Queries) error { _, err := q.DeleteCluster(ctx, "c-many"); return err })
		if got := positions("c-many"); len(got) != 0 {
			t.Errorf("a deleted cluster left %d gap markers", len(got))
		}
		if got := positions("c-few"); len(got) != 3 {
			t.Errorf("deleting a cluster left another's markers at %v", got)
		}
	})

	t.Run("the link CA's record", func(t *testing.T) {
		s := d.Open(t)
		one, two := strings.Repeat("0a", 32), strings.Repeat("0b", 32)
		// The store does not parse the certificate: the hub checks it
		// against the fingerprint when it reads it.
		cert := "-----BEGIN CERTIFICATE-----\nTUlOT1NE\n-----END CERTIFICATE-----\n"
		write(t, s, func(q store.Queries) error {
			if _, err := q.GetLinkCA(ctx); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a store that never saw a CA: %v", err)
			}
			if filled, err := q.FillLinkCACertificate(ctx, one, cert); err != nil || filled {
				t.Errorf("filling the certificate of no record: %v, %v; want false", filled, err)
			}
			// A record as an earlier version made it: no certificate.
			return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: one}, 10)
		})
		if err := s.Write(ctx, func(q store.Queries) error {
			return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: two, Certificate: cert}, 11)
		}); !errors.Is(err, store.ErrConflict) {
			t.Errorf("a second record: %v, want ErrConflict", err)
		}
		for _, statement := range []string{
			`UPDATE link_ca SET fingerprint = '` + two + `'`,
			`UPDATE link_ca SET recorded_at = 12`,
			// Filling the certificate is the one change, and only alone.
			`UPDATE link_ca SET certificate = '` + cert + `', recorded_at = 12`,
			`UPDATE link_ca SET certificate = '` + cert + `', fingerprint = '` + two + `'`,
			`INSERT INTO link_ca (id, fingerprint, recorded_at) VALUES (2, '` + two + `', 1)`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted: %s", statement)
			}
		}
		write(t, s, func(q store.Queries) error {
			if filled, err := q.FillLinkCACertificate(ctx, two, cert); err != nil || filled {
				t.Errorf("filling the certificate under another fingerprint: %v, %v; want false", filled, err)
			}
			if filled, err := q.FillLinkCACertificate(ctx, one, cert); err != nil || !filled {
				t.Errorf("filling the certificate: %v, %v; want true", filled, err)
			}
			if filled, err := q.FillLinkCACertificate(ctx, one, strings.Replace(cert, "TUlOT1NE", "T1RIRVI=", 1)); err != nil || filled {
				t.Errorf("filling a certificate a second time: %v, %v; want false", filled, err)
			}
			return nil
		})
		for _, statement := range []string{
			`UPDATE link_ca SET certificate = ''`,
			`UPDATE link_ca SET certificate = '-----BEGIN CERTIFICATE-----\nT1RIRVI=\n-----END CERTIFICATE-----\n'`,
		} {
			if err := d.Exec(ctx, s, statement); err == nil {
				t.Errorf("the database accepted, after the certificate was filled: %s", statement)
			}
		}
		read(t, s, func(q store.Queries) error {
			if got, err := q.GetLinkCA(ctx); err != nil || got != (store.LinkCA{Fingerprint: one, Certificate: cert}) {
				t.Errorf("the record: %+v, %v", got, err)
			}
			return nil
		})
		// What is not a SHA-256 in lower-case hexadecimal is not recorded.
		fresh := d.Open(t)
		for _, bad := range []string{"", "0a", strings.Repeat("0A", 32), strings.Repeat("0a", 33),
			strings.Repeat("0a", 32) + "\x00 and more", strings.Repeat("0a", 16) + "\x00" + strings.Repeat("0a", 15) + "0"} {
			if err := fresh.Write(ctx, func(q store.Queries) error { return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: bad}, 1) }); err == nil {
				t.Errorf("the fingerprint %q was recorded", bad)
			}
		}
		// What is not a certificate in PEM, or names a private key, is not
		// recorded: the key never reaches the store.
		for name, bad := range map[string]string{
			"text before the block":       "x" + cert,
			"a key":                       "-----BEGIN PRIVATE KEY-----\nTUlOT1NE\n-----END PRIVATE KEY-----\n",
			"a key after the certificate": cert + "-----BEGIN EC PRIVATE KEY-----\nTUlOT1NE\n-----END EC PRIVATE KEY-----\n",
			"too long":                    cert + strings.Repeat("A", 16384),
		} {
			if err := fresh.Write(ctx, func(q store.Queries) error {
				return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: one, Certificate: bad}, 1)
			}); err == nil {
				t.Errorf("%s was recorded as the certificate", name)
			}
		}
		// PostgreSQL refuses a NUL in any text; SQLite by the rule.
		if err := fresh.Write(ctx, func(q store.Queries) error {
			return q.InsertLinkCA(ctx, store.LinkCA{Fingerprint: one, Certificate: cert + "\x00"}, 1)
		}); err == nil {
			t.Error("a certificate with a NUL byte was recorded")
		}
	})

	notifications(t, d)
}

func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func first(p []int64) any {
	if len(p) == 0 {
		return "none"
	}
	return p[0]
}

func last(p []int64) any {
	if len(p) == 0 {
		return "none"
	}
	return p[len(p)-1]
}

// KindMigration holds the migration that lets upgrade requests be of kind
// kubernetes to what it keeps: a store opened with the migrations before it
// (before) gets a cluster and an upgrade request of kind talos with every
// column set; the same store opened again with every migration (after) gives
// them back as they were, and takes a request of kind kubernetes. before
// also returns a way to run one statement on its database, for what the
// store's own queries can no longer write at the earlier schema. before
// and after open the same database; before's store is closed here, after's
// by the caller.
func KindMigration(t *testing.T, before func(t *testing.T) (store.Store, func(stmt string) error), after func(t *testing.T) store.Store) {
	t.Helper()
	ctx := context.Background()
	const schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
	talos := store.UpgradeRequest{ID: "up-old", ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", AllowPreRelease: true,
		ChosenMachines: ns(`["10.0.0.2"]`), WorkersAtOnce: ns("10%"), Drain: true, DrainTimeoutSeconds: 900, PauseAfterFirstWorker: true,
		AllowTwoControlPlanes: true, State: "failed", Reason: ns("refused"), CancelRequested: true, RequestedByKind: "user",
		RequestedByID: ns("us-1"), CanceledByKind: ns("token"), CanceledByID: ns("tk-1"), CreatedAt: 1, UpdatedAt: 9,
		SentAt: sql.NullInt64{Int64: 2, Valid: true}, SentEpoch: sql.NullInt64{Int64: 3, Valid: true}, StartedAt: sql.NullInt64{Int64: 4, Valid: true},
		HeardAt: sql.NullInt64{Int64: 5, Valid: true}, EndedAt: sql.NullInt64{Int64: 6, Valid: true},
		Machines: `[{"machine":"10.0.0.2","controlPlane":true,"state":"failed"}]`, ResumeAsked: true, AgentEnded: true,
		CancelAt: sql.NullInt64{Int64: 7, Valid: true}, FrozenMachines: ns(`["10.0.0.2"]`), Resumed: true, TakeoverSent: true, PauseHeld: true,
		Schematic: ns(schematic), SchematicOverride: true, Revision: 4, RefusedBecause: ns("signatureMissing")}
	old, exec := before(t)
	write(t, old, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, cluster("cl-1", "one")); err != nil {
			return err
		}
		return nil
	})
	// The store's own queries name the later columns: the request and the
	// words of an agent of the earlier schema are written as that schema
	// has them.
	if err := exec(`INSERT INTO upgrade_requests (id, cluster_id, kind, to_version, allow_pre_release, chosen_machines, workers_at_once, drain,
		drain_timeout_seconds, pause_after_first_worker, allow_two_control_planes, state, reason, cancel_requested, requested_by_kind, requested_by_id,
		canceled_by_kind, canceled_by_id, created_at, updated_at, sent_at, sent_epoch, started_at, heard_at, ended_at, machines, resume_asked,
		agent_ended, cancel_at, frozen_machines, resumed, takeover_sent, pause_held, schematic, schematic_override, revision, refused_because)
		VALUES ('up-old', 'cl-1', 'talos', 'v1.14.7', TRUE, '["10.0.0.2"]', '10%', TRUE, 900, TRUE, TRUE, 'failed', 'refused', TRUE, 'user', 'us-1',
		'token', 'tk-1', 1, 9, 2, 3, 4, 5, 6, '[{"machine":"10.0.0.2","controlPlane":true,"state":"failed"}]', TRUE, TRUE, 7, '["10.0.0.2"]',
		TRUE, TRUE, TRUE, '` + schematic + `', TRUE, 4, 'signatureMissing')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`UPDATE clusters SET agent_upgrades = TRUE, agent_upgrades_epoch = 5, agent_upgrade_schematic_epoch = 5 WHERE id = 'cl-1'`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := after(t)
	read(t, s, func(q store.Queries) error {
		got, err := q.GetUpgradeRequest(ctx, "up-old")
		// Written before a request could accept anything: it accepted nothing.
		talos.AcceptedFindings = "[]"
		same(t, "a request of kind talos kept across the migration", got, talos)
		c, cerr := q.GetCluster(ctx, "cl-1")
		if c.AgentUpgradesEpoch != 5 || c.AgentUpgradeSchematicEpoch != 5 || c.AgentUpgradeKubernetesEpoch != 0 || c.AgentUpgradeStepsEpoch != 0 {
			t.Errorf("the cluster's words after the migration: %d, %d, %d, %d", c.AgentUpgradesEpoch, c.AgentUpgradeSchematicEpoch, c.AgentUpgradeKubernetesEpoch, c.AgentUpgradeStepsEpoch)
		}
		return errors.Join(err, cerr)
	})
	kube := store.UpgradeRequest{ID: "up-new", ClusterID: "cl-1", Kind: "kubernetes", ToVersion: "v1.37.2", Drain: true, DrainTimeoutSeconds: 600,
		State: "pending", RequestedByKind: "user", RequestedByID: ns("us-1"), CreatedAt: 10, UpdatedAt: 10, Machines: "[]"}
	write(t, s, func(q store.Queries) error { return q.InsertUpgradeRequest(ctx, kube) })
	read(t, s, func(q store.Queries) error {
		rows, err := q.ListUpgradeRequests(ctx, "cl-1")
		if len(rows) != 2 {
			t.Errorf("%d requests after the migration, want 2", len(rows))
		}
		return err
	})
}
