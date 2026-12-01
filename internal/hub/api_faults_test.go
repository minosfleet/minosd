package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/obs"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// syncBuffer is a log the API writes and the test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *syncBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// faultyAPI is the hub's whole public handler on a faulty store, with a
// token of a fleet admin.
type faultyAPI struct {
	t      *testing.T
	h      http.Handler
	fs     *faultstore.Store
	path   string
	token  string
	logs   *syncBuffer
	secret []string // every secret the API was seen to hand out
	// close closes the hub's store; the sweep closes each hub it is done
	// with.
	close func()
	// cluster and joinToken are what prepare made, for state.
	cluster, joinToken string
}

func newFaultyAPI(t *testing.T) *faultyAPI {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	// A copy of a database migrated once: migrating each of the sweep's
	// many hubs anew costs a synced commit per migration.
	if err := os.WriteFile(path, migrated(t), 0o600); err != nil {
		t.Fatal(err)
	}
	inner, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	token, hash := auth.NewSecret(auth.TokenPrefix)
	now := store.Micros(time.Now())
	if err := inner.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: now}); err != nil {
			return err
		}
		if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: now}); err != nil {
			return err
		}
		return q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: hash, Description: "faults", Role: "admin", Scope: "fleet",
			ClusterIds: "[]", ExpiresAt: store.Micros(time.Now().Add(time.Hour)), CreatedAt: now, CreatedBy: "us-1"})
	}); err != nil {
		t.Fatal(err)
	}
	tracing, err := obs.NewTracing(ctx, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	fs := faultstore.Wrap(inner)
	logs := &syncBuffer{}
	api, err := NewAPI(APIOptions{
		Store: fs, Log: slog.New(slog.NewJSONHandler(logs, nil)), Metrics: obs.NewMetrics("test"), Tracing: tracing,
		Auth: auth.Config{Issuer: "https://idp.example.test", SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour},
		OIDC: auth.OIDCConfig{Issuer: "https://idp.example.test", ClientID: "minosd", PublicURL: "https://hub.example.test",
			HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("no identity provider in this test")
			})}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := &faultyAPI{t: t, h: api.Handler, fs: fs, path: path, token: token, logs: logs, secret: []string{token}}
	a.close = sync.OnceFunc(func() { _ = inner.Close() })
	t.Cleanup(a.close)
	// The first use of the token records it; later uses within the hour
	// write nothing, so a dump before a request is the dump after it
	// unless the request wrote.
	if code, body := a.do(http.MethodGet, "/api/v1alpha1/clusters", nil, ""); code != http.StatusOK {
		t.Fatalf("the API does not answer: %d %s", code, body)
	}
	return a
}

func (a *faultyAPI) do(method, path string, body any, ifMatch string) (int, string) {
	a.t.Helper()
	var r *http.Request
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		r = httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+a.token)
	if ifMatch != "" {
		r.Header.Set("If-Match", ifMatch)
	}
	w := httptest.NewRecorder()
	a.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

// dump is the store's rows, without the audit log: a request that fails
// is audited as one, which is not something half-written.
func (a *faultyAPI) dump() string {
	a.t.Helper()
	d, err := faultstore.Dump(context.Background(), a.path, "audit_events")
	if err != nil {
		a.t.Fatal(err)
	}
	return d
}

func sameDump(t *testing.T, what, before, now string) {
	t.Helper()
	if now != before {
		t.Errorf("%s left something in the store:\n before %s\n now    %s", what, before, now)
	}
}

// mayHaveTakenEffect is how the API answers a call it handled and could
// not record in the audit log: the change may have been made, and the
// caller reads the object to find out.
const mayHaveTakenEffect = "it may have taken effect"

// apiCall is a request of the sweep: prepare makes what it needs on a new
// hub with no fault and returns it; done checks the answer with no fault;
// state reads, through the API, the one thing the call changes.
type apiCall struct {
	name    string
	prepare func(a *faultyAPI) (method, path string, body any, ifMatch string)
	done    func(t *testing.T, code int, body string)
	state   func(a *faultyAPI) string
}

func (a *faultyAPI) created(method, path string, body any) map[string]any {
	a.t.Helper()
	code, resp := a.do(method, path, body, "")
	var out map[string]any
	if code != http.StatusCreated || json.Unmarshal([]byte(resp), &out) != nil {
		a.t.Fatalf("%s %s: %d %s", method, path, code, resp)
	}
	if s, ok := out["secret"].(string); ok {
		a.secret = append(a.secret, s)
	}
	return out
}

// noSecret holds that none of the texts has a secret the API handed out
// or the form of one.
func (a *faultyAPI) noSecret(what string, texts ...string) {
	a.t.Helper()
	for _, text := range texts {
		for _, s := range a.secret {
			if strings.Contains(text, s) {
				a.t.Errorf("%s: a secret is where it must not be (%.14s...)", what, s)
			}
		}
		if strings.Contains(text, auth.JoinTokenPrefix) || strings.Contains(text, auth.TokenPrefix) {
			a.t.Errorf("%s: something with the form of a secret is where it must not be", what)
		}
	}
}

var (
	migratedOnce sync.Once
	migratedDB   []byte
	migratedErr  error
)

// migrated returns the bytes of an empty database with the whole schema.
func migrated(t *testing.T) []byte {
	t.Helper()
	migratedOnce.Do(func() {
		dir, err := os.MkdirTemp("", "minosd-faults-")
		if err != nil {
			migratedErr = err
			return
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "minosd.db")
		s, err := sqlite.Open(context.Background(), path)
		if err != nil {
			migratedErr = err
			return
		}
		if err := s.Close(); err != nil {
			migratedErr = err
			return
		}
		migratedDB, migratedErr = os.ReadFile(path)
	})
	if migratedErr != nil {
		t.Fatal(migratedErr)
	}
	return migratedDB
}

var auditStatus = regexp.MustCompile(` status=(\d+)`)

// auditRows returns the rows of the audit log in a dump of every table.
func auditRows(dump string) []string {
	var rows []string
	in := false
	for _, l := range strings.Split(dump, "\n") {
		if !strings.HasPrefix(l, "  ") {
			in = strings.HasPrefix(l, "audit_events:")
		} else if in {
			rows = append(rows, l)
		}
	}
	return rows
}

// TestTheAPIUnderEveryStoreFault runs each write of the API with a fault of
// each class at step n = 1, 2, ... of the store, on a new hub each time,
// until it runs with none. Where each step is comes from a run with no
// fault on a hub of its own: the same call takes the same steps.
//
// A failed run is answered with a server error: 503 when the fault is in the
// read that checks the credential, which is then neither refused (401: the
// client would take a good credential for a bad one) nor accepted, and 500
// elsewhere. It says nothing of the server
// and hands out no secret. The store is as it was, apart from at most one
// audit row that records the answer given; except when the fault is in the
// audit entry written after the call was handled: the answer then says the
// call may have taken effect, and the object is either as before or wholly
// changed. Then the same request is sent again on the same hub, and it must
// succeed, unless the call had taken effect.
func TestTheAPIUnderEveryStoreFault(t *testing.T) {
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	cluster := func(a *faultyAPI) string {
		a.cluster = a.created(http.MethodPost, "/api/v1alpha1/clusters", map[string]any{"name": "one"})["id"].(string)
		return a.cluster
	}
	status := func(a *faultyAPI, path string) string {
		code, _ := a.do(http.MethodGet, path, nil, "")
		return strconv.Itoa(code)
	}
	calls := []apiCall{
		{"create a cluster", func(*faultyAPI) (string, string, any, string) {
			return http.MethodPost, "/api/v1alpha1/clusters", map[string]any{"name": "one"}, ""
		}, func(t *testing.T, code int, body string) {
			if code != http.StatusCreated || !strings.Contains(body, `"name":"one"`) {
				t.Errorf("%d %s", code, body)
			}
		}, func(a *faultyAPI) string {
			_, body := a.do(http.MethodGet, "/api/v1alpha1/clusters", nil, "")
			return strconv.Itoa(strings.Count(body, `"name":"one"`))
		}},
		{"replace a cluster", func(a *faultyAPI) (string, string, any, string) {
			id := cluster(a)
			_, body := a.do(http.MethodGet, "/api/v1alpha1/clusters/"+id, nil, "")
			var c map[string]any
			if err := json.Unmarshal([]byte(body), &c); err != nil {
				a.t.Fatal(err)
			}
			return http.MethodPut, "/api/v1alpha1/clusters/" + id, map[string]any{"name": "two"}, `"` + c["etag"].(string) + `"`
		}, func(t *testing.T, code int, body string) {
			if code != http.StatusOK || !strings.Contains(body, `"name":"two"`) {
				t.Errorf("%d %s", code, body)
			}
		}, func(a *faultyAPI) string {
			_, body := a.do(http.MethodGet, "/api/v1alpha1/clusters/"+a.cluster, nil, "")
			return fmt.Sprint(strings.Contains(body, `"name":"two"`))
		}},
		{"delete a cluster", func(a *faultyAPI) (string, string, any, string) {
			return http.MethodDelete, "/api/v1alpha1/clusters/" + cluster(a), nil, ""
		}, func(t *testing.T, code int, body string) {
			if code >= 300 {
				t.Errorf("%d %s", code, body)
			}
		}, func(a *faultyAPI) string { return status(a, "/api/v1alpha1/clusters/"+a.cluster) }},
		{"issue a join token", func(a *faultyAPI) (string, string, any, string) {
			return http.MethodPost, "/api/v1alpha1/clusters/" + cluster(a) + "/join-tokens", map[string]any{"expiresAt": expires}, ""
		}, func(t *testing.T, code int, body string) {
			if code != http.StatusCreated || !strings.Contains(body, auth.JoinTokenPrefix) {
				t.Errorf("%d: no join token", code)
			}
		}, func(a *faultyAPI) string {
			_, body := a.do(http.MethodGet, "/api/v1alpha1/clusters/"+a.cluster+"/join-tokens", nil, "")
			return strconv.Itoa(strings.Count(body, `"expiresAt"`))
		}},
		{"delete a join token", func(a *faultyAPI) (string, string, any, string) {
			id := cluster(a)
			a.joinToken = a.created(http.MethodPost, "/api/v1alpha1/clusters/"+id+"/join-tokens", map[string]any{"expiresAt": expires})["id"].(string)
			return http.MethodDelete, "/api/v1alpha1/clusters/" + id + "/join-tokens/" + a.joinToken, nil, ""
		}, func(t *testing.T, code int, body string) {
			if code >= 300 {
				t.Errorf("%d %s", code, body)
			}
		}, func(a *faultyAPI) string {
			code, body := a.do(http.MethodGet, "/api/v1alpha1/clusters/"+a.cluster+"/join-tokens/"+a.joinToken, nil, "")
			var tk map[string]any
			_ = json.Unmarshal([]byte(body), &tk)
			return fmt.Sprint(code, tk["state"])
		}},
	}
	for _, class := range faultstore.Classes {
		for _, call := range calls {
			t.Run(class.String()+"/"+call.name, func(t *testing.T) {
				t.Parallel()
				// The map of the call's steps, and the two states of what it
				// changes, from a hub with no fault.
				ref := newFaultyAPI(t)
				method, path, body, ifMatch := call.prepare(ref)
				none := call.state(ref)
				ref.fs.Disarm()
				code, resp := ref.do(method, path, body, ifMatch)
				steps := ref.fs.Log()
				call.done(t, code, resp)
				effect := call.state(ref)
				ref.close()
				if none == effect || len(steps) < 4 || steps[0].Point != faultstore.Begin {
					t.Fatalf("the reference run: state %q to %q, %d steps, first %v", none, effect, len(steps), steps[0])
				}
				credential, auditTx := steps[0].Tx, -1
				for _, s := range steps {
					if s.Query == "InsertAuditEvent" {
						auditTx = s.Tx
					}
				}
				if auditTx < 0 {
					t.Fatal("the reference run wrote no audit entry")
				}
				unavailable, unrecorded := 0, 0
				for n := 1; ; n++ {
					if n > len(steps)+1 {
						t.Fatalf("the sweep did not end after the %d steps of the reference run", len(steps))
					}
					a := newFaultyAPI(t)
					method, path, body, ifMatch := call.prepare(a)
					before := a.dump()
					whole, err := faultstore.Dump(context.Background(), a.path)
					if err != nil {
						t.Fatal(err)
					}
					if err := a.fs.Arm(n, class); err != nil {
						t.Fatal(err)
					}
					code, resp := a.do(method, path, body, ifMatch)
					step, fired := a.fs.Fired()
					a.fs.Disarm()
					a.noSecret(fmt.Sprintf("the log, step %d", n), a.logs.String())
					if !fired {
						call.done(t, code, resp)
						if n != len(steps)+1 {
							t.Errorf("the call ran in %d steps, the reference in %d", n-1, len(steps))
						}
						if unavailable == 0 {
							t.Error("no fault fell in the read that checks the credential: the sweep does not reach it")
						}
						a.close()
						t.Logf("%d steps; %d faults answered 503, %d after the call was handled", n-1, unavailable, unrecorded)
						return
					}
					ref := steps[n-1]
					what := fmt.Sprintf("the fault at step %d (%s %s, transaction %d)", step.N, step.Point, ref.Query, ref.Tx)
					a.noSecret(what+": the answer", resp)
					if strings.Contains(resp, "sqlite") {
						t.Errorf("%s: the answer tells of the server: %s", what, resp)
					}
					wholeNow, err := faultstore.Dump(context.Background(), a.path)
					if err != nil {
						t.Fatal(err)
					}
					var added []string
					for _, r := range auditRows(wholeNow) {
						if !slices.Contains(auditRows(whole), r) {
							added = append(added, r)
						}
					}
					if len(added) > 1 {
						t.Errorf("%s: %d audit rows were added, want at most one", what, len(added))
					}
					for _, r := range added {
						if m := auditStatus.FindStringSubmatch(r); m == nil || m[1] != strconv.Itoa(code) {
							t.Errorf("%s: answered %d, audited as %s", what, code, r)
						}
					}
					tookEffect := false
					switch {
					case code == http.StatusInternalServerError && strings.Contains(resp, mayHaveTakenEffect):
						if ref.Tx != auditTx {
							t.Fatalf("%s: answered that the call may have taken effect, outside the audit entry", what)
						}
						unrecorded++
						switch st := call.state(a); st {
						case effect:
							tookEffect = true
						case none:
							sameDump(t, what, before, a.dump())
						default:
							t.Errorf("%s: the state is %q, neither before (%q) nor after (%q)", what, st, none, effect)
						}
					case ref.Tx == credential && !ref.Write:
						if code != http.StatusServiceUnavailable || !strings.Contains(resp, `"status":503`) {
							t.Errorf("%s: %d %s; want 503 while the credential is checked: the credential is good, the store failed", what, code, resp)
						}
						unavailable++
						sameDump(t, what, before, a.dump())
					case code == http.StatusServiceUnavailable:
						t.Errorf("%s: answered 503 outside the read that checks the credential", what)
					case code >= 500:
						sameDump(t, what, before, a.dump())
					default:
						t.Fatalf("%s: %d %s; want a server error", what, code, resp)
					}
					if !tookEffect {
						code, resp := a.do(method, path, body, ifMatch)
						call.done(t, code, resp)
						if st := call.state(a); st != effect {
							t.Errorf("%s, sent again with no fault: the state is %q, want %q", what, st, effect)
						}
					}
					a.close()
					if t.Failed() {
						t.FailNow()
					}
				}
			})
		}
	}
}
