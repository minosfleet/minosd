package link

import (
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// lockedBuffer is a log the server writes and the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// stand is a link listener on a loopback port, with its CA, its store and
// what it logged and counted.
type stand struct {
	t  *testing.T
	ca *pki.CA
	// keys holds forms of the private keys of the stand (its CA's, and
	// each agent's that a test watches) that must never be in a log or an
	// error.
	keys   []string
	store  *sqlite.Store
	path   string // the database file of store
	server *Server
	addr   string
	logs   *lockedBuffer

	mu       sync.Mutex
	refused  map[Refusal]int
	clock    time.Time
	enrolled []string // "cluster joinTokenID" of every enrolment the server reported
	// gateWaits and gateHelds are the times of the publication gate the
	// server told, in the order it told them.
	gateWaits, gateHelds []time.Duration
	// gateBusy is how many held the publication gate when each of them
	// was told, in the order told (waits and held times together).
	gateBusy []int
	// copied is "cluster binding" of every revocation by a renewal the
	// server recorded (Options.AgentRevoked), and announced those of them
	// whose transaction was committed; copiedErr is what the record
	// returns.
	copied, announced []string
	copiedErr         error
	// oldKeys is "cluster binding notBefore" of every call under a
	// replaced key the server recorded (Options.OldKeyUsed); oldKeyErr is
	// what the record returns.
	oldKeys   []string
	oldKeyErr error
}

// gateTimes returns the times of the publication gate told so far.
func (s *stand) gateTimes() (waits, helds []time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.gateWaits...), append([]time.Duration(nil), s.gateHelds...)
}

// gateBusyTimes returns how many held the gate at each time told.
func (s *stand) gateBusyTimes() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.gateBusy...)
}

func (s *stand) count(r Refusal) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refused[r]
}

// waitCount waits for a refusal the server counts after the client has its
// answer: a failed handshake is reported by the server's own goroutine.
func (s *stand) waitCount(r Refusal, want int) {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.count(r) != want {
		if time.Now().After(deadline) {
			s.t.Fatalf("%d refusals %q were counted, want %d; log:\n%s", s.count(r), r, want, s.logs)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newStand(t *testing.T) *stand {
	t.Helper()
	return newStandOn(t, nil, nil)
}

// newStandOn is newStand with the listener passed through wrap and the
// server's store through wrapStore, each when it is set: a test puts a
// faulty network or a faulty store under the server this way. The stand's
// own reads and writes go to the store itself.
func newStandOn(t *testing.T, wrap func(net.Listener) net.Listener, wrapStore func(store.Store) store.Store) *stand {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	// The CA is made on files, so that the test holds the bytes of its key
	// and can look for them where they must not be.
	caDir := t.TempDir()
	ca, err := pki.CreateCA(filepath.Join(caDir, "ca.crt"), filepath.Join(caDir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := os.ReadFile(filepath.Join(caDir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s := &stand{t: t, ca: ca, store: st, path: path, logs: &lockedBuffer{}, refused: map[Refusal]int{}, clock: time.Now()}
	s.keys = pemKeyForms(t, caKey)
	s.server = s.newServer()
	if wrapStore != nil {
		s.server.store = wrapStore(st)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.addr = ln.Addr().String()
	if wrap != nil {
		ln = wrap(ln)
	}
	ended := make(chan error, 1)
	server := s.server // the stand may start another server on its file later
	go func() { ended <- server.Serve(ctx, ln, 2*time.Second) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve: %v", err)
		}
		_ = s.store.Close()
	})
	return s
}

// newServer is a link server on the stand's store, which counts its
// refusals and reads the stand's clock.
func (s *stand) newServer() *Server {
	s.t.Helper()
	server, err := New(Options{
		CA: s.ca, Store: s.store, DNSNames: []string{"hub.example.test"}, IPs: []net.IP{net.ParseIP("127.0.0.1")},
		Log: slog.New(slog.NewJSONHandler(s.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OnRefused: func(r Refusal) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.refused[r]++
		},
		Now: func() time.Time {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.clock
		},
		OnEnrolled: func(clusterID, joinTokenID string, revoked []string) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.enrolled = append(s.enrolled, strings.TrimSpace(clusterID+" "+joinTokenID+" "+strings.Join(revoked, " ")))
		},
		AgentRevoked: func(ctx context.Context, q store.Queries, clusterID, binding string, now time.Time) (func(), error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.copiedErr != nil {
				return nil, s.copiedErr
			}
			// What the owner reads, in the same transaction: an entry of
			// the audit log.
			if err := q.InsertAuditEvent(ctx, store.AuditEvent{ID: "copied-" + binding, Time: store.Micros(now), ActorKind: "system",
				Action: "revokeCopiedAgent", ResourceType: sql.NullString{String: "clusters", Valid: true}, ResourceID: sql.NullString{String: clusterID, Valid: true},
				Outcome: "success", Status: 200, Reason: sql.NullString{String: "binding " + binding, Valid: true}}); err != nil {
				return nil, err
			}
			s.copied = append(s.copied, clusterID+" "+binding)
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.announced = append(s.announced, clusterID+" "+binding)
			}, nil
		},
		OldKeyUsed: func(ctx context.Context, q store.Queries, clusterID, binding string, notBefore, now time.Time) (func(), error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.oldKeyErr != nil {
				return nil, s.oldKeyErr
			}
			s.oldKeys = append(s.oldKeys, clusterID+" "+binding+" "+notBefore.UTC().Format(time.RFC3339))
			return nil, nil
		},
		OnGateWaited: func(d time.Duration) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.gateWaits = append(s.gateWaits, d)
			s.gateBusy = append(s.gateBusy, len(s.server.deriving))
		},
		OnGateHeld: func(d time.Duration) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.gateHelds = append(s.gateHelds, d)
			s.gateBusy = append(s.gateBusy, len(s.server.deriving))
		},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return server
}

// agent is a client certificate with its key.
type agent struct {
	id   pki.AgentIdentity
	cert tls.Certificate
}

// issue returns a certificate of ca for the identity, as a join would.
func issue(t *testing.T, ca *pki.CA, id pki.AgentIdentity) agent {
	t.Helper()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, id.ClusterID)
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	return agent{id: id, cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
}

// attach records a cluster with a new binding, pending, and returns a
// certificate of it.
func (s *stand) attach(clusterID string) agent {
	s.t.Helper()
	id := pki.AgentIdentity{ClusterID: clusterID, Binding: pki.NewBinding()}
	ctx := context.Background()
	if err := s.store.Write(ctx, func(q store.Queries) error {
		if _, err := q.GetCluster(ctx, clusterID); err != nil {
			if err := q.InsertCluster(ctx, store.Cluster{ID: clusterID, Name: "name-of-" + clusterID, Etag: "e", AttachmentState: "pending"}); err != nil {
				return err
			}
		}
		if _, err := q.RevokeLinkBindings(ctx, clusterID, 1); err != nil {
			return err
		}
		return q.InsertLinkBinding(ctx, string(id.Binding), clusterID, 1)
	}); err != nil {
		s.t.Fatal(err)
	}
	return issue(s.t, s.ca, id)
}

func (s *stand) write(fn func(ctx context.Context, q store.Queries) error) {
	s.t.Helper()
	ctx := context.Background()
	if err := s.store.Write(ctx, func(q store.Queries) error { return fn(ctx, q) }); err != nil {
		s.t.Fatal(err)
	}
}

func (s *stand) join(a agent) {
	s.t.Helper()
	s.write(func(ctx context.Context, q store.Queries) error {
		if ok, err := q.ActivateLinkBinding(ctx, string(a.id.Binding)); err != nil || !ok {
			s.t.Fatalf("activate: %v, %v", ok, err)
		}
		return nil
	})
}

// revokeBinding revokes the binding of the cluster in the record, as a new
// enrolment does to the binding before it. It is not what a detach on the
// hub's side does: that deletes the cluster's record.
func (s *stand) revokeBinding(clusterID string) {
	s.t.Helper()
	s.write(func(ctx context.Context, q store.Queries) error {
		if ok, err := q.RevokeLinkBindings(ctx, clusterID, 2); err != nil || !ok {
			s.t.Fatalf("revoke: %v, %v", ok, err)
		}
		return nil
	})
}

// client returns an HTTP client that trusts only the stand's CA and shows
// the given certificates. It keeps its connections.
func (s *stand) client(certs ...tls.Certificate) *http.Client {
	tr := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: s.ca.Pool(), ServerName: "hub.example.test", Certificates: certs},
		ForceAttemptHTTP2: true,
	}
	s.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

type answer struct {
	status int
	body   map[string]string
	reused bool
}

func call(t *testing.T, c *http.Client, method, url string) (answer, error) {
	t.Helper()
	var a answer
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { a.reused = info.Reused }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	a.status = resp.StatusCode
	if err := json.Unmarshal(raw, &a.body); err != nil {
		t.Fatalf("the answer is not a JSON object: %d %q", resp.StatusCode, raw)
	}
	return a, nil
}

func (s *stand) whoami(c *http.Client) (answer, error) {
	s.t.Helper()
	return call(s.t, c, http.MethodGet, "https://"+s.addr+WhoAmIPath)
}

// wantRefused holds an answer against a refusal with a reason.
func (s *stand) wantRefused(what string, a answer, err error, status int, reason Refusal) {
	s.t.Helper()
	if err != nil || a.status != status || a.body["refused"] != string(reason) || len(a.body) != 1 {
		s.t.Errorf("%s: %d %v, %v; want %d refused %q and nothing else", what, a.status, a.body, err, status, reason)
	}
}

// An agent whose binding is the active one of its cluster is served, and
// told the identity the hub verified.
func TestAnAgentOfTheActiveBindingIsServed(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	c := s.client(a.cert)
	got, err := s.whoami(c)
	if err != nil || got.status != http.StatusOK || got.body["clusterId"] != "cl-1" || got.body["binding"] != string(a.id.Binding) || len(got.body) != 2 {
		t.Fatalf("whoami: %d %v, %v", got.status, got.body, err)
	}
	if got, err := call(t, c, http.MethodPost, "https://"+s.addr+WhoAmIPath); err != nil || got.status != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d %v, %v", got.status, got.body, err)
	}
	if got, err := call(t, c, http.MethodGet, "https://"+s.addr+"/link/v1alpha1/report"); err != nil || got.status != http.StatusNotFound {
		t.Errorf("a call that does not exist: %d %v, %v", got.status, got.body, err)
	}
	for _, r := range Refusals {
		if n := s.count(r); n != 0 {
			t.Errorf("%d refusals %q were counted for an agent that was served", n, r)
		}
	}
}

// The handshake lets in nothing but an agent certificate of the hub's CA,
// and every failure is counted.
func TestTheHandshakeRefusesWhatIsNotAnAgentCertificate(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	other, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	// The hub's own kind of certificate, from the hub's own CA.
	chain, key, err := s.ca.IssueServer([]string{"agent.example.test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for name, certs := range map[string][]tls.Certificate{
		// A client that shows no certificate completes the handshake: it
		// is on its way to the enrolment, and reaches nothing else
		// (TestAConnectionWithoutACertificateReachesOnlyTheEnrolment).
		"an agent certificate of another CA":   {issue(t, other, a.id).cert},
		"a server certificate of the hub's CA": {{Certificate: chain, PrivateKey: key}},
	} {
		got, err := s.whoami(s.client(certs...))
		if err == nil {
			t.Errorf("%s: the handshake completed and the request was answered: %d %v", name, got.status, got.body)
			continue
		}
		n++
		s.waitCount(RefusedHandshake, n)
	}
	// Below TLS 1.3, also with a good certificate.
	old := s.client(a.cert)
	old.Transport.(*http.Transport).TLSClientConfig.MaxVersion = tls.VersionTLS12
	if got, err := s.whoami(old); err == nil {
		t.Errorf("TLS 1.2: answered %d %v", got.status, got.body)
	}
	s.waitCount(RefusedHandshake, n+1)
	// Not TLS at all.
	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("GET " + WhoAmIPath + " HTTP/1.1\r\nHost: hub\r\n\r\n"))
	_, _ = io.ReadAll(conn)
	_ = conn.Close()
	s.waitCount(RefusedHandshake, n+2)
	for _, r := range []Refusal{RefusedCertificate, RefusedUnknown, RefusedRevoked, RefusedUnavailable} {
		if c := s.count(r); c != 0 {
			t.Errorf("a refused handshake reached the requests: %d refusals %q", c, r)
		}
	}
	// The good certificate still works: the refusals were about the others.
	if got, err := s.whoami(s.client(a.cert)); err != nil || got.status != http.StatusOK {
		t.Errorf("the agent after the refusals: %d, %v", got.status, err)
	}
}

// A valid certificate is not enough: the record decides, and says why.
func TestOnlyTheActiveBindingIsServed(t *testing.T) {
	s := newStand(t)

	// The hub has no record of the cluster: its database was lost.
	lost := issue(t, s.ca, pki.AgentIdentity{ClusterID: "cl-lost", Binding: pki.NewBinding()})
	got, err := s.whoami(s.client(lost.cert))
	s.wantRefused("a certificate of a cluster without a record", got, err, http.StatusForbidden, RefusedUnknown)

	// Attached and not joined: no certificate of a pending binding exists,
	// so one that names it is not served.
	pending := s.attach("cl-1")
	got, err = s.whoami(s.client(pending.cert))
	s.wantRefused("a certificate of a pending binding", got, err, http.StatusForbidden, RefusedUnknown)

	// Joined: served. Detached: refused for good, on the connection that
	// was open before the detach.
	s.join(pending)
	first := pending
	c := s.client(first.cert)
	if got, err := s.whoami(c); err != nil || got.status != http.StatusOK {
		t.Fatalf("after the join: %d %v, %v", got.status, got.body, err)
	}
	s.revokeBinding("cl-1")
	got, err = s.whoami(c)
	s.wantRefused("after detach", got, err, http.StatusForbidden, RefusedRevoked)
	if !got.reused {
		t.Error("the request after detach did not go over the connection that was open before it: the test did not see what it is about")
	}
	if got, err := call(t, c, http.MethodGet, "https://"+s.addr+"/anything"); err != nil || got.status != http.StatusForbidden || got.body["refused"] != string(RefusedRevoked) {
		t.Errorf("another path after detach: %d %v, %v", got.status, got.body, err)
	}

	// "OPTIONS *", which net/http answers itself unless told not to, gets
	// the refusal like any request, and is counted.
	plain := s.client(first.cert)
	plain.Transport.(*http.Transport).ForceAttemptHTTP2 = false
	plain.Transport.(*http.Transport).TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	star, err := http.NewRequest(http.MethodOptions, "https://"+s.addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	star.URL.Path = "*"
	before := s.count(RefusedRevoked)
	resp, err := plain.Do(star)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(raw), `"refused":"revoked"`) || s.count(RefusedRevoked) != before+1 {
		t.Errorf("OPTIONS * after detach: %d %q, %d refusals counted", resp.StatusCode, raw, s.count(RefusedRevoked)-before)
	}

	// Attached again: a new binding. The certificate from before the
	// detach stays refused, before and after the new join.
	second := s.attach("cl-1")
	got, err = s.whoami(s.client(first.cert))
	s.wantRefused("the old certificate after a new attach", got, err, http.StatusForbidden, RefusedRevoked)
	s.join(second)
	got, err = s.whoami(s.client(first.cert))
	s.wantRefused("the old certificate after the new join", got, err, http.StatusForbidden, RefusedRevoked)
	if got, err := s.whoami(s.client(second.cert)); err != nil || got.status != http.StatusOK || got.body["binding"] != string(second.id.Binding) {
		t.Errorf("the new certificate: %d %v, %v", got.status, got.body, err)
	}

	// The active binding of one cluster in a certificate for another: the
	// binding is active, and not that cluster's.
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-2", Name: "two", Etag: "e", AttachmentState: "pending"})
	})
	crossed := issue(t, s.ca, pki.AgentIdentity{ClusterID: "cl-2", Binding: second.id.Binding})
	got, err = s.whoami(s.client(crossed.cert))
	s.wantRefused("another cluster's active binding", got, err, http.StatusForbidden, RefusedUnknown)
	// And a revoked binding of one cluster in a certificate for another is
	// not "revoked" there: the hub ended no such binding of that cluster.
	crossed = issue(t, s.ca, pki.AgentIdentity{ClusterID: "cl-2", Binding: first.id.Binding})
	got, err = s.whoami(s.client(crossed.cert))
	s.wantRefused("another cluster's revoked binding", got, err, http.StatusForbidden, RefusedUnknown)

	if u, r := s.count(RefusedUnknown), s.count(RefusedRevoked); u != 4 || r != 5 {
		t.Errorf("counted %d unknown and %d revoked, want 4 and 5", u, r)
	}

	// The log names the reason and the cluster, and nothing else of a
	// certificate: no binding, no encoded certificate.
	logs := s.logs.String()
	if !strings.Contains(logs, `"reason":"revoked"`) || !strings.Contains(logs, `"cluster":"cl-1"`) || !strings.Contains(logs, `"reason":"unknown"`) {
		t.Errorf("the log lacks a refusal with its reason and cluster:\n%s", logs)
	}
	for _, a := range []agent{lost, first, second} {
		if strings.Contains(logs, string(a.id.Binding)) {
			t.Errorf("the log holds a binding:\n%s", logs)
		}
	}
	if strings.Contains(logs, "BEGIN") || strings.Contains(logs, "MII") {
		t.Errorf("the log holds something encoded:\n%s", logs)
	}
}

// When the record cannot be read nothing is decided, and nobody is served.
func TestAnUnreadableRecordServesNobody(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	c := s.client(a.cert)
	if got, err := s.whoami(c); err != nil || got.status != http.StatusOK {
		t.Fatalf("before: %d, %v", got.status, err)
	}
	if err := s.store.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := s.whoami(c)
	s.wantRefused("with the store closed", got, err, http.StatusServiceUnavailable, RefusedUnavailable)
	if n := s.count(RefusedUnavailable); n != 1 {
		t.Errorf("%d refusals for an unreadable record were counted", n)
	}
}

// failingStore is a store whose record of the current binding cannot be
// read, though the database answers.
type failingStore struct{ store.Store }

type failingQueries struct{ store.Queries }

var errRecord = errors.New("the record is damaged")

func (failingQueries) GetCurrentLinkBinding(context.Context, string) (store.LinkBinding, error) {
	return store.LinkBinding{}, errRecord
}

func (f failingStore) Read(ctx context.Context, fn func(store.Queries) error) error {
	return f.Store.Read(ctx, func(q store.Queries) error { return fn(failingQueries{q}) })
}

// A record that cannot be read is not "no binding": the answer is that
// nothing could be decided, not that the hub knows no such binding.
func TestARecordThatCannotBeReadIsNotAnAnswer(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	broken, err := New(Options{CA: s.ca, Store: failingStore{s.store}, DNSNames: []string{"hub.example.test"},
		Log: slog.New(slog.NewJSONHandler(s.logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(a.cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, WhoAmIPath, nil)
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	w := httptest.NewRecorder()
	broken.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"refused":"unavailable"`) {
		t.Errorf("with a record that cannot be read: %d %s", w.Code, w.Body)
	}
	if logs := s.logs.String(); !strings.Contains(logs, errRecord.Error()) || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("the log does not say that the record could not be read:\n%s", logs)
	}
}

// Every connection shows its certificate: none is resumed from a ticket.
func TestNoSessionIsResumed(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	cache := tls.NewLRUClientSessionCache(4)
	for i := range 3 {
		c := s.client(a.cert)
		c.Transport.(*http.Transport).TLSClientConfig.ClientSessionCache = cache
		resp, err := c.Get("https://" + s.addr + WhoAmIPath)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.TLS.DidResume {
			t.Errorf("connection %d resumed a session", i+1)
		}
		c.Transport.(*http.Transport).CloseIdleConnections()
	}
}

// The check of a request stands without the handshake: a request that
// reaches the handler with no certificate, or with one the handshake should
// have stopped, is refused there.
func TestTheRequestCheckDoesNotRelyOnTheHandshake(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	other, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	parse := func(c tls.Certificate) *x509.Certificate {
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return leaf
	}
	h := s.server.Handler()
	for name, state := range map[string]*tls.ConnectionState{
		"no TLS":                      nil,
		"TLS without a certificate":   {},
		"a certificate of another CA": {PeerCertificates: []*x509.Certificate{parse(issue(t, other, a.id).cert)}},
		// The good certificate is not the first: only the first counts.
		"a foreign certificate before the agent's": {PeerCertificates: []*x509.Certificate{parse(issue(t, other, a.id).cert), parse(a.cert)}},
	} {
		r := httptest.NewRequest(http.MethodGet, WhoAmIPath, nil)
		r.TLS = state
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), `"refused":"certificate"`) || strings.Contains(w.Body.String(), "clusterId") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if n := s.count(RefusedCertificate); n != 4 {
		t.Errorf("%d refusals were counted, want 4", n)
	}
	// And the same handler serves the agent's own certificate.
	r := httptest.NewRequest(http.MethodGet, WhoAmIPath, nil)
	r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{parse(a.cert)}}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("the agent's certificate: %d %s", w.Code, w.Body)
	}
}

// The hub's link certificate is of the link CA, for the names it was given,
// with a key that is new at every start and renewed while the hub runs.
func TestTheHubsLinkCertificate(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	served := func(c *http.Client) (*x509.Certificate, crypto.PublicKey) {
		t.Helper()
		resp, err := c.Get("https://" + s.addr + WhoAmIPath)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		leaf := resp.TLS.PeerCertificates[0]
		if resp.TLS.Version != tls.VersionTLS13 || len(resp.TLS.PeerCertificates) != 1 {
			t.Errorf("TLS version %x, %d certificates", resp.TLS.Version, len(resp.TLS.PeerCertificates))
		}
		return leaf, leaf.PublicKey
	}
	first, firstKey := served(s.client(a.cert))
	if len(first.DNSNames) != 1 || first.DNSNames[0] != "hub.example.test" || len(first.IPAddresses) != 1 || !first.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")) {
		t.Errorf("the certificate is for %v and %v", first.DNSNames, first.IPAddresses)
	}
	// By address, too: the client verifies the address it dialled.
	byIP := s.client(a.cert)
	byIP.Transport.(*http.Transport).TLSClientConfig.ServerName = ""
	served(byIP)
	// A client that expects another name does not connect.
	wrong := s.client(a.cert)
	wrong.Transport.(*http.Transport).TLSClientConfig.ServerName = "other.example.test"
	if _, err := s.whoami(wrong); err == nil {
		t.Error("a client that expected another name connected")
	}
	// A client that trusts another CA does not connect.
	other, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	foreign := s.client(a.cert)
	foreign.Transport.(*http.Transport).TLSClientConfig.RootCAs = other.Pool()
	if _, err := s.whoami(foreign); err == nil {
		t.Error("a client that trusts another CA connected")
	}

	// The same certificate until a third of its life has passed, then a
	// new one with a new key.
	move := func(d time.Duration) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.clock = s.clock.Add(d)
	}
	move(serverCertificateRenewal - time.Second)
	if again, _ := served(s.client(a.cert)); !again.Equal(first) {
		t.Error("the certificate changed before its renewal")
	}
	move(2 * time.Second)
	second, secondKey := served(s.client(a.cert))
	if second.Equal(first) {
		t.Error("the certificate was not renewed")
	}
	if k, ok := secondKey.(interface{ Equal(crypto.PublicKey) bool }); !ok || k.Equal(firstKey) {
		t.Error("the renewed certificate has the key of the one before")
	}
}

// A name that cannot be in a certificate, or none at all, is refused before
// anything listens.
func TestNewRefusesNamesThatCannotBeServed(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, o := range map[string]Options{
		"no name":     {CA: ca, Store: st, Log: log},
		"a wildcard":  {CA: ca, Store: st, Log: log, DNSNames: []string{"*.example.test"}},
		"no CA":       {Store: st, Log: log, DNSNames: []string{"hub.example.test"}},
		"an empty CA": {CA: &pki.CA{}, Store: st, Log: log, DNSNames: []string{"hub.example.test"}},
		"no store":    {CA: ca, Log: log, DNSNames: []string{"hub.example.test"}},
	} {
		if s, err := New(o); err == nil || s != nil {
			t.Errorf("%s: a listener was made", name)
		}
	}
}
