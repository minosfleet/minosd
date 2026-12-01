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

	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// signOutStand is a sign-in over a store whose faults a test arms.
func signOutStand(t *testing.T) (*SignIn, *faultstore.Store, string) {
	t.Helper()
	ctx := context.Background()
	inner, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	fs := faultstore.Wrap(inner)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	const issuer = "https://idp.example.test"
	svc, err := NewService(Config{Issuer: issuer, SessionLifetime: 24 * time.Hour, SessionIdle: 24 * time.Hour, GroupsMaxAge: time.Hour}, fs, log)
	if err != nil {
		t.Fatal(err)
	}
	ev := events.NewLog(16)
	si, err := NewSignIn(svc, OIDCConfig{Issuer: issuer, ClientID: "minosd-test", PublicURL: "https://minosd.example.test"}, audit.NewRecorder(fs, ev, log), ev)
	if err != nil {
		t.Fatal(err)
	}
	now := store.Micros(time.Now())
	if err := fs.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: issuer, Subject: "alice", Etag: "e", CreatedAt: now}); err != nil {
			return err
		}
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: now})
	}); err != nil {
		t.Fatal(err)
	}
	cookie, err := svc.StartSession(ctx, "us-1")
	if err != nil {
		t.Fatal(err)
	}
	return si, fs, cookie
}

func postLogout(si *SignIn, cookie string) *httptest.ResponseRecorder {
	return postLogoutAccepting(si, cookie, "")
}

// browserAccept is what a browser sends with a navigation, a form's too.
const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

func postLogoutAccepting(si *SignIn, cookie, accept string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, LogoutPath, nil)
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	w := httptest.NewRecorder()
	si.logout(w, r)
	return w
}

// clearsCookie tells whether an answer removes the session cookie.
func clearsCookie(w *httptest.ResponseRecorder) bool {
	for _, c := range w.Result().Cookies() {
		if c.Name == SessionCookie && c.MaxAge < 0 {
			return true
		}
	}
	return false
}

// TestSignOutThatTheStoreFailsKeepsTheCookie: a fault of each class at each
// step of the sign-out's delete leaves the session working and the cookie in
// the browser, and the answer is 503, never a redirect that says the person
// is signed out. A fault after the delete committed (in the audit entry)
// leaves the session ended and the cookie removed, and is answered 500.
// Without a fault the session ends, and only then is the cookie removed.
func TestSignOutThatTheStoreFailsKeepsTheCookie(t *testing.T) {
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			si, fs, _ := signOutStand(t)
			kept, ended := 0, 0
			for n := 1; ; n++ {
				if n > 20 {
					t.Fatal("the sign-out did not end within 20 steps")
				}
				cookie, err := si.svc.StartSession(context.Background(), "us-1")
				if err != nil {
					t.Fatal(err)
				}
				committed := false
				fs.OnCommit(func() { committed = true })
				if err := fs.Arm(n, class); err != nil {
					t.Fatal(err)
				}
				w := postLogout(si, cookie)
				step, fired := fs.Fired()
				fs.Disarm()
				fs.OnCommit(nil)
				after := authenticate(si.svc, schemeSession, "", cookie)
				switch {
				case !fired:
					if w.Code != http.StatusSeeOther || !clearsCookie(w) || after == nil || errors.Is(after, errUnavailable) {
						t.Fatalf("with no fault: %d, cookie removed %v, the session after it: %v", w.Code, clearsCookie(w), after)
					}
					if kept < 3 || ended < 1 {
						t.Fatalf("the sweep reached %d steps before the delete committed and %d after it", kept, ended)
					}
					return
				case !committed:
					kept++
					if w.Code != http.StatusServiceUnavailable || clearsCookie(w) || w.Header().Get("Location") != "" {
						t.Errorf("a fault at step %d (%s): %d, cookie removed %v, to %q; want 503 with the cookie kept",
							n, step.Point, w.Code, clearsCookie(w), w.Header().Get("Location"))
					}
					if after != nil {
						t.Errorf("after a fault at step %d (%s) the session no longer works: %v", n, step.Point, after)
					}
				default:
					ended++
					if w.Code != http.StatusInternalServerError || !clearsCookie(w) || after == nil || errors.Is(after, errUnavailable) {
						t.Errorf("a fault at step %d (%s), after the delete: %d, cookie removed %v, the session: %v; want 500, removed, refused",
							n, step.Point, w.Code, clearsCookie(w), after)
					}
				}
			}
		})
	}
}

// TestABrowserWhoseSignOutFailsGoesToTheConsole: the same faults as above,
// sent once by a browser's form and once by a program. The browser is sent
// with 303 to the console's signed-out page with the fixed word of the
// failure and nothing else in the address; the cookie is kept or removed
// exactly as for a program. A program still gets the status as problem
// details, with no redirect.
func TestABrowserWhoseSignOutFailsGoesToTheConsole(t *testing.T) {
	notEnded := SignedOutPath + "?sign-out=not-ended"
	notRecorded := SignedOutPath + "?sign-out=not-recorded"
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			si, fs, _ := signOutStand(t)
			seen := map[string]bool{}
			for n := 1; ; n++ {
				clean := false
				if n > 20 {
					t.Fatal("the sign-out did not end within 20 steps")
				}
				for _, accept := range []string{browserAccept, "application/json"} {
					cookie, err := si.svc.StartSession(context.Background(), "us-1")
					if err != nil {
						t.Fatal(err)
					}
					committed := false
					fs.OnCommit(func() { committed = true })
					if err := fs.Arm(n, class); err != nil {
						t.Fatal(err)
					}
					w := postLogoutAccepting(si, cookie, accept)
					_, fired := fs.Fired()
					fs.Disarm()
					fs.OnCommit(nil)
					if !fired {
						if accept == browserAccept && (!seen[notEnded] || !seen[notRecorded]) {
							t.Fatalf("the sweep did not reach both failures: %v", seen)
						}
						clean = true
						continue
					}
					status, to, kept := http.StatusServiceUnavailable, notEnded, true
					if committed {
						status, to, kept = http.StatusInternalServerError, notRecorded, false
					}
					if clearsCookie(w) == kept {
						t.Errorf("a fault at step %d, Accept %q: cookie removed %v, want %v", n, accept, clearsCookie(w), !kept)
					}
					if accept != browserAccept {
						if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" || w.Header().Get("Location") != "" {
							t.Errorf("a fault at step %d, a program: %d %q to %q; want %d, problem details, no redirect",
								n, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Location"), status)
						}
						continue
					}
					seen[to] = true
					if w.Code != http.StatusSeeOther || w.Header().Get("Location") != to {
						t.Errorf("a fault at step %d, a browser: %d to %q; want 303 to %q", n, w.Code, w.Header().Get("Location"), to)
					}
					if !strings.Contains(w.Header().Get("Vary"), "Accept") || w.Header().Get("Cache-Control") != "no-store" {
						t.Errorf("a fault at step %d, a browser: Vary %q, Cache-Control %q", n, w.Header().Get("Vary"), w.Header().Get("Cache-Control"))
					}
					if body := w.Body.String(); strings.Contains(body, "session") || strings.Contains(body, "recorded") {
						t.Errorf("a fault at step %d, a browser: the answer carries the problem's words", n)
					}
				}
				if clean {
					return
				}
			}
		})
	}
}
