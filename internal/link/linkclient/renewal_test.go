package linkclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// renewHub is a hub that answers Renew only. It signs whatever key it is
// asked for, as the hub's rule does in case 1, and keeps every request it
// was sent, in order. While lose is set it signs and then answers
// "unavailable": the answer is lost.
type renewHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	ca *pki.CA
	id pki.AgentIdentity

	mu   sync.Mutex
	sent [][]byte
	// shown is the certificate each renewal came under, in order.
	shown [][]byte
	lose  bool
	addr  string
	calls int
}

func (h *renewHub) Renew(_ context.Context, req *connect.Request[linkv1alpha1.RenewRequest]) (*connect.Response[linkv1alpha1.RenewResponse], error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	h.sent = append(h.sent, bytes.Clone(req.Msg.GetCertificateRequest()))
	der, err := h.ca.SignAgent(req.Msg.GetCertificateRequest(), h.id)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request"))
	}
	if h.lose {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("unavailable"))
	}
	return connect.NewResponse(&linkv1alpha1.RenewResponse{Certificate: der}), nil
}

func (h *renewHub) requests() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]byte(nil), h.sent...)
}

func (h *renewHub) setLose(v bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lose = v
}

// newRenewHub starts the hub on 127.0.0.1 with a certificate of ca, and
// returns it with an agent identity of ca for its key, saved in dir.
func newRenewHub(t *testing.T, ca *pki.CA, dir string) (*renewHub, *FileStore) {
	t.Helper()
	key, der, id := signed(t, ca, "cl-1", nil)
	h := &renewHub{ca: ca, id: id}
	path, handler := linkv1alpha1connect.NewAgentLinkHandler(h)
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			h.mu.Lock()
			h.shown = append(h.shown, r.TLS.PeerCertificates[0].Raw)
			h.mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	chain, skey, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: skey}}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	h.addr = srv.Listener.Addr().String()
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(context.Background(), &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	return h, st
}

// pinnedClient is a client whose key the hub pins, with its identity loaded
// from st: an agent process that starts.
func (h *renewHub) pinnedClient(t *testing.T, ca *pki.CA, st IdentityStore) *Client {
	t.Helper()
	c, err := New(Config{HubURL: "https://" + h.addr, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: st, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if ok, err := c.Load(context.Background()); err != nil || !ok {
		t.Fatalf("load: %v, %v", ok, err)
	}
	return c
}

// requestKey is the key a request asks for, read by the parser of the
// standard library, not by the code under test.
func requestKey(t *testing.T, csr []byte) []byte {
	t.Helper()
	r, err := x509.ParseCertificateRequest(csr)
	if err != nil {
		t.Fatal(err)
	}
	return r.RawSubjectPublicKeyInfo
}

func certKey(t *testing.T, der []byte) []byte {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c.RawSubjectPublicKeyInfo
}

func savedCertificate(t *testing.T, st IdentityStore) []byte {
	t.Helper()
	id, err := st.Load(context.Background())
	if err != nil || id == nil {
		t.Fatalf("the stored identity: %v", err)
	}
	return id.Certificate
}

// A pinned agent keeps its next key and its request before it first sends
// it, and sends the same request, to the byte, at every try until it is
// answered: also after a restart, and never with a new key.
func TestAPinnedRenewalSendsTheSameRequestUntilItIsAnswered(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	before := savedCertificate(t, st)
	c := h.pinnedClient(t, ca, st)
	ctx := context.Background()

	h.setLose(true)
	if err := c.Renew(ctx); err == nil {
		t.Fatal("a renewal whose answer was lost succeeded")
	}
	if err := c.Renew(ctx); err == nil {
		t.Fatal("a second renewal whose answer was lost succeeded")
	}
	// A restart: a new process on the same directory.
	c2 := h.pinnedClient(t, ca, st)
	if err := c2.Renew(ctx); err == nil {
		t.Fatal("a renewal after a restart whose answer was lost succeeded")
	}
	sent := h.requests()
	if len(sent) != 3 {
		t.Fatalf("%d requests reached the hub, want 3", len(sent))
	}
	for i := 1; i < len(sent); i++ {
		if !bytes.Equal(sent[i], sent[0]) {
			t.Errorf("request %d is not the first one sent: a new request was made at a retry", i+1)
		}
	}
	// The kept renewal is on disk, and the identity in use is the one
	// before.
	if _, err := os.Stat(filepath.Join(dir, renewalFile)); err != nil {
		t.Errorf("the renewal is not kept in the directory: %v", err)
	}
	if !bytes.Equal(savedCertificate(t, st), before) {
		t.Error("the identity changed while no answer was kept")
	}

	h.setLose(false)
	if err := c2.Renew(ctx); err != nil {
		t.Fatalf("the renewal answered: %v", err)
	}
	sent = h.requests()
	if len(sent) != 4 || !bytes.Equal(sent[3], sent[0]) {
		t.Fatalf("the answered renewal was not the request kept (%d sent)", len(sent))
	}
	if got := savedCertificate(t, st); !bytes.Equal(certKey(t, got), requestKey(t, sent[0])) {
		t.Error("the identity kept is not for the key of the request kept")
	}
	if _, err := os.Stat(filepath.Join(dir, renewalFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the renewal is still kept after its answer was: %v", err)
	}
	// The next renewal is a new key.
	if err := c2.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	sent = h.requests()
	if bytes.Equal(requestKey(t, sent[4]), requestKey(t, sent[0])) {
		t.Error("the renewal after an answered one asked for the same key")
	}
}

// A process that kept the answer and died before it forgot the renewal:
// the renewal kept is for the key in use, so it is done; the next renewal
// is for a new key, and nothing asks for the key in use again.
func TestARenewalAnsweredAndNotForgottenIsDone(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	c := h.pinnedClient(t, ca, st)
	ctx := context.Background()
	if err := c.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	sent := h.requests()
	// The crash: the renewal is back in the directory beside the identity
	// it brought.
	saved, err := st.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePending(ctx, &Pending{Key: saved.Key, Request: sent[0]}); err != nil {
		t.Fatal(err)
	}
	c2 := h.pinnedClient(t, ca, st)
	if err := c2.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	sent = h.requests()
	if len(sent) != 2 {
		t.Fatalf("%d requests, want 2", len(sent))
	}
	if bytes.Equal(sent[1], sent[0]) || bytes.Equal(requestKey(t, sent[1]), requestKey(t, sent[0])) {
		t.Error("a renewal already answered was sent again")
	}
}

// Where the next key cannot be kept, nothing is sent: a full disk, a
// read-only one, a directory whose sync fails. The identity in use and
// the directory stay as they were.
func TestNoRenewalIsSentThatCouldNotBeKept(t *testing.T) {
	realCreate, realWrite, realSync := createTemp, syncFile, syncDir
	t.Cleanup(func() { createTemp, syncFile, syncDir = realCreate, realWrite, realSync })
	for name, fault := range map[string]func(){
		"a full disk": func() {
			syncFile = func(*os.File) error { return syscall.ENOSPC }
		},
		"a read-only disk": func() {
			createTemp = func(string, string) (*os.File, error) { return nil, &os.PathError{Op: "open", Err: syscall.EROFS} }
		},
		"a directory whose sync fails": func() {
			syncDir = func(string) error { return errors.New("no sync") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			createTemp, syncFile, syncDir = realCreate, realWrite, realSync
			ca := newCA(t)
			dir := filepath.Join(t.TempDir(), "state")
			h, st := newRenewHub(t, ca, dir)
			before := savedCertificate(t, st)
			c := h.pinnedClient(t, ca, st)
			list := func() []string {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				var out []string
				for _, e := range entries {
					out = append(out, e.Name())
				}
				return out
			}
			files := list()
			fault()
			for range 2 {
				if err := c.Renew(context.Background()); err == nil {
					t.Fatal("a renewal that could not be kept succeeded")
				}
			}
			if n := len(h.requests()); n != 0 {
				t.Errorf("%d requests reached the hub", n)
			}
			createTemp, syncFile, syncDir = realCreate, realWrite, realSync
			if got := list(); !equalStrings(got, files) {
				t.Errorf("the directory holds %v, before %v", got, files)
			}
			if !bytes.Equal(savedCertificate(t, st), before) {
				t.Error("the identity changed")
			}
			// Mended, the agent renews.
			if err := c.Renew(context.Background()); err != nil {
				t.Fatalf("the renewal after the disk was mended: %v", err)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A renewal kept that cannot be read, or is not a request for its own key
// or of this cluster, is not sent, and no other is made in its place.
func TestARenewalKeptThatIsNotInOrderIsNotSent(t *testing.T) {
	ca := newCA(t)
	ctx := context.Background()
	otherKey, _, _ := signed(t, ca, "cl-1", nil)
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	ofOther, err := pki.NewAgentCSR(otherKey, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	ofOtherCluster, err := pki.NewAgentCSR(key, "cl-2")
	if err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*Pending{
		"a request for another key":    {Key: key, Request: ofOther},
		"a request of another cluster": {Key: key, Request: ofOtherCluster},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "state")
			h, st := newRenewHub(t, ca, dir)
			if err := st.SavePending(ctx, p); err != nil {
				t.Fatal(err)
			}
			c := h.pinnedClient(t, ca, st)
			if err := c.Renew(ctx); err == nil {
				t.Fatal("a renewal kept out of order was taken")
			}
			if n := len(h.requests()); n != 0 {
				t.Errorf("%d requests reached the hub", n)
			}
			if got, err := st.LoadPending(ctx); err != nil || got == nil || !bytes.Equal(got.Request, p.Request) {
				t.Errorf("the renewal kept was replaced: %v", err)
			}
		})
	}
	t.Run("a file that is not a renewal", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		h, st := newRenewHub(t, ca, dir)
		if err := os.WriteFile(filepath.Join(dir, renewalFile), []byte("not a renewal\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		c := h.pinnedClient(t, ca, st)
		if err := c.Renew(ctx); err == nil {
			t.Fatal("a renewal that cannot be read was replaced by a new one")
		}
		if n := len(h.requests()); n != 0 {
			t.Errorf("%d requests reached the hub", n)
		}
		if raw, err := os.ReadFile(filepath.Join(dir, renewalFile)); err != nil || string(raw) != "not a renewal\n" {
			t.Errorf("the file was changed: %v", err)
		}
	})
}

// A pinned key is renewed daily: not before 22 hours after its certificate
// began, by 24 hours, at a time its serial number spreads in between. A key
// the hub does not pin keeps today's third of the life.
func TestAPinnedKeyIsRenewedDaily(t *testing.T) {
	ca := newCA(t)
	var at time.Time
	clock := func() time.Time { return at }
	ats := map[time.Duration]bool{}
	for range 16 {
		key, der, _ := signed(t, ca, "cl-1", nil)
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		mem := &MemoryStore{}
		if err := mem.Save(context.Background(), &Identity{Key: key, Certificate: der}); err != nil {
			t.Fatal(err)
		}
		pinned, err := New(Config{HubURL: "https://hub.example.test", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, KeyPinned: true, Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		today, err := New(Config{HubURL: "https://hub.example.test", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, Now: clock})
		if err != nil {
			t.Fatal(err)
		}
		at = cert.NotBefore
		for _, c := range []*Client{pinned, today} {
			if ok, err := c.Load(context.Background()); err != nil || !ok {
				t.Fatal(err)
			}
		}
		// The first moment it is due, searched by the minute.
		due := time.Duration(-1)
		for d := time.Duration(0); d <= 25*time.Hour; d += time.Minute {
			at = cert.NotBefore.Add(d)
			if pinned.RenewalDue() {
				due = d
				break
			}
		}
		if due < 0 {
			t.Error("a pinned key is not due within 25 hours after its certificate began, want 22 to 24 hours")
		} else if due < 22*time.Hour || due > 24*time.Hour {
			t.Errorf("a pinned key is first due %v after its certificate began, want 22 to 24 hours", due)
		}
		ats[due] = true
		at = cert.NotBefore.Add(24 * time.Hour)
		if today.RenewalDue() {
			t.Error("today's form is due a day after its certificate began, before a third of its life")
		}
		// A third of seven days and a minute, counted by hand: 56 hours
		// and a minute (the certificate begins a minute before it is
		// signed).
		at = cert.NotBefore.Add(56*time.Hour + 2*time.Minute)
		if !today.RenewalDue() {
			t.Error("today's form is not due after a third of its life")
		}
		pinned.Close()
		today.Close()
	}
	if len(ats) < 4 {
		t.Errorf("16 certificates were due at %d moments only: no spread", len(ats))
	}
}

// A client whose key the hub pins needs a store that keeps its next key.
func TestAPinnedClientNeedsAStoreForItsNextKey(t *testing.T) {
	ca := newCA(t)
	type onlyIdentity struct{ IdentityStore }
	_, err := New(Config{HubURL: "https://hub.example.test", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: onlyIdentity{&MemoryStore{}}, KeyPinned: true})
	if err == nil {
		t.Error("a pinned client was made over a store that cannot keep its next key")
	}
}

// Two processes of one agent on one directory: the one that renews second
// finds the newer identity the first kept, takes it, and sends nothing. A
// new key made under the certificate it held would reach the hub under
// the previous key, and the hub revokes the binding.
func TestASecondProcessTakesTheIdentityTheFirstRenewed(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	ctx := context.Background()
	c1 := h.pinnedClient(t, ca, st)
	st2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	c2 := h.pinnedClient(t, ca, st2)
	if err := c1.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c2.Renew(ctx); err != nil {
		t.Fatalf("the second process: %v", err)
	}
	if n := len(h.requests()); n != 1 {
		t.Errorf("%d requests reached the hub, want 1: the second process renewed under the certificate before", n)
	}
	if !bytes.Equal(c2.current().Certificate[0], savedCertificate(t, st)) {
		t.Error("the second process does not use the identity the first renewed")
	}
}

// keptByOther stands for another process that keeps its renewal between
// this one's look and its own save: the save finds one kept.
type keptByOther struct {
	*FileStore
	other *Pending
	once  sync.Once
}

func (s *keptByOther) SavePending(ctx context.Context, p *Pending) error {
	s.once.Do(func() {
		if err := s.FileStore.SavePending(ctx, s.other); err != nil {
			panic(err)
		}
	})
	return s.FileStore.SavePending(ctx, p)
}

// A renewal is kept only where none is: when another process kept one
// first, that one is sent, and the one made here is dropped.
func TestARenewalKeptByAnotherProcessIsTheOneSent(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	ctx := context.Background()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	ks := &keptByOther{FileStore: st, other: &Pending{Key: key, Request: csr}}
	c := h.pinnedClient(t, ca, ks)
	if err := c.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	sent := h.requests()
	if len(sent) != 1 || !bytes.Equal(sent[0], csr) {
		t.Fatalf("%d requests, and the one sent is not the renewal the other process kept", len(sent))
	}
	if !bytes.Equal(certKey(t, savedCertificate(t, st)), requestKey(t, csr)) {
		t.Error("the identity kept is not for the other process's key")
	}
}

// The file store never replaces a renewal kept.
func TestTheFileStoreKeepsOneRenewal(t *testing.T) {
	ca := newCA(t)
	st, err := NewFileStore(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var ps []*Pending
	for range 2 {
		key, _, _ := signed(t, ca, "cl-1", nil)
		csr, err := pki.NewAgentCSR(key, "cl-1")
		if err != nil {
			t.Fatal(err)
		}
		ps = append(ps, &Pending{Key: key, Request: csr})
	}
	if err := st.SavePending(ctx, ps[0]); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePending(ctx, ps[1]); !errors.Is(err, ErrPendingExists) {
		t.Errorf("a second renewal kept: %v, want ErrPendingExists", err)
	}
	got, err := st.LoadPending(ctx)
	if err != nil || got == nil || !bytes.Equal(got.Request, ps[0].Request) {
		t.Errorf("the renewal kept is not the first: %v", err)
	}
}

// What a process that ended in a save left is swept at the next start: the
// store's own temporary files, by their exact names, and nothing else.
func TestTheFileStoreSweepsItsOwnLeftoversOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ours := []string{".link-identity-123456", ".link-renewal-9"}
	others := []string{".link-identity-", ".link-identity-12a", ".link-renewal-1.pem", "link-identity-123", "x.link-renewal-1", "notes"}
	for _, n := range append(append([]string{}, ours...), others...) {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, ".link-renewal-77"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileStore(dir); err != nil {
		t.Fatal(err)
	}
	for _, n := range ours {
		if _, err := os.Lstat(filepath.Join(dir, n)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was left: %v", n, err)
		}
	}
	for _, n := range append(others, ".link-renewal-77") {
		if _, err := os.Lstat(filepath.Join(dir, n)); err != nil {
			t.Errorf("%s, not the store's, was removed: %v", n, err)
		}
	}
}

// failingSave fails the identity's saves while fail is set.
type failingSave struct {
	*FileStore
	fail bool
}

func (s *failingSave) Save(ctx context.Context, id *Identity) error {
	if s.fail {
		return errors.New("no room")
	}
	return s.FileStore.Save(ctx, id)
}

// An answer that could not be kept leaves the renewal kept: the next try
// sends the same request, and the hub answers it again.
func TestARenewalWhoseAnswerCouldNotBeKeptIsSentAgain(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	before := savedCertificate(t, st)
	fs := &failingSave{FileStore: st, fail: true}
	c := h.pinnedClient(t, ca, fs)
	ctx := context.Background()
	if err := c.Renew(ctx); err == nil {
		t.Fatal("a renewal whose answer could not be kept succeeded")
	}
	if !bytes.Equal(savedCertificate(t, st), before) {
		t.Error("the identity changed")
	}
	if !bytes.Equal(c.current().Certificate[0], before) {
		t.Error("the process uses an identity it could not keep")
	}
	if p, err := st.LoadPending(ctx); err != nil || p == nil {
		t.Fatalf("the renewal is not kept after its answer could not be: %v", err)
	}
	fs.fail = false
	if err := c.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	sent := h.requests()
	if len(sent) != 2 || !bytes.Equal(sent[1], sent[0]) {
		t.Fatalf("%d requests; the second is not the first sent again", len(sent))
	}
}

// A renewal kept is sent only once the directory that holds it is synced:
// one whose own save could not be synced, found by the next try, waits.
func TestARenewalKeptIsNotSentBeforeItsDirectoryIsSynced(t *testing.T) {
	realSync := syncDir
	t.Cleanup(func() { syncDir = realSync })
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	ctx := context.Background()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePending(ctx, &Pending{Key: key, Request: csr}); err != nil {
		t.Fatal(err)
	}
	c := h.pinnedClient(t, ca, st)
	syncDir = func(string) error { return errors.New("no sync") }
	if err := c.Renew(ctx); err == nil {
		t.Fatal("a renewal kept was sent while its directory could not be synced")
	}
	syncDir = realSync
	if n := len(h.requests()); n != 0 {
		t.Errorf("%d requests reached the hub", n)
	}
	if p, err := st.LoadPending(ctx); err != nil || p == nil || !bytes.Equal(p.Request, csr) {
		t.Errorf("the renewal kept changed: %v", err)
	}
}

// The file of the next key is synced before its request is sent.
func TestTheNextKeyIsSyncedBeforeItIsSent(t *testing.T) {
	realFile := syncFile
	t.Cleanup(func() { syncFile = realFile })
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	c := h.pinnedClient(t, ca, st)
	synced := -1
	syncFile = func(f *os.File) error {
		if strings.HasPrefix(filepath.Base(f.Name()), strings.TrimSuffix(renewalTemp, "*")) && synced < 0 {
			synced = len(h.requests())
		}
		return realFile(f)
	}
	if err := c.Renew(context.Background()); err != nil {
		t.Fatal(err)
	}
	switch {
	case synced < 0:
		t.Error("the file of the next key was never synced")
	case synced > 0:
		t.Errorf("the file of the next key was synced after %d requests were sent", synced)
	}
}

func (h *renewHub) shownCerts() [][]byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([][]byte(nil), h.shown...)
}

// laterSecond waits until the clock is in the next second: a certificate
// signed after it begins later, as X.509 counts.
func laterSecond() {
	now := time.Now()
	time.Sleep(now.Truncate(time.Second).Add(time.Second).Sub(now) + 10*time.Millisecond)
}

// An identity in the directory older than the one held is never taken: the
// renewal is made under the one held.
func TestAnOlderStoredIdentityIsNotTaken(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	ctx := context.Background()
	old, err := st.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := h.pinnedClient(t, ca, st)
	laterSecond()
	if err := c.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	held := c.current().Certificate[0]
	// The directory put back to the identity before.
	if err := st.Save(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := c.RenewRefused(ctx); err != nil {
		t.Fatal(err)
	}
	shown := h.shownCerts()
	if len(shown) != 2 || !bytes.Equal(shown[1], held) {
		t.Errorf("%d renewals; the second did not come under the identity held", len(shown))
	}
}

// otherSaves stands for another process of the agent that keeps its
// renewed identity just after this one kept its own next key.
type otherSaves struct {
	*FileStore
	renewed *Identity
	once    sync.Once
}

func (s *otherSaves) SavePending(ctx context.Context, p *Pending) error {
	err := s.FileStore.SavePending(ctx, p)
	s.once.Do(func() {
		if err := s.FileStore.Save(ctx, s.renewed); err != nil {
			panic(err)
		}
	})
	return err
}

// The next key kept just after another process kept its renewed identity
// is not sent under the key that identity replaced: it is removed unsent,
// and the identity is taken.
func TestANextKeyKeptAfterAnotherProcessRenewedIsNotSent(t *testing.T) {
	ca := newCA(t)
	dir := filepath.Join(t.TempDir(), "state")
	h, st := newRenewHub(t, ca, dir)
	ctx := context.Background()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.SignAgent(csr, h.id)
	if err != nil {
		t.Fatal(err)
	}
	other := &otherSaves{FileStore: st, renewed: &Identity{Key: key, Certificate: der}}
	c := h.pinnedClient(t, ca, other)
	if err := c.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(h.requests()); n != 0 {
		t.Errorf("%d requests reached the hub, want none", n)
	}
	if p, err := st.LoadPending(ctx); err != nil || p != nil {
		t.Errorf("the next key is still kept: %v", err)
	}
	if !bytes.Equal(c.current().Certificate[0], der) {
		t.Error("the identity the other process kept was not taken")
	}
}

// After a refusal of its certificate, a pinned client renews once, due or
// not, under the identity it holds; a newer one in its directory is taken
// instead and nothing is sent; a client whose key the hub does not pin
// sends nothing.
func TestARenewalAfterARefusal(t *testing.T) {
	ctx := context.Background()
	t.Run("under the identity held", func(t *testing.T) {
		ca := newCA(t)
		h, st := newRenewHub(t, ca, filepath.Join(t.TempDir(), "state"))
		c := h.pinnedClient(t, ca, st)
		held := c.current().Certificate[0]
		if c.RenewalDue() {
			t.Fatal("due at once")
		}
		if err := c.RenewRefused(ctx); err != nil {
			t.Fatal(err)
		}
		if shown := h.shownCerts(); len(shown) != 1 || !bytes.Equal(shown[0], held) {
			t.Errorf("%d renewals, want one under the identity held", len(shown))
		}
	})
	t.Run("a newer identity in the directory", func(t *testing.T) {
		ca := newCA(t)
		dir := filepath.Join(t.TempDir(), "state")
		h, st := newRenewHub(t, ca, dir)
		c := h.pinnedClient(t, ca, st)
		st2, err := NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		other := h.pinnedClient(t, ca, st2)
		laterSecond()
		if err := other.RenewRefused(ctx); err != nil {
			t.Fatal(err)
		}
		if err := c.RenewRefused(ctx); err != nil {
			t.Fatal(err)
		}
		if n := len(h.requests()); n != 1 {
			t.Errorf("%d requests, want the other process's one", n)
		}
		if !bytes.Equal(c.current().Certificate[0], savedCertificate(t, st)) {
			t.Error("the newer identity was not taken")
		}
	})
	t.Run("a key the hub does not pin", func(t *testing.T) {
		ca := newCA(t)
		key, der, _ := signed(t, ca, "cl-1", nil)
		mem := &MemoryStore{}
		if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
			t.Fatal(err)
		}
		c, err := New(Config{HubURL: "https://127.0.0.1:1", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		if ok, err := c.Load(ctx); err != nil || !ok {
			t.Fatal(err)
		}
		if err := c.RenewRefused(ctx); !errors.Is(err, ErrCertificate) {
			t.Errorf("%v, want ErrCertificate", err)
		}
		if !bytes.Equal(c.current().Certificate[0], der) {
			t.Error("the identity changed")
		}
	})
}
