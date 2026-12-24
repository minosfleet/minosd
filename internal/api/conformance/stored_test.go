package conformance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/obs"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres"
	"github.com/minosfleet/minosd/internal/store/postgres/pgtest"
	"github.com/minosfleet/minosd/internal/store/sqlite"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The identity provider the hub of the tests is configured for. Nothing
// contacts it: sessions are started directly (auth.Service.StartSession),
// and the sign-in itself has its own tests in package auth.
const (
	testIssuer       = "https://idp.example.test"
	bootstrapSubject = "conformance-admin"
)

// What the hub of the tests serves attach links with.
const (
	testPublicURL        = "https://minosd.example.test"
	testAgentImage       = "registry.example.test/minosd/minosd-agent:v0.1.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testAgentManageImage = "registry.example.test/minosd/minosd-agent-manage:v0.1.0@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	testPin              = "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
)

// groupsMaxAge is for how long the hub of the tests believes the groups of a
// sign-in. It differs from both session durations (an hour), so that a hub
// that took one of those for it is seen by TestGroupsCountWhatGrants.
const groupsMaxAge = 3 * time.Hour

// streamInterval is how often an event stream of the tests checks that its
// credential still works.
const streamInterval = 50 * time.Millisecond

// storedHub is the hub as it runs, on a store of its own: the public
// handler exactly as hub.NewAPI assembles it for the binary, and the jobs.
type storedHub struct {
	// path is the file of the store; empty when it is PostgreSQL.
	path string
	// dsn is the connection string of the store's database on PostgreSQL;
	// empty on SQLite.
	dsn     string
	store   store.Store
	api     *hub.API
	metrics *obs.Metrics
	url     string

	// logs is everything the hub logged.
	logs *lockedBuffer

	// importEpoch is the session of the agent's last Hello that said
	// what it says of config imports (SayConfigImport).
	importEpoch int64
	// updateEpoch is the session of the agent's last Hello, as
	// SayAgentImage says it.
	updateEpoch int64
	// upgradeLater is how far Advance moved the clock of the upgrade
	// link's calls on.
	upgradeLater time.Duration
	// upgradeEpoch is the session of the agent's last Hello, as
	// SetAgentUpgrades says it.
	upgradeEpoch int64

	// linkCA is the link CA whose certificate the hub's attach links
	// serve.
	linkCA *pki.CA

	// holding is the hold a test has set on the next detach, if any.
	holding atomic.Pointer[hold]

	// failFetchAudit makes the store refuse the next audit entry of a
	// served fetch of an attach link, as a failed write would.
	failFetchAudit atomic.Bool
}

// The moments of a detach at which a test can hold the call.
const (
	// callArrived: the hub has the request and has not looked at it.
	callArrived = "the call arrived"
	// changeMade: the cluster is deleted in a transaction that is not
	// committed.
	changeMade = "the change is made and not committed"
	// changeCommitted: the cluster is gone and the audit entry of the call
	// is about to be written.
	changeCommitted = "the change is committed and its entry is not written"
)

// hold stops one detach at one moment, so that a test can do something at
// exactly that moment (close the connection) instead of guessing it with a
// timer. The hub runs as it is: the hold sits in front of its handler and
// around its store, and passes everything else through.
type hold struct {
	at string

	// request receives the context of the call when it arrives.
	request chan context.Context
	// held is closed when the call has stopped at the moment.
	held chan struct{}
	// resume is closed to let the call go on (see release).
	resume chan struct{}
	// done is closed when the hub has finished with the call.
	done chan struct{}

	stop, let sync.Once
}

// release lets the held call go on.
func (h *hold) release() { h.let.Do(func() { close(h.resume) }) }

// holdNextDetach sets a hold on the next detach. The test releases the call
// and clears the hold with s.holding.Store(nil); a test that fails before it
// did leaves no call held, so that the server can close.
func (s *storedHub) holdNextDetach(t *testing.T, at string) *hold {
	t.Helper()
	h := &hold{at: at, request: make(chan context.Context, 1), held: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	s.holding.Store(h)
	t.Cleanup(h.release)
	return h
}

// reached holds the call when a hold is set for this moment.
func (s *storedHub) reached(at string) {
	h := s.holding.Load()
	if h == nil || h.at != at {
		return
	}
	h.stop.Do(func() { close(h.held) })
	<-h.resume
}

// serve is the handler of the hub with the hold in front of it.
func (s *storedHub) serve(w http.ResponseWriter, r *http.Request) {
	h := s.holding.Load()
	if h == nil || r.Method != http.MethodDelete {
		s.api.Handler.ServeHTTP(w, r)
		return
	}
	select {
	case h.request <- r.Context():
	default: // a second detach under one hold is not held
		s.api.Handler.ServeHTTP(w, r)
		return
	}
	defer close(h.done)
	s.reached(callArrived)
	s.api.Handler.ServeHTTP(w, r)
}

// holdingStore is the store of the hub with the hold around its writes.
type holdingStore struct {
	store.Store
	hub *storedHub
}

func (s holdingStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	return s.Store.Write(ctx, func(q store.Queries) error { return fn(holdingQueries{Queries: q, hub: s.hub}) })
}

type holdingQueries struct {
	store.Queries
	hub *storedHub
}

func (q holdingQueries) DeleteCluster(ctx context.Context, id string) (bool, error) {
	found, err := q.Queries.DeleteCluster(ctx, id)
	q.hub.reached(changeMade)
	return found, err
}

func (q holdingQueries) InsertAuditEvent(ctx context.Context, e store.AuditEvent) error {
	if e.Action == "deleteCluster" && e.Outcome == "success" {
		q.hub.reached(changeCommitted)
	}
	if e.Action == "fetchAttachLink" && e.Outcome == "success" && q.hub.failFetchAudit.CompareAndSwap(true, false) {
		return errors.New("the store refused the write (test)")
	}
	return q.Queries.InsertAuditEvent(ctx, e)
}

var _ backend = (*storedHub)(nil)

// agentAnswers is the agent gateway of the tests: every agent answers a
// refresh. The real gateway is built separately.
type agentAnswers struct{}

func (agentAnswers) Refresh(context.Context, string) error { return nil }

// envStore chooses the store of the hub of the tests: "postgres" runs it on
// a database of the PostgreSQL server of the tests (make
// store-postgres-test sets it), anything else on a SQLite file.
const envStore = "MINOSD_TEST_STORE"

// openTestStore opens the store of a hub of the tests. path is the SQLite
// file, empty on PostgreSQL; dsn is the connection string of the database on
// PostgreSQL, empty on SQLite.
func openTestStore(ctx context.Context, t *testing.T) (st store.Store, path, dsn string, err error) {
	if os.Getenv(envStore) == "postgres" {
		dsn = pgtest.Get(t).Database(t)
		st, err = postgres.Open(ctx, dsn)
		return st, "", dsn, err
	}
	path = filepath.Join(t.TempDir(), "minosd.db")
	st, err = sqlite.Open(ctx, path)
	return st, path, "", err
}

func newStoredHub(t *testing.T, change func(*hub.APIOptions)) *storedHub {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	st, path, dsn, err := openTestStore(ctx, t)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	tracing, err := obs.NewTracing(ctx, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	wake := make(chan struct{}, 1)
	metrics := obs.NewMetrics("test")
	linkCA, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	s := &storedHub{path: path, dsn: dsn, store: st, metrics: metrics, logs: logs, linkCA: linkCA}
	opts := hub.APIOptions{
		Store: holdingStore{Store: st, hub: s}, Log: log, Metrics: metrics, Tracing: tracing,
		Auth: auth.Config{Issuer: testIssuer, BootstrapAdminSubject: bootstrapSubject, SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: groupsMaxAge},
		OIDC: auth.OIDCConfig{Issuer: testIssuer, ClientID: "minosd", PublicURL: "https://minosd.example.test"},
		Wake: func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		},
		KeepAlive: streamInterval,
		AttachLinks: apiserver.AttachLinks{PublicURL: testPublicURL, Images: agentimages.Fixed{Observe: testAgentImage, Manage: testAgentManageImage, ManageBundle: testBundle{}},
			LinkURL: "https://link.example.test:8443", LinkCAPEM: linkCA.CertificatePEM(), Pin: testPin},
		// The tests fetch many links from one address; the limit has a
		// test of its own.
		AttachFetchBurst: 10000,
		// The list the in-memory server offers, so that both answer alike.
		TalosVersions:      upgradetargets.Fixed{List: memory.TalosVersions},
		KubernetesVersions: upgradetargets.FixedKube{List: memory.KubernetesVersions},
	}
	if change != nil {
		change(&opts)
	}
	api, err := hub.NewAPI(opts)
	if err != nil {
		t.Fatal(err)
	}
	jobs := &hub.Jobs{Store: st, Events: api.Events, Refresher: agentAnswers{}, Log: log, Poll: 20 * time.Millisecond, Wake: wake,
		Sweep: time.Hour, SessionIdle: time.Hour, IdempotencyTTL: apiserver.IdempotencyTTL}
	done := make(chan struct{})
	go func() {
		defer close(done)
		jobs.Run(ctx)
	}()
	s.api = api
	ts := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		ts.Close()
		cancel()
		<-done
		_ = st.Close()
	})
	s.url = ts.URL
	return s
}

// user makes a user known to the hub, as their first sign-in would, and
// returns their id.
func (s *storedHub) user(t *testing.T, subject string, groups ...string) string {
	t.Helper()
	ctx := context.Background()
	id := "us-test-" + subject
	if err := s.store.Write(ctx, func(q store.Queries) error {
		now := store.Micros(time.Now())
		if err := q.InsertUser(ctx, store.User{ID: id, Issuer: testIssuer, Subject: subject, Etag: "1", CreatedAt: now,
			LastSignInAt: sql.NullInt64{Int64: now, Valid: true}, GroupsReadAt: sql.NullInt64{Int64: now, Valid: true}}); err != nil {
			return err
		}
		return q.ReplaceUserGroups(ctx, id, groups)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// SignIn records what a sign-in tells the hub of a user, as the sign-in
// does: its time, the groups of its claim, and that the claim was present.
func (s *storedHub) SignIn(userID string, groups []string, at time.Time) error {
	ctx := context.Background()
	return s.store.Write(ctx, func(q store.Queries) error {
		u, err := q.GetUser(ctx, userID)
		if err != nil {
			return err
		}
		u.LastSignInAt = sql.NullInt64{Int64: store.Micros(at), Valid: true}
		u.GroupsReadAt = u.LastSignInAt
		u.GroupsClaim, u.GroupsDropped = sql.NullString{String: "present", Valid: true}, 0
		if _, err := q.UpdateUserSignIn(ctx, u); err != nil {
			return err
		}
		return q.ReplaceUserGroups(ctx, userID, groups)
	})
}

// counter reads one counter of the hub's metrics, summed over the series
// that carry the given label value.
func (s *storedHub) counter(t *testing.T, name, label, value string) float64 {
	t.Helper()
	families, err := s.metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	total := 0.0
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == label && l.GetValue() == value {
					total += m.GetCounter().GetValue()
				}
			}
		}
	}
	return total
}

// credential is what a client of the tests presents.
type credential struct {
	cookie string // the value of the session cookie
	bearer string // a hub-issued token
}

// session starts a browser session of a user.
func (s *storedHub) session(t *testing.T, userID string) *credential {
	t.Helper()
	value, err := s.api.Auth.StartSession(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return &credential{cookie: value}
}

// client returns an HTTP client that presents a credential with every
// request, or nothing when cred is nil.
func (s *storedHub) client(t *testing.T, cred *credential) *http.Client {
	t.Helper()
	return &http.Client{Transport: presenting{cred: cred, next: http.DefaultTransport}}
}

// presenting adds a credential to requests that carry none of their own.
type presenting struct {
	cred *credential
	next http.RoundTripper
}

func (p presenting) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.cred != nil && r.Header.Get("Authorization") == "" && r.Header.Get("Cookie") == "" {
		r = r.Clone(r.Context())
		if p.cred.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+p.cred.bearer)
		}
		if p.cred.cookie != "" {
			r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: p.cred.cookie})
		}
	}
	return p.next.RoundTrip(r)
}

// Observe passes a report to the hub's Observe, which tests call in place
// of the agent link.
func (s *storedHub) Observe(clusterID string, o memory.Observation) error {
	machines := make([]apiserver.ObservedMachine, len(o.Machines))
	for i, m := range o.Machines {
		machines[i] = apiserver.ObservedMachine(m)
	}
	return s.api.Server.Observe(context.Background(), clusterID, apiserver.Observation{
		AgentVersion: o.AgentVersion, KubernetesVersion: o.KubernetesVersion, KubernetesVersions: o.KubernetesVersions, Machines: machines,
		Health: o.Health, Changes: o.Changes, Components: o.Components, Settings: o.Settings, Rewrite: o.Rewrite,
	})
}

// UseJoinToken spends a join token through the hub's UseJoinToken, which
// tests call in place of the agent link's enrolment. The refusal is
// reported as the in-memory implementation reports it, so that one test
// reads both.
func (s *storedHub) UseJoinToken(secret string) (string, error) {
	id, err := s.api.Server.UseJoinToken(context.Background(), secret)
	if errors.Is(err, apiserver.ErrJoinTokenRefused) {
		return "", memory.ErrJoinTokenRefused
	}
	return id, err
}

// FetchAttachLink spends an attach link as its fetch does. The refusal is
// reported as the in-memory implementation reports it.
func (s *storedHub) FetchAttachLink(value string) error {
	_, err := s.api.Server.FetchAttachLink(context.Background(), value, apiserver.Fetcher{SourceAddress: "192.0.2.1"})
	if errors.Is(err, apiserver.ErrAttachLinkRefused) {
		return memory.ErrAttachLinkRefused
	}
	return err
}

func (s *storedHub) FirstEventID() string { return s.api.Server.FirstEventID() }

// TestMachineIDsAgree: the tests name machines by memory.MachineID for both
// implementations.
func TestMachineIDsAgree(t *testing.T) {
	if a, b := memory.MachineID("cl-1", "uuid-1"), apiserver.MachineID("cl-1", "uuid-1"); a != b {
		t.Errorf("machine ids differ: %s, %s", a, b)
	}
}

func (s *storedHub) ReportIntent(machineID string, r server.IntentReport) error {
	return s.api.Server.ReportIntent(machineID, r)
}

// applyLink is the hub's side of apply requests on the agent link, on the
// store of this hub.
func (s *storedHub) applyLink() *apiserver.ApplyLink {
	return &apiserver.ApplyLink{Audit: s.api.Audit, Events: func() events.Publisher { return s.api.Events }}
}

// agentEpoch is the epoch of the session of the cluster's agent, opened now
// when there is none.
func (s *storedHub) agentEpoch(ctx context.Context, q store.Queries, clusterID string) (int64, error) {
	sess, err := q.GetLinkSession(ctx, clusterID)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return sess.Epoch, err
	}
	b, err := q.GetCurrentLinkBinding(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		b.Binding = string(pki.NewBinding())
		if err = q.InsertLinkBinding(ctx, b.Binding, clusterID, store.Micros(time.Now())); err == nil {
			_, err = q.ActivateLinkBinding(ctx, b.Binding)
		}
	}
	if err != nil {
		return 0, err
	}
	return q.OpenLinkSession(ctx, clusterID, b.Binding, "s")
}

// OldIntent is memory's, on the store.
func (s *storedHub) OldIntent(clusterID, text string) error {
	ctx := context.Background()
	return s.store.Write(ctx, func(q store.Queries) error {
		v, err := q.NextClusterIntentVersion(ctx, clusterID)
		if err != nil {
			return err
		}
		now := store.Micros(time.Now())
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: clusterID, ID: "in-old-" + clusterID, Form: intent.FormPatches, Patches: text, Version: v, Digest: intent.Digest(text),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: now, CreatedAt: now, Etag: "e-old"})
	})
}

// says is what the agent of a session says of intents in its Hello: it
// builds from settings and matches described machines.
func says(ctx context.Context, q store.Queries, clusterID string, epoch int64) error {
	if _, err := q.SetClusterAgentIntentSettings(ctx, clusterID, epoch); err != nil {
		return err
	}
	_, err := q.SetClusterAgentIntentMembers(ctx, clusterID, epoch)
	return err
}

// CoverMachines is memory's, on the store.
func (s *storedHub) CoverMachines(clusterID string, addrs ...string) error {
	ctx := context.Background()
	ids := make([]string, 0, len(addrs))
	var version int64
	if err := s.store.Write(ctx, func(q store.Queries) error {
		for i, a := range addrs {
			id := apiserver.MachineID(clusterID, a)
			ids = append(ids, id)
			if _, err := q.GetMachine(ctx, id); !errors.Is(err, store.ErrNotFound) {
				if err != nil {
					return err
				}
				continue
			}
			role := server.Worker
			if i == 0 {
				role = server.Controlplane
			}
			doc, err := json.Marshal(server.Machine{Id: id, ClusterId: clusterID, Hostname: "node-" + a, Role: role, Addresses: []string{a}, Stage: server.MachineStageRunning,
				Ready: true, LastSeenAt: time.Now().UTC(), Versions: server.MachineVersions{Talos: "v1.14.5", Extensions: []server.MachineExtension{}}})
			if err != nil {
				return err
			}
			if err := q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: clusterID, Doc: string(doc)}); err != nil {
				return err
			}
		}
		row, err := q.GetClusterIntent(ctx, clusterID)
		if err != nil {
			return err
		}
		covers, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		version, row.MachineIds, row.CoversBy = row.Version, store.NullString(ptr(string(covers))), store.CoversImport
		if err := q.PutClusterIntent(ctx, row); err != nil {
			return err
		}
		epoch, err := s.agentEpoch(ctx, q, clusterID)
		if err != nil {
			return err
		}
		return says(ctx, q, clusterID, epoch)
	}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.ReportIntent(id, server.IntentReport{Comparison: server.Current, IntentVersion: &version, ReportedAt: ptr(time.Now().UTC()),
			TalosVersion: ptr("v1.14.5"), Paths: []server.IntentPathResult{}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *storedHub) SetAgentMode(clusterID string, manage, chooses bool) error {
	ctx := context.Background()
	var announce func()
	err := s.store.Write(ctx, func(q store.Queries) (err error) {
		announce, err = s.applyLink().Mode(ctx, q, clusterID, manage, chooses, 0, 0, time.Now().UTC())
		return err
	})
	if err == nil && announce != nil {
		announce()
	}
	return err
}

// testBundle stands in for the signature of the manage image: the hub
// relays it and checks nothing of it beyond its form.
type testBundle struct{}

func (testBundle) Bundle(context.Context) ([]byte, error) { return testBundleJSON, nil }

func (testBundle) Peek() ([]byte, error, bool) { return testBundleJSON, nil, true }

var testBundleJSON = []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)

// updateLink is the hub's side of agent updates on the agent link, on the
// store of this hub.
func (s *storedHub) updateLink() *apiserver.UpdateLink {
	return &apiserver.UpdateLink{Audit: s.api.Audit, Events: func() events.Publisher { return s.api.Events }, Images: agentimages.Fixed{Manage: testAgentManageImage, ManageBundle: testBundle{}}}
}

// storedWrite runs fn in a transaction of the store and announces after it.
func (s *storedHub) storedWrite(fn func(q store.Queries) (func(), error)) error {
	var announce func()
	err := s.store.Write(context.Background(), func(q store.Queries) (err error) {
		announce, err = fn(q)
		return err
	})
	if err == nil && announce != nil {
		announce()
	}
	return err
}

func (s *storedHub) SayAgentImage(clusterID, image string) error {
	ctx := context.Background()
	return s.storedWrite(func(q store.Queries) (func(), error) {
		c, err := q.GetCluster(ctx, clusterID)
		if err != nil {
			return nil, err
		}
		// Each Hello is a new session of the agent.
		s.updateEpoch++
		return s.updateLink().Hello(ctx, q, clusterID, s.updateEpoch, c.AgentMode == store.AgentManage, image, s.updateEpoch, time.Now().UTC())
	})
}

func (s *storedHub) ReportAgentUpdate(id, refused string) error {
	ctx := context.Background()
	var u store.AgentUpdate
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		u, err = q.GetAgentUpdate(ctx, id)
		return err
	}); err != nil {
		return err
	}
	link := s.updateLink()
	if u.State == string(server.AgentUpdateRequested) {
		offered := false
		if err := s.storedWrite(func(q store.Queries) (func(), error) {
			offer, announce, err := link.Offer(ctx, q, u.ClusterID, s.updateEpoch, time.Now().UTC())
			offered = offer.GetRequest() == id
			return announce, err
		}); err != nil {
			return err
		}
		if !offered {
			return errors.New("the agent update was not offered")
		}
	}
	known := false
	if err := s.storedWrite(func(q store.Queries) (func(), error) {
		k, announce, err := link.Report(ctx, q, u.ClusterID, s.updateEpoch, id, refused, time.Now().UTC())
		known = k
		return announce, err
	}); err != nil {
		return err
	}
	if !known {
		return errors.New("the agent update is not known")
	}
	return nil
}

// upgradeLink is the hub's side of upgrade requests on the agent link, on
// the store of this hub.
func (s *storedHub) upgradeLink() *apiserver.UpgradeLink {
	return &apiserver.UpgradeLink{Audit: s.api.Audit, Events: func() events.Publisher { return s.api.Events }}
}

// SetAgentUpgrades drives the hub's side of a Hello of a new session that
// says, in the mode the agent said last, whether it runs upgrade requests.
// upgradeNow is the clock of the upgrade link's calls.
func (s *storedHub) upgradeNow() time.Time { return time.Now().UTC().Add(s.upgradeLater) }

// Advance moves the clock of the upgrade link's calls on by d.
func (s *storedHub) Advance(d time.Duration) { s.upgradeLater += d }

func (s *storedHub) SetAgentUpgrades(clusterID string, upgrades bool) error {
	return s.setAgentUpgrades(clusterID, upgrades, true, false, false, false)
}

func (s *storedHub) SetAgentUpgradesNoSchematic(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, false, false, false, false)
}

func (s *storedHub) SetAgentUpgradesKubernetes(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, true, true, false, false)
}

func (s *storedHub) SetAgentUpgradesSteps(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, true, true, true, false)
}

func (s *storedHub) SetAgentUpgradesChecks(clusterID string) error {
	return s.setAgentUpgrades(clusterID, true, true, true, true, true)
}

// AnswerUpgradeCheck drives the hub's side of the link as the agent would:
// the check is given in the poll of the agent's session, then answered.
func (s *storedHub) AnswerUpgradeCheck(id string, answer server.UpgradeCheckRequest) error {
	ctx := context.Background()
	return s.storedWrite(func(q store.Queries) (func(), error) {
		var clusterID string
		rows, err := q.ListOpenUpgradeChecks(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range rows {
			if c.ID == id {
				clusterID = c.ClusterID
			}
		}
		if clusterID == "" {
			return nil, errors.New("no open check " + id)
		}
		link, now := s.upgradeLink(), s.upgradeNow()
		offer, _, err := link.OfferCheck(ctx, q, clusterID, s.upgradeEpoch, now)
		if err != nil {
			return nil, err
		}
		if offer.GetRequest() != id {
			return nil, errors.New("the check was not offered")
		}
		req := &linkv1alpha1.UpgradeCheckReportRequest{Epoch: uint64(s.upgradeEpoch), Stream: "s", Request: id,
			FindingsMore: answer.FindingsMore, ManifestsMore: answer.ManifestsMore, ManifestsRead: answer.ManifestsRead}
		if answer.RefusedBecause != nil {
			req.Refused = *answer.RefusedBecause
		}
		if answer.RefusedOn != nil {
			req.Machine = answer.RefusedOn.Machine
		}
		text := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		for _, f := range answer.Findings {
			v := &linkv1alpha1.UpgradeCheckFinding{Kind: string(f.Kind), Component: text(f.Component), Value: f.Value}
			for _, m := range f.Machines {
				v.Machines = append(v.Machines, m.Machine)
			}
			if f.Objects != nil {
				v.Objects = uint32(*f.Objects)
			}
			req.Findings = append(req.Findings, v)
		}
		for _, m := range answer.Manifests {
			req.Manifests = append(req.Manifests, &linkv1alpha1.UpgradeCheckManifest{Action: string(m.Action), Group: text(m.Group), Kind: m.Kind, Namespace: text(m.Namespace), Name: text(m.Name)})
		}
		known, announce, err := link.AnswerCheck(ctx, q, clusterID, req, now)
		if err == nil && !known {
			err = errors.New("the check's answer was not taken")
		}
		return announce, err
	})
}

func (s *storedHub) setAgentUpgrades(clusterID string, upgrades, schematic, kubernetes, steps, checks bool) error {
	ctx := context.Background()
	return s.storedWrite(func(q store.Queries) (func(), error) {
		c, err := q.GetCluster(ctx, clusterID)
		if err != nil {
			return nil, err
		}
		// A Hello opens a session of the cluster's binding: the word is
		// the session's.
		b, err := q.GetCurrentLinkBinding(ctx, clusterID)
		if errors.Is(err, store.ErrNotFound) {
			// A cluster whose agent never enrolled here: the binding an
			// enrolment would have made.
			b.Binding = string(pki.NewBinding())
			if err = q.InsertLinkBinding(ctx, b.Binding, clusterID, store.Micros(time.Now())); err == nil {
				_, err = q.ActivateLinkBinding(ctx, b.Binding)
			}
		}
		if err != nil {
			return nil, err
		}
		if s.upgradeEpoch, err = q.OpenLinkSession(ctx, clusterID, b.Binding, "s"); err != nil {
			return nil, err
		}
		return s.upgradeLink().Hello(ctx, q, clusterID, s.upgradeEpoch, c.AgentMode == store.AgentManage && upgrades, schematic, kubernetes, steps, steps, checks, s.upgradeNow())
	})
}

// ReportUpgrade drives the hub's side of the link as the agent would: a
// pending request is offered in the poll of the agent's session, and the
// machines are reported in phase, with reason at the end.
func (s *storedHub) ReportUpgrade(id string, phase memory.UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress) error {
	return s.ReportUpgradeStep(id, phase, reason, machines, nil)
}

// ReportUpgradeStep is ReportUpgrade with the step a pause waits before.
func (s *storedHub) ReportUpgradeStep(id string, phase memory.UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress, next *server.UpgradeStep) error {
	ctx := context.Background()
	var r store.UpgradeRequest
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(ctx, id)
		return err
	}); err != nil {
		return err
	}
	link := s.upgradeLink()
	// The agent polls before it reports: a pending request is given, and a
	// later session takes over a running one.
	offered := false
	if err := s.storedWrite(func(q store.Queries) (func(), error) {
		offer, _, _, announce, err := link.Offer(ctx, q, r.ClusterID, s.upgradeEpoch, s.upgradeNow())
		offered = offer.GetRequest() == id
		return announce, err
	}); err != nil {
		return err
	}
	if r.State == string(server.UpgradePending) && !offered {
		return errors.New("the upgrade request was not offered")
	}
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(s.upgradeEpoch), Stream: "s", Request: id, Reason: string(reason)}
	if next != nil {
		parts := map[server.UpgradeStepPart]linkv1alpha1.UpgradeStepPart{
			server.UpgradeStepMachine:            linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE,
			server.UpgradeStepControlPlaneImages: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES,
			server.UpgradeStepKubelet:            linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET,
		}
		req.Next = &linkv1alpha1.UpgradeStep{Machine: next.Machine, Part: parts[next.Part]}
	}
	switch phase {
	case memory.UpgradePhaseRunning:
		req.Phase = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING
	case memory.UpgradePhasePaused:
		req.Phase = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED
	case memory.UpgradePhaseEnded:
		req.Phase = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	}
	for _, m := range machines {
		st := &linkv1alpha1.UpgradeMachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane, State: string(m.State)}
		if m.Reason != nil {
			st.Reason = *m.Reason
		}
		if m.FromVersion != nil {
			st.FromVersion = *m.FromVersion
		}
		if m.InstalledDigest != nil {
			st.InstalledDigest = *m.InstalledDigest
		}
		// The agent's clock, as its report carries it.
		if m.StartedAt != nil {
			st.StartedMicros = m.StartedAt.UnixMicro()
		}
		if m.EndedAt != nil {
			st.EndedMicros = m.EndedAt.UnixMicro()
		}
		req.Machines = append(req.Machines, st)
	}
	known := false
	if err := s.storedWrite(func(q store.Queries) (func(), error) {
		k, _, _, announce, err := link.Progress(ctx, q, r.ClusterID, req, s.upgradeNow())
		known = k
		return announce, err
	}); err != nil {
		return err
	}
	if !known {
		return errors.New("the upgrade request is not known")
	}
	return nil
}

// ReportUpgradeManifests reports the manifests sync of a running request
// over the link, in a running report that names no machine.
func (s *storedHub) ReportUpgradeManifests(id string, step server.UpgradeManifestsStep) error {
	ctx := context.Background()
	var r store.UpgradeRequest
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(ctx, id)
		return err
	}); err != nil {
		return err
	}
	m := &linkv1alpha1.UpgradeManifestsStep{State: string(step.State)}
	if step.Reason != nil {
		m.Reason = *step.Reason
	}
	if step.Machine != nil {
		m.Machine = *step.Machine
	}
	if step.StartedAt != nil {
		m.StartedMicros = step.StartedAt.UnixMicro()
	}
	if step.EndedAt != nil {
		m.EndedMicros = step.EndedAt.UnixMicro()
	}
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(s.upgradeEpoch), Stream: "s", Request: id,
		Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, Manifests: m}
	link := s.upgradeLink()
	known := false
	if err := s.storedWrite(func(q store.Queries) (func(), error) {
		k, _, _, announce, err := link.Progress(ctx, q, r.ClusterID, req, s.upgradeNow())
		known = k
		return announce, err
	}); err != nil {
		return err
	}
	if !known {
		return errors.New("the upgrade request is not known")
	}
	return nil
}

// ReportApply drives the hub's side of the link as the agent would: the
// request is offered, and the machines are reported, running or ended.
func (s *storedHub) ReportApply(id string, state server.ApplyRequestState, reason *server.ApplyRequestReason, machines []server.MachineApplyProgress) error {
	ctx := context.Background()
	var r store.ApplyRequest
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		r, err = q.GetApplyRequest(ctx, id)
		return err
	}); err != nil {
		return err
	}
	link := s.applyLink()
	var epoch int64
	if err := s.store.Read(ctx, func(q store.Queries) error {
		sess, err := q.GetLinkSession(ctx, r.ClusterID)
		epoch = sess.Epoch
		return err
	}); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	write := func(fn func(q store.Queries) (func(), error)) error {
		var announce func()
		err := s.store.Write(ctx, func(q store.Queries) (err error) {
			announce, err = fn(q)
			return err
		})
		if err == nil && announce != nil {
			announce()
		}
		return err
	}
	if r.State == string(server.ApplyPending) {
		// What the hub decides in the poll is committed, as on the link,
		// also when it gives nothing.
		offered := false
		if err := write(func(q store.Queries) (func(), error) {
			offer, announce, err := link.Offer(ctx, q, r.ClusterID, epoch, time.Now().UTC())
			offered = offer.GetRequest() == id
			return announce, err
		}); err != nil {
			return err
		}
		if !offered {
			return errors.New("the request was not offered")
		}
	}
	if state == server.ApplySent {
		return nil
	}
	req := &linkv1alpha1.ApplyProgressRequest{Epoch: uint64(epoch), Stream: "s", Request: id, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING}
	if state == server.ApplyDone || state == server.ApplyFailed || state == server.ApplyCanceled {
		req.Phase = linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED
		if len(machines) == 0 && reason != nil {
			req.Refused = string(*reason)
		}
	}
	for _, m := range machines {
		st := &linkv1alpha1.MachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane, State: string(m.State)}
		if m.Reason != nil {
			st.Reason = string(*m.Reason)
		}
		// The agent's clock, as its report carries it.
		if m.StartedAt != nil {
			st.StartedMicros = m.StartedAt.UnixMicro()
		}
		if m.EndedAt != nil {
			st.EndedMicros = m.EndedAt.UnixMicro()
		}
		req.Machines = append(req.Machines, st)
	}
	known := false
	if err := write(func(q store.Queries) (func(), error) {
		k, _, announce, err := link.Progress(ctx, q, r.ClusterID, req, time.Now().UTC())
		known = k
		return announce, err
	}); err != nil {
		return err
	}
	if !known {
		return errors.New("the request is not known")
	}
	return nil
}

// importLink is the hub's side of config imports on the agent link, on
// the store of this hub.
func (s *storedHub) importLink() *apiserver.ImportLink {
	return &apiserver.ImportLink{Events: func() events.Publisher { return s.api.Events }}
}

// SayConfigImport opens a session of the cluster's binding, whose Hello
// says what the agent says of imports.
func (s *storedHub) SayConfigImport(clusterID, setting string) error {
	ctx := context.Background()
	return s.storedWrite(func(q store.Queries) (func(), error) {
		b, err := q.GetCurrentLinkBinding(ctx, clusterID)
		if errors.Is(err, store.ErrNotFound) {
			b.Binding = string(pki.NewBinding())
			if err = q.InsertLinkBinding(ctx, b.Binding, clusterID, store.Micros(time.Now())); err == nil {
				_, err = q.ActivateLinkBinding(ctx, b.Binding)
			}
		}
		if err != nil {
			return nil, err
		}
		if s.importEpoch, err = q.OpenLinkSession(ctx, clusterID, b.Binding, "s"); err != nil {
			return nil, err
		}
		if err := says(ctx, q, clusterID, s.importEpoch); err != nil {
			return nil, err
		}
		return s.importLink().Hello(ctx, q, clusterID, s.importEpoch, setting != "", setting, true)
	})
}

// ReadConfigImport drives the hub's side of the link as the agent would:
// the import is offered in the poll of the agent's session, and the read
// names each machine by its address.
func (s *storedHub) ReadConfigImport(id string, machines []intent.ImportMachine, unread map[string]server.ConfigImportMachineReason) error {
	ctx := context.Background()
	var r store.ConfigImport
	if err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListOpenConfigImports(ctx)
		for _, row := range rows {
			if row.ID == id {
				r = row
			}
		}
		return err
	}); err != nil {
		return err
	}
	if r.ID == "" {
		return errors.New("no open config import " + id)
	}
	link := s.importLink()
	var addrs map[string]string
	if err := s.storedWrite(func(q store.Queries) (func(), error) {
		offer, announce, err := link.Offer(ctx, q, r.ClusterID, s.importEpoch, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		if offer.GetRequest() != id {
			return announce, errors.New("the config import was not offered")
		}
		addrs, err = link.Addresses(ctx, q, r.ClusterID)
		return announce, err
	}); err != nil {
		return err
	}
	var reads []*linkv1alpha1.ConfigImportMachine
	for _, m := range machines {
		r := &linkv1alpha1.ConfigImportMachine{Machine: addrs[m.ID], Role: m.Role, Text: m.Text,
			Settings: m.Settings, Contract: m.Contract, SettingsReason: m.SettingsReason}
		for _, p := range m.OwnedByUpgrades {
			r.OwnedByUpgrades = append(r.OwnedByUpgrades, &linkv1alpha1.ConfigImportPath{Document: p.Document, Path: p.Path})
		}
		reads = append(reads, r)
	}
	for mid, why := range unread {
		reads = append(reads, &linkv1alpha1.ConfigImportMachine{Machine: addrs[mid], Reason: string(why)})
	}
	now := time.Now().UTC()
	var keep func(context.Context, store.Queries) (bool, func(), error)
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		keep, err = link.Result(ctx, q, r.ClusterID, s.importEpoch, id, reads, false, now)
		return err
	}); err != nil {
		return err
	}
	return s.storedWrite(func(q store.Queries) (func(), error) {
		known, announce, err := keep(ctx, q)
		if err == nil && !known {
			err = errors.New("the config import's read was not taken")
		}
		return announce, err
	})
}
