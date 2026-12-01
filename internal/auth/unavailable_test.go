package auth

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// authenticate runs the authenticator as the API handler does, for one
// scheme, on a request with a bearer token or a session cookie.
func authenticate(s *Service, scheme, token, cookie string) error {
	r := httptest.NewRequest(http.MethodGet, "/api/v1alpha1/clusters", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	r = r.WithContext(WithSlot(r.Context()))
	return s.Authenticate(r.Context(), &openapi3filter.AuthenticationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r},
		SecuritySchemeName:     scheme,
	})
}

// TestACredentialTheStoreCannotCheckIsNotRefused: a fault of each class at
// each step of the check of a good token and of a good session, the record
// of its use included, makes the check fail with ErrUnavailable (the API's
// 503), never with a refusal (401) and never with a success. With no fault,
// the same credential is accepted; a credential that is not good is still
// refused, not unavailable.
func TestACredentialTheStoreCannotCheckIsNotRefused(t *testing.T) {
	for _, class := range faultstore.Classes {
		for _, scheme := range []string{schemeBearer, schemeSession} {
			t.Run(class.String()+"/"+scheme, func(t *testing.T) {
				ctx := context.Background()
				inner, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = inner.Close() })
				fs := faultstore.Wrap(inner)
				svc, err := NewService(Config{SessionLifetime: 24 * time.Hour, SessionIdle: 24 * time.Hour, GroupsMaxAge: time.Hour}, fs,
					slog.New(slog.NewTextHandler(io.Discard, nil)))
				if err != nil {
					t.Fatal(err)
				}
				refused := 0
				svc.OnRefused = func(string) { refused++ }
				clock := time.Now().UTC().Truncate(time.Microsecond)
				svc.now = func() time.Time { return clock }
				token, hash := NewSecret(TokenPrefix)
				now := store.Micros(clock)
				if err := fs.Write(ctx, func(q store.Queries) error {
					if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: now}); err != nil {
						return err
					}
					if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: now}); err != nil {
						return err
					}
					return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: hash, Description: "faults", Role: "admin", Scope: "fleet",
						ClusterIds: "[]", ExpiresAt: store.Micros(clock.Add(24 * time.Hour)), CreatedAt: now, CreatedBy: "us-1"})
				}); err != nil {
					t.Fatal(err)
				}
				cookie, err := svc.StartSession(ctx, "us-1")
				if err != nil {
					t.Fatal(err)
				}
				good := func() error {
					if scheme == schemeBearer {
						return authenticate(svc, scheme, token, "")
					}
					return authenticate(svc, scheme, "", cookie)
				}
				touched := false
				for n := 1; ; n++ {
					if n > 50 {
						t.Fatal("the check did not end within 50 steps")
					}
					// Past the interval after which each use is recorded,
					// so that every run takes the write too.
					clock = clock.Add(2 * touchEvery)
					if err := fs.Arm(n, class); err != nil {
						t.Fatal(err)
					}
					err := good()
					step, fired := fs.Fired()
					fs.Disarm()
					if !fired {
						if err != nil {
							t.Fatalf("with no fault the credential is not accepted: %v", err)
						}
						if n < 3 || !touched {
							t.Fatalf("the check took %d steps, the record of its use among them: %v; the sweep does not reach it", n-1, touched)
						}
						break
					}
					touched = touched || step.Write
					switch {
					case err == nil:
						t.Fatalf("a fault at step %d (%s) let the credential through", n, step.Point)
					case !errors.Is(err, httpapi.ErrUnavailable):
						t.Errorf("a fault at step %d (%s, write %v): %v; want ErrUnavailable, not a refusal", n, step.Point, step.Write, err)
					}
				}
				if refused != 0 {
					t.Errorf("%d checks the store could not make were counted as refused credentials", refused)
				}
				// What is not a good credential stays refused.
				unknownToken, _ := NewSecret(TokenPrefix)
				unknownSession, _ := NewSecret(sessionPrefix)
				for name, err := range map[string]error{
					"an unknown token":   authenticate(svc, schemeBearer, unknownToken, ""),
					"a malformed token":  authenticate(svc, schemeBearer, "nope", ""),
					"an unknown session": authenticate(svc, schemeSession, "", unknownSession),
					"no credential":      authenticate(svc, schemeBearer, "", ""),
				} {
					if err == nil || errors.Is(err, httpapi.ErrUnavailable) {
						t.Errorf("%s: %v; want a refusal", name, err)
					}
				}
			})
		}
	}
}

// deleting is a store that, once armed, runs a deletion of its own before
// the next write: what another request revoking a token or ending a session
// does between the check of a credential and the record of its use.
type deleting struct {
	store.Store
	before func(q store.Queries) error
}

func (d *deleting) Write(ctx context.Context, fn func(store.Queries) error) error {
	if b := d.before; b != nil {
		d.before = nil
		if err := d.Store.Write(ctx, b); err != nil {
			return err
		}
	}
	return d.Store.Write(ctx, fn)
}

// TestACredentialGoneBeforeItsUseIsRecordedIsRefused: a token revoked, or a
// session ended, after its row was read and before its use is written, is
// refused (401), not accepted and not "could not be checked".
func TestACredentialGoneBeforeItsUseIsRecordedIsRefused(t *testing.T) {
	for _, scheme := range []string{schemeBearer, schemeSession} {
		t.Run(scheme, func(t *testing.T) {
			ctx := context.Background()
			inner, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = inner.Close() })
			d := &deleting{Store: inner}
			svc, err := NewService(Config{SessionLifetime: 24 * time.Hour, SessionIdle: 24 * time.Hour, GroupsMaxAge: time.Hour}, d,
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			refused := 0
			svc.OnRefused = func(string) { refused++ }
			clock := time.Now().UTC().Truncate(time.Microsecond)
			svc.now = func() time.Time { return clock }
			token, hash := NewSecret(TokenPrefix)
			now := store.Micros(clock)
			if err := inner.Write(ctx, func(q store.Queries) error {
				if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: now}); err != nil {
					return err
				}
				if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: now}); err != nil {
					return err
				}
				return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: hash, Description: "gone", Role: "admin", Scope: "fleet",
					ClusterIds: "[]", ExpiresAt: store.Micros(clock.Add(24 * time.Hour)), CreatedAt: now, CreatedBy: "us-1"})
			}); err != nil {
				t.Fatal(err)
			}
			cookie, err := svc.StartSession(ctx, "us-1")
			if err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(2 * touchEvery) // the use is recorded
			deleted := false
			d.before = func(q store.Queries) error {
				var err error
				if scheme == schemeBearer {
					deleted, err = q.DeleteToken(ctx, "tk-1")
				} else {
					var n int64
					n, err = q.DeleteSessionsOfUser(ctx, "us-1")
					deleted = n == 1
				}
				return err
			}
			if scheme == schemeBearer {
				err = authenticate(svc, scheme, token, "")
			} else {
				err = authenticate(svc, scheme, "", cookie)
			}
			if !deleted {
				t.Fatal("the credential was not deleted between its read and the record of its use")
			}
			if err == nil || errors.Is(err, httpapi.ErrUnavailable) || refused != 1 {
				t.Errorf("%v (refusals counted: %d); want a refusal", err, refused)
			}
		})
	}
}

// TestARequestThatEndedIsNotTheStoresFailure: when the request's own context
// has ended during the check, the credential is still not accepted, and no
// warning says the store failed.
func TestARequestThatEndedIsNotTheStoresFailure(t *testing.T) {
	ctx := context.Background()
	inner, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	var logs strings.Builder
	svc, err := NewService(Config{SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour}, inner,
		slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	if err != nil {
		t.Fatal(err)
	}
	token, _ := NewSecret(TokenPrefix)
	r := httptest.NewRequest(http.MethodGet, "/api/v1alpha1/clusters", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	gone, cancel := context.WithCancel(WithSlot(r.Context()))
	cancel()
	r = r.WithContext(gone)
	err = svc.Authenticate(gone, &openapi3filter.AuthenticationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r},
		SecuritySchemeName:     schemeBearer,
	})
	if !errors.Is(err, httpapi.ErrUnavailable) {
		t.Fatalf("%v; want ErrUnavailable: the store was not reached with the ended context", err)
	}
	if strings.Contains(logs.String(), "could not be checked") || strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the hub logged its store as failing: %s", logs.String())
	}
}
