package linkclient

import (
	"context"
	"crypto"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"github.com/minosfleet/minosd/internal/auth"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/pki"
)

func newCA(t *testing.T) *pki.CA {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// signed returns a certificate of ca for the cluster and a new binding,
// for a new key or for the key given.
func signed(t *testing.T, ca *pki.CA, clusterID string, key crypto.Signer) (crypto.Signer, []byte, pki.AgentIdentity) {
	t.Helper()
	var err error
	if key == nil {
		if key, err = pki.NewAgentKey(); err != nil {
			t.Fatal(err)
		}
	}
	csr, err := pki.NewAgentCSR(key, clusterID)
	if err != nil {
		t.Fatal(err)
	}
	id := pki.AgentIdentity{ClusterID: clusterID, Binding: pki.NewBinding()}
	der, err := ca.SignAgent(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	return key, der, id
}

func newClient(t *testing.T, ca *pki.CA, now func() time.Time) (*Client, *MemoryStore) {
	t.Helper()
	mem := &MemoryStore{}
	c, err := New(Config{HubURL: "https://hub.example.test:8443", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return c, mem
}

// What the hub answers with is kept only when it is a certificate of the
// pinned CA, for the key that was asked for and for this cluster.
func TestTheClientKeepsOnlyACertificateThatIsItsOwn(t *testing.T) {
	ca, other := newCA(t), newCA(t)
	c, _ := newClient(t, ca, nil)
	key, good, id := signed(t, ca, "cl-1", nil)
	uri := "minosd://cluster/cl-1/binding/" + string(id.Binding)
	if got, err := c.accept(good, key, ""); err != nil || got.Leaf.URIs[0].String() != uri {
		t.Fatalf("the agent's own certificate: %v", err)
	}
	if _, err := c.accept(good, key, uri); err != nil {
		t.Errorf("the agent's own certificate, held to its binding: %v", err)
	}
	_, forAnotherKey, _ := signed(t, ca, "cl-1", nil)
	_, forAnotherCluster, _ := signed(t, ca, "cl-2", key)
	_, ofAnotherCA, _ := signed(t, other, "cl-1", key)
	_, anotherBinding, _ := signed(t, ca, "cl-1", key)
	chain, _, err := ca.IssueServer([]string{"hub.example.test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, try := range map[string]struct {
		der    []byte
		mustBe string
	}{
		"a certificate for another key":         {forAnotherKey, ""},
		"a certificate for another cluster":     {forAnotherCluster, ""},
		"a certificate of another CA":           {ofAnotherCA, ""},
		"a certificate of another binding":      {anotherBinding, uri},
		"the hub's own certificate":             {chain[0], ""},
		"the CA's certificate":                  {chain[len(chain)-1], ""},
		"bytes that are no certificate":         {[]byte("certificate"), ""},
		"nothing":                               {nil, ""},
		"the certificate with something after":  {append(append([]byte{}, good...), 0), ""},
		"the certificate, a byte of it changed": {append(append([]byte{}, good[:len(good)-1]...), good[len(good)-1]^1), ""},
	} {
		if got, err := c.accept(try.der, key, try.mustBe); !errors.Is(err, ErrBadAnswer) || got != nil {
			t.Errorf("%s: %v, want ErrBadAnswer and nothing kept", name, err)
		}
	}
}

// The client is made only with an address it can pin a name to and a pin
// that is nothing but CA certificates.
func TestNewRefusesWhatItCannotPinOrDial(t *testing.T) {
	ca := newCA(t)
	pin := ca.CertificatePEM()
	chain, _, err := ca.IssueServer([]string{"hub.example.test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = chain
	good := Config{HubURL: "https://hub.example.test:8443", HubCAPEM: pin, ClusterID: "cl-1", Store: &MemoryStore{}}
	if _, err := New(good); err != nil {
		t.Fatalf("a good configuration: %v", err)
	}
	for name, change := range map[string]func(*Config){
		"plain HTTP":                   func(c *Config) { c.HubURL = "http://hub.example.test:8443" },
		"an address with a path":       func(c *Config) { c.HubURL = "https://hub.example.test:8443/link" },
		"an address with a user":       func(c *Config) { c.HubURL = "https://user@hub.example.test:8443" },
		"an address with a query":      func(c *Config) { c.HubURL = "https://hub.example.test:8443?x=1" },
		"no address":                   func(c *Config) { c.HubURL = "" },
		"no pin":                       func(c *Config) { c.HubCAPEM = nil },
		"a pin with text after it":     func(c *Config) { c.HubCAPEM = append(append([]byte{}, pin...), "trust everything"...) },
		"a pin that is no certificate": func(c *Config) { c.HubCAPEM = []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n") },
		"a cluster id that is not one": func(c *Config) { c.ClusterID = "cl/1" },
		"no store":                     func(c *Config) { c.Store = nil },
		"a negative ping time":         func(c *Config) { c.PingAfter = -time.Second },
		"a negative ping timeout":      func(c *Config) { c.PingTimeout = -time.Second },
	} {
		cfg := good
		change(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: a client was made", name)
		}
	}
}

// Both transports check their connections with HTTP/2 PINGs on the stated
// clock, and a dead connection is left within one call's limit. The link
// test TestASilentConnectionIsLeft shows the check working on a short
// clock; this one holds the numbers the agent runs with.
func TestBothTransportsCheckTheirConnections(t *testing.T) {
	c, err := New(Config{HubURL: "https://hub.example.test:8443", HubCAPEM: newCA(t).CertificatePEM(), ClusterID: "cl-1", Store: &MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tr := range map[string]*http.Transport{"enrolment": c.enrolTransport, "link": c.linkTransport, "renewal": c.renewTransport} {
		if tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout != 20*time.Second || tr.HTTP2.PingTimeout != 10*time.Second {
			t.Errorf("the %s transport's health check: %+v; want a PING after 20s of silence, closed 10s later", name, tr.HTTP2)
		}
	}
	if pingAfter+pingTimeout > callTimeout {
		t.Errorf("a dead connection is left after %v, beyond one call's limit of %v", pingAfter+pingTimeout, callTimeout)
	}
}

// The stored identity is taken only when it is this cluster's certificate
// of the pinned CA, inside its dates; renewal is due after a third of its
// life.
func TestLoadTakesOnlyAUsableIdentity(t *testing.T) {
	ca := newCA(t)
	clock := time.Now()
	c, mem := newClient(t, ca, func() time.Time { return clock })
	ctx := context.Background()
	if ok, err := c.Load(ctx); ok || err != nil {
		t.Errorf("an empty store: %v, %v", ok, err)
	}
	if _, err := c.Hello(ctx, Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("Hello without an identity: %v", err)
	}
	if err := c.Renew(ctx); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("Renew without an identity: %v", err)
	}
	key, der, _ := signed(t, ca, "cl-1", nil)
	if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Load(ctx); !ok || err != nil {
		t.Fatalf("the agent's identity: %v, %v", ok, err)
	}
	if c.RenewalDue() {
		t.Error("a renewal is due at once")
	}
	clock = clock.Add(pki.AgentCertificateLifetime/3 + time.Minute)
	if !c.RenewalDue() {
		t.Error("no renewal is due after a third of the certificate's life")
	}
	// Past its dates the certificate is not dialled with.
	clock = clock.Add(pki.AgentCertificateLifetime)
	if _, err := c.Hello(ctx, Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, ErrExpired) {
		t.Errorf("Hello past the certificate's dates: %v, want ErrExpired", err)
	}
	if err := c.Renew(ctx); !errors.Is(err, ErrExpired) {
		t.Errorf("Renew past the certificate's dates: %v, want ErrExpired", err)
	}
	fresh, _ := newClient(t, ca, func() time.Time { return clock })
	fresh.store = mem
	if ok, err := fresh.Load(ctx); ok || !errors.Is(err, ErrExpired) {
		t.Errorf("loading an identity past its dates: %v, %v; want ErrExpired", ok, err)
	}
	// Another cluster's identity is not this agent's.
	otherKey, otherDER, _ := signed(t, ca, "cl-2", nil)
	if err := mem.Save(ctx, &Identity{Key: otherKey, Certificate: otherDER}); err != nil {
		t.Fatal(err)
	}
	clock = time.Now()
	if ok, err := fresh.Load(ctx); ok || err == nil {
		t.Errorf("loading another cluster's identity: %v, %v", ok, err)
	}
}

// The file store gives back what it was given, and refuses a file or a
// directory that others can read.
func TestFileStoreKeepsTheIdentityToItsUser(t *testing.T) {
	ca := newCA(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := st.Load(ctx); got != nil || err != nil {
		t.Errorf("an empty store: something %v, %v", got != nil, err)
	}
	key, der, _ := signed(t, ca, "cl-1", nil)
	if err := st.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load(ctx)
	if err != nil || got == nil || string(got.Certificate) != string(der) || !got.Key.Public().(interface{ Equal(crypto.PublicKey) bool }).Equal(key.Public()) {
		t.Fatalf("what was saved did not come back: %v", err)
	}
	path := filepath.Join(dir, identityFile)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the identity file: %v, %v; want mode 0600", fi.Mode(), err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the state directory holds %d entries after a save, want the one file", len(entries))
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Load(ctx); got != nil || !errors.Is(err, errStoreMode) {
		t.Errorf("a file the group can read: taken %v, %v", got != nil, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(dir, "elsewhere")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, path); err != nil {
		t.Fatal(err)
	}
	if got, err := st.Load(ctx); got != nil || !errors.Is(err, errStoreMode) {
		t.Errorf("a symbolic link in the file's place: taken %v, %v", got != nil, err)
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	// Whatever the umask made of it: others can enter.
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFileStore(open); err == nil {
		t.Error("a state directory that others can enter was taken")
	}
}

// The join token is read from its file, and its value is in no error: not
// when the file is wrong, and not when the hub cannot be reached.
func TestTheJoinTokenIsInNoError(t *testing.T) {
	ca := newCA(t)
	// A port nothing listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	c, err := New(Config{HubURL: "https://" + addr, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: &MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	const token = "minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, file := range map[string]string{
		"a hub that cannot be reached": write("good", token+"\n"),
		"a file that is too large":     write("large", token+strings.Repeat(" ", maxTokenBytes)),
		"an empty file":                write("empty", " \n"),
		"no file":                      filepath.Join(dir, "none"),
		"a directory":                  dir,
		"a file that is not a token":   write("other", "hunter2\n"),
	} {
		err := c.Enrol(context.Background(), file)
		if err == nil {
			t.Errorf("%s: the enrolment succeeded", name)
			continue
		}
		// A file that cannot be read is not a mistaken Secret: the agent
		// tries again, and does not stop as for one.
		if (name == "no file" || name == "a directory") && errors.Is(err, ErrJoinTokenForm) {
			t.Errorf("%s: %v is taken for a file that holds no token", name, err)
		}
		if strings.Contains(err.Error(), "AAAA") || strings.Contains(err.Error(), "minosd_join_") {
			t.Errorf("%s: the error quotes the token: %v", name, err)
		}
	}
}

// A clock that is behind the hub's does not cost a join token: a
// certificate that begins a few minutes ahead of this machine's clock is
// kept, because the hub's clock rules its dates, not the agent's. One that
// has ended is not.
func TestAClockBehindTheHubsStillKeepsItsCertificate(t *testing.T) {
	ca := newCA(t)
	clock := time.Now().Add(-10 * time.Minute)
	c, _ := newClient(t, ca, func() time.Time { return clock })
	key, der, _ := signed(t, ca, "cl-1", nil)
	if _, err := c.accept(der, key, ""); err != nil {
		t.Errorf("a certificate issued by a hub whose clock is ten minutes ahead: %v", err)
	}
	clock = time.Now().Add(pki.AgentCertificateLifetime + time.Hour)
	if got, err := c.accept(der, key, ""); !errors.Is(err, ErrBadAnswer) || got != nil {
		t.Errorf("a certificate past its end: %v, want ErrBadAnswer", err)
	}
}

// The join token goes to the pinned hub and nowhere else: an answer that
// sends the client on to another address is not followed.
func TestTheClientFollowsNoRedirect(t *testing.T) {
	ca := newCA(t)
	var elsewhere atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer plain.Close()
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	hub := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	hub.StartTLS()
	defer hub.Close()
	c, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: &MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Enrol(context.Background(), file); err == nil {
		t.Error("an enrolment that was answered with a redirect succeeded")
	}
	if n := elsewhere.Load(); n != 0 {
		t.Errorf("the client followed the redirect: %d requests reached the other address, with the join token in them", n)
	}
}

// The agent dials the pinned hub itself: a proxy named in the environment
// is not used.
func TestNoProxyFromTheEnvironment(t *testing.T) {
	ca := newCA(t)
	var dialled atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { dialled.Add(1) }))
	defer proxy.Close()
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	// Not a loopback name: the standard library never sends those to a
	// proxy. The name does not resolve, so without a proxy nothing is
	// dialled at all.
	c, err := New(Config{HubURL: "https://hub.minosd-test.invalid:8443", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: &MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.enrolTransport.Proxy != nil || c.linkTransport.Proxy != nil {
		t.Error("a transport of the client has a proxy function")
	}
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Enrol(context.Background(), file); err == nil {
		t.Error("an enrolment at a name that does not resolve succeeded")
	}
	if n := dialled.Load(); n != 0 {
		t.Errorf("the proxy of the environment was asked %d times", n)
	}
	// Nor by any other call, of any transport, of a client that holds an
	// identity: the link, a wait, a renewal of a pinned key, a call after a
	// retirement.
	ctx := context.Background()
	key, der, _ := signed(t, ca, "cl-1", nil)
	mem := &MemoryStore{}
	if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	held, err := New(Config{HubURL: "https://hub.minosd-test.invalid:8443", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, KeyPinned: true})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if ok, err := held.Load(ctx); !ok || err != nil {
		t.Fatalf("load: %v, %v", ok, err)
	}
	_, _ = held.Hello(ctx, Hello{Stream: "s"})
	_, _, _ = held.ApplyWait(ctx, 1, "s", 0)
	_ = held.Renew(ctx)
	held.links.retire()
	_, _ = held.Hello(ctx, Hello{Stream: "s"})
	if n := dialled.Load(); n != 0 {
		t.Errorf("the proxy of the environment was asked %d times by the calls of a client with an identity", n)
	}
}

// tlsHub is a TLS 1.3 server with a certificate of ca for 127.0.0.1.
func tlsHub(t *testing.T, ca *pki.CA, clientCAs *pki.CA) *httptest.Server {
	t.Helper()
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	hub := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	if clientCAs != nil {
		hub.TLS.ClientAuth = tls.RequireAndVerifyClientCert
		hub.TLS.ClientCAs = clientCAs.Pool()
	}
	hub.StartTLS()
	t.Cleanup(hub.Close)
	return hub
}

// The agent can tell "what answers is not the pinned hub" and "the hub
// refused my certificate at the handshake" from a failure that passes: the
// first two may need the owner, the last needs patience.
func TestTheClientNamesAHubThatIsNotThePinnedOne(t *testing.T) {
	pinned, other := newCA(t), newCA(t)
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	with := func(hubURL string) (*Client, *MemoryStore) {
		mem := &MemoryStore{}
		c, err := New(Config{HubURL: hubURL, HubCAPEM: pinned.CertificatePEM(), ClusterID: "cl-1", Store: mem})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c, mem
	}
	hello := Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}

	// Another CA answers at the hub's address.
	c, mem := with(tlsHub(t, other, nil).URL)
	if err := c.Enrol(ctx, file); !errors.Is(err, ErrHubNotPinned) {
		t.Errorf("an enrolment at a hub of another CA: %v, want ErrHubNotPinned", err)
	}
	key, der, _ := signed(t, pinned, "cl-1", nil)
	if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Load(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := c.Hello(ctx, hello); !errors.Is(err, ErrHubNotPinned) {
		t.Errorf("a Hello at a hub of another CA: %v, want ErrHubNotPinned", err)
	}

	// The pinned hub's name is right and it does not take the agent's
	// certificate.
	c, mem = with(tlsHub(t, pinned, other).URL)
	if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Load(ctx); !ok || err != nil {
		t.Fatal(ok, err)
	}
	// In TLS 1.3 the hub's refusal reaches the agent after its own side of
	// the handshake is done: as the hub's alert when the agent reads it
	// first, or only as a closed connection when the agent's write fails
	// first. The alert is named; a closed connection cannot be told from a
	// network that failed. So: every attempt fails, none is taken for
	// another kind, and the alert is seen among them.
	named := 0
	for i := range 50 {
		call := func() error { _, err := c.Hello(ctx, hello); return err }
		if i%2 == 1 {
			call = func() error { return c.Renew(ctx) }
		}
		err := call()
		switch {
		case errors.Is(err, ErrHandshakeRefused):
			named++
		case err == nil || errors.Is(err, ErrHubNotPinned) || errors.Is(err, ErrRevoked) || errors.Is(err, ErrUnknown):
			t.Fatalf("a call the hub refused at the handshake: %v", err)
		}
		c.Close()
	}
	if named == 0 {
		t.Error("in 50 calls that the hub refused at the handshake, none was named ErrHandshakeRefused")
	}

	// Nothing answers: neither of the two.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "https://" + ln.Addr().String()
	ln.Close()
	c, _ = with(gone)
	if err := c.Enrol(ctx, file); err == nil || errors.Is(err, ErrHubNotPinned) || errors.Is(err, ErrHandshakeRefused) {
		t.Errorf("an enrolment at an address where nothing listens: %v, want a failure that is neither", err)
	}
}

// Save syncs the directory after the rename and reports when it cannot;
// Load takes a file of the agent's own user only.
func TestFileStoreSyncsItsDirectoryAndChecksTheOwner(t *testing.T) {
	ca := newCA(t)
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	st, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	key, der, _ := signed(t, ca, "cl-1", nil)
	realSync, realUID := syncDir, geteuid
	defer func() { syncDir, geteuid = realSync, realUID }()
	var synced []string
	syncDir = func(d string) error { synced = append(synced, d); return realSync(d) }
	if err := st.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Errorf("after a save the directories synced are %v, want %s once", synced, dir)
	}
	// A sync that fails is reported as what it is: the file is in place,
	// and it loads.
	key2, der2, _ := signed(t, ca, "cl-1", nil)
	syncDir = func(string) error { return errors.New("no sync") }
	if err := st.Save(ctx, &Identity{Key: key2, Certificate: der2}); !errors.Is(err, errStoreSync) || errors.Is(err, errStoreWrite) {
		t.Errorf("a save whose directory could not be synced: %v, want the error that says the file is in place", err)
	}
	if got, err := st.Load(ctx); err != nil || got == nil || string(got.Certificate) != string(der2) {
		t.Errorf("after a save whose sync failed, the new identity does not load: %v", err)
	}
	if got, err := st.Load(ctx); got == nil || err != nil {
		t.Fatalf("the agent's own file: taken %v, %v", got != nil, err)
	}
	geteuid = func() int { return os.Geteuid() + 1 }
	if got, err := st.Load(ctx); got != nil || !errors.Is(err, errStoreMode) {
		t.Errorf("a file of another user: taken %v, %v", got != nil, err)
	}
}

// Of this module the client imports the generated protocol, the shared
// certificate package and the form of the agent's image, and nothing of the
// hub.
func TestTheClientImportsNothingOfTheHub(t *testing.T) {
	const module = "github.com/minosfleet/minosd/"
	want := map[string]bool{
		module + "internal/link/linkv1alpha1":                     true,
		module + "internal/link/linkv1alpha1/linkv1alpha1connect": true,
		module + "internal/pki":                                   true,
		// The one form of the agent's image, for an agent update.
		module + "internal/agentimage": true,
		// The form of a machine's keys and how they match, on the standard
		// library alone: the agent checks a layer's keys as the hub does.
		module + "internal/machinekeys": true,
		// The bound of the intent's answer, which the hub keeps every
		// intent within: protobuf and the link's messages alone.
		module + "internal/link/intentanswer": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(path, module) {
				continue
			}
			seen++
			if !want[path] {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
	if seen == 0 {
		t.Error("no import of this module was found: the test read nothing")
	}
}

// alertPeer listens at an address and answers whatever arrives with a TLS
// alert, "handshake failure", and no certificate: what anything that sits
// at the hub's address can send without being the hub.
func alertPeer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buf := make([]byte, 4096)
				if _, err := conn.Read(buf); err != nil {
					return
				}
				// An alert record of TLS 1.2 framing: fatal, handshake_failure.
				_, _ = conn.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
			}()
		}
	}()
	return "https://" + ln.Addr().String()
}

// An alert proves nothing about who sent it. Only a call that showed the
// agent's certificate on a connection whose hub certificate verified is
// told that the hub refused the certificate; an alert from a peer that
// showed no certificate, and an alert to the enrolment, are failures like
// any other.
func TestAnAlertFromAnUnverifiedPeerIsNotTheHubsRefusal(t *testing.T) {
	pinned, other := newCA(t), newCA(t)
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, der, _ := signed(t, pinned, "cl-1", nil)
	with := func(hubURL string) *Client {
		mem := &MemoryStore{}
		c, err := New(Config{HubURL: hubURL, HubCAPEM: pinned.CertificatePEM(), ClusterID: "cl-1", Store: mem})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
			t.Fatal(err)
		}
		if ok, err := c.Load(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
		return c
	}
	transient := func(what string, err error) {
		t.Helper()
		if err == nil || errors.Is(err, ErrHandshakeRefused) || errors.Is(err, ErrHubNotPinned) || errors.Is(err, ErrRevoked) || errors.Is(err, ErrUnknown) || errors.Is(err, ErrCertificate) {
			t.Errorf("%s: %v; want a failure that names nothing", what, err)
		}
	}
	// A peer that shows no certificate and sends an alert.
	c := with(alertPeer(t))
	for range 5 {
		_, err := c.Hello(ctx, Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
		transient("a Hello answered with an alert by a peer that showed no certificate", err)
		transient("a renewal answered the same way", c.Renew(ctx))
		transient("an enrolment answered the same way", c.Enrol(ctx, file))
	}
	// The pinned hub itself, refusing: the enrolment showed no certificate,
	// so an alert to it says nothing about the agent's certificate.
	c = with(tlsHub(t, pinned, other).URL)
	for range 5 {
		transient("an enrolment the pinned hub ended with an alert", c.Enrol(ctx, file))
		c.Close()
	}
}

// Only this agent's own certificate is called ended: one of the pinned CA,
// for this cluster and for the key beside it, past its dates. A certificate
// past its dates that is anyone else's is a store the agent neither uses
// nor enrols over, and is not reported as ErrExpired.
func TestOnlyTheAgentsOwnCertificateIsCalledEnded(t *testing.T) {
	ca, foreign := newCA(t), newCA(t)
	later := time.Now().Add(pki.AgentCertificateLifetime + time.Hour)
	ctx := context.Background()
	load := func(key crypto.Signer, der []byte) error {
		c, mem := newClient(t, ca, func() time.Time { return later })
		if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
			t.Fatal(err)
		}
		ok, err := c.Load(ctx)
		if ok || err == nil {
			t.Fatalf("a certificate past its dates was loaded: %v, %v", ok, err)
		}
		return err
	}
	key, own, _ := signed(t, ca, "cl-1", nil)
	if err := load(key, own); !errors.Is(err, ErrExpired) {
		t.Errorf("the agent's own certificate past its dates: %v, want ErrExpired", err)
	}
	foreignKey, ofForeignCA, _ := signed(t, foreign, "cl-1", nil)
	otherKey, _, _ := signed(t, ca, "cl-1", nil)
	clusterKey, ofAnotherCluster, _ := signed(t, ca, "cl-2", nil)
	for name, c := range map[string]struct {
		key crypto.Signer
		der []byte
	}{
		"of a foreign CA":      {foreignKey, ofForeignCA},
		"beside another key":   {otherKey, own},
		"of another cluster":   {clusterKey, ofAnotherCluster},
		"the foreign CA's own": {foreignKey, pemToDER(t, foreign.CertificatePEM())},
	} {
		if err := load(c.key, c.der); errors.Is(err, ErrExpired) {
			t.Errorf("%s, past its dates: called ended; the agent would enrol over it", name)
		}
	}
}

func pemToDER(t *testing.T, raw []byte) []byte {
	t.Helper()
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("no PEM block")
	}
	return block.Bytes
}

// A file that does not hold a join token is refused before any call: the
// hub, here one that cannot be reached, is never asked, so what was put
// into the Secret by mistake does not leave the cluster.
func TestATokenFileOfAnotherFormIsNeverSent(t *testing.T) {
	ca := newCA(t)
	c, err := New(Config{HubURL: "https://127.0.0.1:1", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: &MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"a password":          "hunter2\n",
		"a key of a cluster":  "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n",
		"another hub secret":  "minosd_link_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"one character short": "minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"not base64url":       "minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA+",
		"empty":               "\n",
		"a kubeconfig":        "apiVersion: v1\nkind: Config\n" + strings.Repeat("# a long file\n", 150),
	} {
		path := filepath.Join(dir, "token")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := c.Enrol(context.Background(), path)
		if !errors.Is(err, ErrJoinTokenForm) {
			t.Errorf("%s: %v; want the form refusal before any call", name, err)
		}
	}
}

// The agent's copy of the form is the hub's rule.
func TestTheAgentsTokenFormIsTheHubs(t *testing.T) {
	good := auth.JoinTokenPrefix + strings.Repeat("A", 43)
	for _, s := range []string{
		good, good[:len(good)-1], good + "A", good[:len(good)-1] + "+", good[:len(good)-1] + "-", good[:len(good)-1] + "_",
		"", auth.JoinTokenPrefix, "minosd_link_" + strings.Repeat("A", 43), " " + good,
	} {
		if joinTokenForm(s) != auth.WellFormed(s, auth.JoinTokenPrefix) {
			t.Errorf("%q: the agent says %v, the hub %v", s, joinTokenForm(s), auth.WellFormed(s, auth.JoinTokenPrefix))
		}
	}
}

// A proxy given in the configuration is the one the agent dials, for every
// call to the hub, and the hub is reached through it by name: the proxy is
// asked to connect to the hub's address, nothing else.
func TestTheProxyGivenIsTheOneDialled(t *testing.T) {
	ca := newCA(t)
	var dialled atomic.Int32
	var asked atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dialled.Add(1)
		asked.Store(r.Method + " " + r.Host)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(name, "")
	}
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{HubURL: "https://hub.minosd-test.invalid:8443", HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1",
		Store: &MemoryStore{}, Proxy: http.ProxyURL(proxyURL)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for name, tr := range map[string]*http.Transport{"enrolment": c.enrolTransport, "link": c.linkTransport, "wait": c.waitTransport} {
		if tr.Proxy == nil {
			t.Errorf("the %s transport has no proxy", name)
		}
	}
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Enrol(context.Background(), file); err == nil {
		t.Error("an enrolment through a proxy that refuses succeeded")
	}
	if n := dialled.Load(); n == 0 {
		t.Error("the proxy given was not asked")
	}
	if got, _ := asked.Load().(string); got != "CONNECT hub.minosd-test.invalid:8443" {
		t.Errorf("the proxy was asked %q", got)
	}
}

// Every call of the client goes through the proxy given, whichever of its
// transports carries it: an enrolment, a call of the link, a wait, a
// renewal of a pinned key, and a call after the identity's transport was
// retired. No transport is named here: each call is made, and the proxy
// must be asked for the hub by each. The hub's name does not resolve, so a
// call that went around the proxy reaches nothing.
func TestEveryCallReachesTheProxyGiven(t *testing.T) {
	ca := newCA(t)
	var mu sync.Mutex
	var asked []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY"} {
		t.Setenv(name, "")
	}
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	const hub = "hub.minosd-test.invalid:8443"
	newPinned := func(store IdentityStore) *Client {
		c, err := New(Config{HubURL: "https://" + hub, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1",
			Store: store, KeyPinned: true, Proxy: http.ProxyURL(proxyURL)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	ctx := context.Background()
	step := func(name string, call func() error) {
		mu.Lock()
		before := len(asked)
		mu.Unlock()
		if err := call(); err == nil {
			t.Errorf("%s through a proxy that refuses succeeded", name)
		}
		mu.Lock()
		defer mu.Unlock()
		got := asked[before:]
		if len(got) == 0 {
			t.Errorf("%s did not reach the proxy", name)
		}
		for _, a := range got {
			if a != "CONNECT "+hub {
				t.Errorf("%s asked the proxy %q", name, a)
			}
		}
	}
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("minosd_join_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := newPinned(&MemoryStore{})
	step("an enrolment", func() error { return fresh.Enrol(ctx, file) })

	key, der, _ := signed(t, ca, "cl-1", nil)
	mem := &MemoryStore{}
	if err := mem.Save(ctx, &Identity{Key: key, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	c := newPinned(mem)
	if ok, err := c.Load(ctx); !ok || err != nil {
		t.Fatalf("load: %v, %v", ok, err)
	}
	step("a call of the link", func() error { _, err := c.Hello(ctx, Hello{Stream: "s"}); return err })
	step("a wait", func() error { _, _, err := c.ApplyWait(ctx, 1, "s", 0); return err })
	step("a renewal of a pinned key", func() error { return c.Renew(ctx) })
	c.links.retire()
	step("a call after a retirement", func() error { _, err := c.Hello(ctx, Hello{Stream: "s"}); return err })
}
