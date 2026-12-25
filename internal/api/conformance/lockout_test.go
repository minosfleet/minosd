package conformance_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// TestNobodyShutsOutThemselvesOrTheWayBack: a person cannot disable or
// delete their own user, by session or by a token of theirs, and nobody can
// disable the user of the configured bootstrap admin. Others can still do
// both to that person, and a person can still rename themselves.
func TestNobodyShutsOutThemselvesOrTheWayBack(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	admin := h.hub.user(t, "lockout-admin")
	bind(t, h, client.SubjectKindUser, admin, client.Admin)
	person := h.hub.session(t, admin)
	token := &credential{bearer: issue(t, h, person, client.Admin).Secret}

	read := func(id string) client.User {
		t.Helper()
		got, err := h.c.GetUserWithResponse(ctx, id)
		if err != nil || got.JSON200 == nil {
			t.Fatalf("read the user %s: %v %s", id, err, got.Body)
		}
		return *got.JSON200
	}
	replace := func(cred *credential, id string, body client.UserReplace) *client.ReplaceUserResponse {
		t.Helper()
		resp, err := as(t, h, cred).ReplaceUserWithResponse(ctx, id, &client.ReplaceUserParams{IfMatch: `"` + read(id).Etag + `"`}, body)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	refused := func(what string, code int, body []byte, detail string) {
		t.Helper()
		if code != http.StatusConflict || !strings.Contains(string(body), detail) {
			t.Errorf("%s: %d %s, want 409 saying %q", what, code, body, detail)
		}
	}
	stillThere := func(what string) {
		t.Helper()
		if u := read(admin); u.Disabled {
			t.Errorf("after %s the user is disabled", what)
		}
		for name, cred := range map[string]*credential{"session": person, "token": token} {
			if me, err := as(t, h, cred).GetMeWithResponse(ctx); err != nil || me.StatusCode() != http.StatusOK || me.JSON200.UserId != admin {
				t.Errorf("after %s the %s no longer works: %v %s", what, name, err, me.Body)
			}
		}
	}

	for name, cred := range map[string]*credential{"session": person, "token": token} {
		resp := replace(cred, admin, client.UserReplace{Disabled: true})
		refused("disabling oneself by "+name, resp.StatusCode(), resp.Body, "you can't disable your own account")
		stillThere("disabling oneself by " + name)

		del, err := as(t, h, cred).DeleteUserWithResponse(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		refused("deleting oneself by "+name, del.StatusCode(), del.Body, "you can't delete your own account")
		stillThere("deleting oneself by " + name)
	}

	t.Run("one's own display name can be changed", func(t *testing.T) {
		resp := replace(person, admin, client.UserReplace{DisplayName: ptr("Lockout Admin")})
		if resp.StatusCode() != http.StatusOK || resp.JSON200.DisplayName == nil || *resp.JSON200.DisplayName != "Lockout Admin" {
			t.Errorf("renaming oneself: %d %s", resp.StatusCode(), resp.Body)
		}
		stillThere("renaming oneself")
	})

	t.Run("the bootstrap admin's user cannot be disabled", func(t *testing.T) {
		boot := h.userID
		for name, cred := range map[string]*credential{"session": person, "token": token} {
			resp := replace(cred, boot, client.UserReplace{Disabled: true})
			refused("disabling the bootstrap admin by "+name, resp.StatusCode(), resp.Body, "remove bootstrap-admin-subject from the minosd configuration")
		}
		if read(boot).Disabled {
			t.Error("the bootstrap admin's user was disabled")
		}
		// The same subject at another issuer is not the bootstrap admin.
		other, err := h.c.CreateUserWithResponse(ctx, nil, client.UserCreate{Issuer: "https://other-idp.example.test", Subject: bootstrapSubject})
		if err != nil || other.JSON201 == nil {
			t.Fatalf("create: %v %s", err, other.Body)
		}
		if resp := replace(person, other.JSON201.Id, client.UserReplace{Disabled: true}); resp.StatusCode() != http.StatusOK {
			t.Errorf("disabling a user of another issuer with the same subject: %d %s", resp.StatusCode(), resp.Body)
		}
	})

	t.Run("the bootstrap admin disabling themselves is told to change the configuration", func(t *testing.T) {
		resp, err := h.c.ReplaceUserWithResponse(ctx, h.userID, &client.ReplaceUserParams{IfMatch: `"` + read(h.userID).Etag + `"`}, client.UserReplace{Disabled: true})
		if err != nil {
			t.Fatal(err)
		}
		refused("the bootstrap admin disabling themselves", resp.StatusCode(), resp.Body, "remove bootstrap-admin-subject from the minosd configuration")
	})

	// A second admin, to delete the bootstrap admin's user at the end.
	second := h.hub.user(t, "lockout-second")
	bind(t, h, client.SubjectKindUser, second, client.Admin)
	other := h.hub.session(t, second)

	t.Run("another admin can disable and delete the person", func(t *testing.T) {
		resp, err := h.c.ReplaceUserWithResponse(ctx, admin, &client.ReplaceUserParams{IfMatch: `"` + read(admin).Etag + `"`}, client.UserReplace{Disabled: true})
		if err != nil || resp.StatusCode() != http.StatusOK || !resp.JSON200.Disabled {
			t.Fatalf("another admin disables the person: %v %s", err, resp.Body)
		}
		if me, _ := as(t, h, person).GetMeWithResponse(ctx); me.StatusCode() != http.StatusUnauthorized {
			t.Errorf("the session of a disabled person: %d", me.StatusCode())
		}
		del, err := h.c.DeleteUserWithResponse(ctx, admin)
		if err != nil || del.StatusCode() != http.StatusNoContent {
			t.Errorf("another admin deletes the person: %v %d %s", err, del.StatusCode(), del.Body)
		}
	})

	t.Run("the bootstrap admin's user is not created again disabled", func(t *testing.T) {
		del, err := as(t, h, other).DeleteUserWithResponse(ctx, h.userID)
		if err != nil || del.StatusCode() != http.StatusNoContent {
			t.Fatalf("another admin deletes the bootstrap admin's user: %v %s", err, del.Body)
		}
		resp, err := as(t, h, other).CreateUserWithResponse(ctx, nil, client.UserCreate{Issuer: testIssuer, Subject: bootstrapSubject, Disabled: true})
		if err != nil {
			t.Fatal(err)
		}
		refused("creating the bootstrap admin's user disabled", resp.StatusCode(), resp.Body, "remove bootstrap-admin-subject from the minosd configuration")
		again, err := as(t, h, other).CreateUserWithResponse(ctx, nil, client.UserCreate{Issuer: testIssuer, Subject: bootstrapSubject})
		if err != nil || again.StatusCode() != http.StatusCreated || again.JSON201.Disabled {
			t.Errorf("creating the bootstrap admin's user enabled: %v %s", err, again.Body)
		}
	})
}

// TestTheBootstrapAdminIsEnabledAtStart: a hub that starts with a bootstrap
// admin whose user is disabled enables it, with an audit entry, in one
// transaction; it does nothing when no bootstrap admin is configured, when
// the user is absent or enabled, or for the same subject at another issuer.
// It runs on the store of the tests, SQLite or PostgreSQL.
func TestTheBootstrapAdminIsEnabledAtStart(t *testing.T) {
	ctx := context.Background()
	st, _, _, err := openTestStore(ctx, t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := store.Micros(time.Now())
	insert := func(id, issuer, subject string, disabled bool) {
		t.Helper()
		if err := st.Write(ctx, func(q store.Queries) error {
			return q.InsertUser(ctx, store.User{ID: id, Issuer: issuer, Subject: subject, Disabled: disabled, Etag: "e0", CreatedAt: now,
				LastSignInAt: sql.NullInt64{Int64: now, Valid: true}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	user := func(id string) store.User {
		t.Helper()
		var u store.User
		if err := st.Read(ctx, func(q store.Queries) error {
			var err error
			u, err = q.GetUser(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return u
	}
	entries := func() []store.AuditEvent {
		t.Helper()
		var out []store.AuditEvent
		if err := st.Read(ctx, func(q store.Queries) error {
			var err error
			all, err := q.ListAuditEvents(ctx, store.AuditFromStart(false, 1000))
			for _, e := range all {
				if e.Action == "enableBootstrapAdmin" {
					out = append(out, e)
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	start := func(subject string) (bool, *published) {
		t.Helper()
		ev := &published{}
		svc, err := auth.NewService(auth.Config{Issuer: testIssuer, BootstrapAdminSubject: subject, SessionLifetime: time.Hour,
			SessionIdle: time.Hour, GroupsMaxAge: groupsMaxAge}, st, log)
		if err != nil {
			t.Fatal(err)
		}
		done, err := svc.EnableBootstrapAdmin(ctx, audit.NewRecorder(st, ev, log), ev)
		if err != nil {
			t.Fatal(err)
		}
		return done, ev
	}

	insert("us-boot", testIssuer, bootstrapSubject, true)
	insert("us-twin", "https://other-idp.example.test", bootstrapSubject, true)

	if done, ev := start(""); done || len(ev.seen) != 0 || !user("us-boot").Disabled || len(entries()) != 0 {
		t.Fatalf("without a bootstrap admin something changed: enabled %v, events %v", done, ev.seen)
	}
	if done, ev := start("nobody-signed-in-yet"); done || len(ev.seen) != 0 || len(entries()) != 0 {
		t.Fatalf("a bootstrap admin with no user changed something: enabled %v, events %v", done, ev.seen)
	}

	done, ev := start(bootstrapSubject)
	u := user("us-boot")
	if !done || u.Disabled || u.Etag == "e0" {
		t.Fatalf("the bootstrap admin's user: enabled %v, disabled %v, etag %q", done, u.Disabled, u.Etag)
	}
	if !user("us-twin").Disabled {
		t.Error("the same subject at another issuer was enabled")
	}
	got := entries()
	if len(got) != 1 || got[0].ActorKind != audit.ActorSystem || got[0].ResourceID.String != "us-boot" || got[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("the audit entries: %+v", got)
	}
	want := []string{string(server.ResourceKindAuditEvent) + " " + got[0].ID + " " + string(server.Created),
		string(server.ResourceKindUser) + " us-boot " + string(server.Updated)}
	if strings.Join(ev.seen, "|") != strings.Join(want, "|") {
		t.Errorf("the events after enabling: %v, want %v", ev.seen, want)
	}

	// Again: the user is enabled, so nothing more happens.
	if done, ev := start(bootstrapSubject); done || len(ev.seen) != 0 || len(entries()) != 1 || user("us-boot").Etag != u.Etag {
		t.Errorf("a second start changed something: enabled %v, events %v, entries %d", done, ev.seen, len(entries()))
	}
}

// published records what is published, in order.
type published struct{ seen []string }

func (p *published) Publish(kind server.ResourceKind, id string, action server.ResourceAction, _ string) {
	p.seen = append(p.seen, string(kind)+" "+id+" "+string(action))
}
