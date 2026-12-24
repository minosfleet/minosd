package apiserver

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// Who saved an intent and who asked for or canceled an apply request is
// named as the hub's record of the user holds them at the read: the e-mail
// address, else the display name; nothing for a user without either, for a
// token, or for a user the hub no longer has. A changed record is read
// anew, never kept with the object.
func TestActorsAreNamedFromTheUsersRecord(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	user := func(id, display, email string) store.User {
		u := store.User{ID: id, Issuer: "https://idp.example", Subject: id, Etag: "e", CreatedAt: store.Micros(clock)}
		u.DisplayName = sql.NullString{String: display, Valid: display != ""}
		u.Email = sql.NullString{String: email, Valid: email != ""}
		return u
	}
	write := func(fn func(q store.Queries) error) {
		t.Helper()
		if err := db.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	write(func(q store.Queries) error {
		for _, u := range []store.User{user("us-mail", "Ada", "ada@example.com"), user("us-shown", "Grace", ""), user("us-plain", "", "")} {
			if err := q.InsertUser(ctx, u); err != nil {
				return err
			}
		}
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		_, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0)
		return err
	})
	s, err := New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	as := func(id string) context.Context {
		return auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.KindUser, UserID: id})
	}
	name := func(a *server.Actor) string {
		if a == nil {
			return "<no actor>"
		}
		if a.Name == nil {
			return "<none>"
		}
		return *a.Name
	}

	created, err := s.CreateClusterIntent(as("us-mail"), server.CreateClusterIntentRequestObject{ClusterId: "cl-1", Body: &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  nodeLabels:\n    example.com/a: \"1\"\n")}})
	if err != nil {
		t.Fatal(err)
	}
	ci, ok := created.(server.CreateClusterIntent201JSONResponse)
	if !ok {
		t.Fatalf("create intent: %T", created)
	}
	if got := name(&ci.Body.SavedBy); got != "ada@example.com" {
		t.Errorf("the created intent's savedBy is named %q, want the e-mail", got)
	}
	read := func() string {
		t.Helper()
		got, err := s.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := got.(server.GetClusterIntent200JSONResponse)
		if !ok {
			t.Fatalf("read intent: %T", got)
		}
		return name(&r.Body.SavedBy)
	}
	if got := read(); got != "ada@example.com" {
		t.Errorf("the intent's savedBy is read as %q, want the e-mail", got)
	}
	// The record changes: the next read names the user as it is now.
	write(func(q store.Queries) error {
		u, err := q.GetUser(ctx, "us-mail")
		if err != nil {
			return err
		}
		u.Email = sql.NullString{String: "ada@new.example", Valid: true}
		_, err = q.UpdateUserSignIn(ctx, u)
		return err
	})
	if got := read(); got != "ada@new.example" {
		t.Errorf("after the user's e-mail changed the intent's savedBy is read as %q", got)
	}
	// The kept versions name who saved them the same way, in the list and
	// in the read of one.
	keptList, err := s.ListClusterIntentVersions(ctx, server.ListClusterIntentVersionsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := keptList.(server.ListClusterIntentVersions200JSONResponse); !ok || len(l.Items) != 1 || name(&l.Items[0].SavedBy) != "ada@new.example" {
		t.Errorf("the listed version's savedBy: %+v", keptList)
	}
	keptOne, err := s.GetClusterIntentVersion(ctx, server.GetClusterIntentVersionRequestObject{ClusterId: "cl-1", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := keptOne.(server.GetClusterIntentVersion200JSONResponse); !ok || name(&v.SavedBy) != "ada@new.example" {
		t.Errorf("the version's savedBy: %+v", keptOne)
	}

	write(func(q store.Queries) error {
		return seedSettings(ctx, q, "cl-1", "machine:\n  nodeLabels:\n    example.com/a: \"1\"\n", 1, clock, "10.5.0.2")
	})
	made, err := s.CreateApplyRequest(as("us-shown"), server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	ar, ok := made.(server.CreateApplyRequest201JSONResponse)
	if !ok {
		t.Fatalf("create apply request: %T", made)
	}
	if got := name(&ar.Body.RequestedBy); got != "Grace" {
		t.Errorf("the created request's requestedBy is named %q, want the display name", got)
	}
	canceled, err := s.CancelApplyRequest(as("us-plain"), server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: ar.Body.Id})
	if err != nil {
		t.Fatal(err)
	}
	cr, ok := canceled.(server.CancelApplyRequest200JSONResponse)
	if !ok {
		t.Fatalf("cancel: %T", canceled)
	}
	if got := name(cr.CanceledBy); got != "<none>" {
		t.Errorf("a user with neither e-mail nor display name is named %q", got)
	}
	// Two more requests, kept as the store holds them: one asked by a
	// token, one by a user the hub no longer has.
	write(func(q store.Queries) error {
		for _, r := range []store.ApplyRequest{
			{ID: "ar-token", RequestedByKind: string(server.ActorKindToken), RequestedByID: sql.NullString{String: "tk-1", Valid: true}},
			{ID: "ar-gone", RequestedByKind: string(server.ActorKindUser), RequestedByID: sql.NullString{String: "us-gone", Valid: true}},
		} {
			r.ClusterID, r.IntentVersion, r.IntentDigest, r.State, r.Machines = "cl-1", 1, *ci.Body.Digest, string(server.ApplyCanceled), "[]"
			r.CreatedAt, r.UpdatedAt = store.Micros(clock), store.Micros(clock)
			if err := q.InsertApplyRequest(ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	listed, err := s.ListApplyRequests(ctx, server.ListApplyRequestsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	l, ok := listed.(server.ListApplyRequests200JSONResponse)
	if !ok {
		t.Fatalf("list: %T", listed)
	}
	want := map[string]string{ar.Body.Id: "Grace", "ar-token": "<none>", "ar-gone": "<none>"}
	for _, r := range l.Items {
		if got := name(&r.RequestedBy); got != want[r.Id] {
			t.Errorf("listed %s: requestedBy named %q, want %q", r.Id, got, want[r.Id])
		}
		delete(want, r.Id)
	}
	if len(want) != 0 {
		t.Errorf("not listed: %v", want)
	}
	one, err := s.GetApplyRequest(ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: ar.Body.Id})
	if err != nil {
		t.Fatal(err)
	}
	g, ok := one.(server.GetApplyRequest200JSONResponse)
	if !ok {
		t.Fatalf("get: %T", one)
	}
	if name(&g.RequestedBy) != "Grace" || name(g.CanceledBy) != "<none>" {
		t.Errorf("read by id: requestedBy %q, canceledBy %q", name(&g.RequestedBy), name(g.CanceledBy))
	}
}

// The idempotency record keeps no name: a replay names the user as the
// record of the user holds them at the replay.
func TestAReplayNamesTheUserAnew(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	setEmail := func(email string) {
		t.Helper()
		if err := db.Write(ctx, func(q store.Queries) error {
			u, err := q.GetUser(ctx, "us-1")
			if errors.Is(err, store.ErrNotFound) {
				u = store.User{ID: "us-1", Issuer: "https://idp.example", Subject: "s", Etag: "e", CreatedAt: store.Micros(clock)}
				if err := q.InsertUser(ctx, u); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			u.Email = sql.NullString{String: email, Valid: true}
			_, err = q.UpdateUserSignIn(ctx, u)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setEmail("first@example.com")
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		_, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	as := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1"})
	ik, ak := "intent-key", "apply-key"
	intentBody := &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  nodeLabels:\n    example.com/a: \"1\"\n")}
	createIntent := func() string {
		t.Helper()
		got, err := s.CreateClusterIntent(as, server.CreateClusterIntentRequestObject{ClusterId: "cl-1", Params: server.CreateClusterIntentParams{IdempotencyKey: &ik}, Body: intentBody})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := got.(server.CreateClusterIntent201JSONResponse)
		if !ok || r.Body.SavedBy.Name == nil {
			t.Fatalf("create intent: %T %+v", got, got)
		}
		return *r.Body.SavedBy.Name
	}
	createApply := func() string {
		t.Helper()
		got, err := s.CreateApplyRequest(as, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Params: server.CreateApplyRequestParams{IdempotencyKey: &ak}, Body: &server.ApplyRequestCreate{IntentVersion: 1}})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := got.(server.CreateApplyRequest201JSONResponse)
		if !ok || r.Body.RequestedBy.Name == nil {
			t.Fatalf("create apply request: %T %+v", got, got)
		}
		return *r.Body.RequestedBy.Name
	}
	madeBy := createIntent()
	if err := db.Write(ctx, func(q store.Queries) error {
		return seedSettings(ctx, q, "cl-1", *intentBody.Patches, 1, clock, "10.5.0.2")
	}); err != nil {
		t.Fatal(err)
	}
	if a, b := madeBy, createApply(); a != "first@example.com" || b != "first@example.com" {
		t.Fatalf("first answers name %q and %q", a, b)
	}
	// Nothing of the user's record is kept in the idempotency records.
	if err := db.Read(ctx, func(q store.Queries) error {
		for scope, key := range map[string]string{idemScope(as, "createClusterIntent/cl-1"): ik, idemScope(as, "createApplyRequest/cl-1"): ak} {
			rec, err := q.GetIdempotencyKey(ctx, scope, key)
			if err != nil {
				return err
			}
			if strings.Contains(rec.Response, "example.com") || strings.Contains(rec.Response, `"name"`) {
				t.Errorf("the idempotency record of %s keeps a name: %s", key, rec.Response)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	setEmail("second@example.com")
	if a, b := createIntent(), createApply(); a != "second@example.com" || b != "second@example.com" {
		t.Errorf("replays name %q and %q, want the user as they are now", a, b)
	}
}
