package readyz

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

// testToken is a made-up token: the test server only compares it.
const testToken = "test-token-not-a-credential"

// body is what the test server sends: none of it may come back.
const body = "[-]etcd failed: reason withheld\nbody-marker-7f3a"

// server is a TLS server on 127.0.0.1 that answers /readyz with code and
// body, recording the Authorization header and the paths asked.
type server struct {
	*httptest.Server
	mu    sync.Mutex
	auth  []string
	paths []string
	code  int
}

func newServer(t *testing.T, code int) *server {
	t.Helper()
	s := &server{code: code}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.paths = append(s.paths, r.URL.Path)
		code := s.code
		s.mu.Unlock()
		if code == http.StatusFound {
			http.Redirect(w, r, "https://127.0.0.1:1/elsewhere", code)
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s
}

// caOf is the PEM of the server's certificate, which signs itself.
func caOf(s *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
}

func portOf(t *testing.T, s *httptest.Server) int {
	t.Helper()
	_, p, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

// reader is a reader with the token in a file and the CA given.
func reader(t *testing.T, ca []byte) *Reader {
	t.Helper()
	dir := t.TempDir()
	tok := filepath.Join(dir, "token")
	if err := os.WriteFile(tok, []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}
	cas := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(cas, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := New(&rest.Config{Host: "https://10.96.0.1:443", BearerTokenFile: tok, TLSClientConfig: rest.TLSClientConfig{CAFile: cas}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func classOfErr(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Class()
	}
	return "not an *Error"
}

// A 200 passes; the token is sent, as a bearer token; the path is /readyz
// at the address and port asked.
func TestReadyAsksWithTheTokenAndTheCA(t *testing.T) {
	s := newServer(t, http.StatusOK)
	r := reader(t, caOf(s.Server))
	if err := r.Ready(context.Background(), "127.0.0.1", portOf(t, s.Server)); err != nil {
		t.Fatalf("a 200: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) != 1 || s.auth[0] != "Bearer "+testToken {
		t.Errorf("the token was not sent as asked: %d requests", len(s.auth))
	}
	if len(s.paths) != 1 || s.paths[0] != Path {
		t.Errorf("paths: %v", s.paths)
	}
}

// Every answer that is not 200 fails with its status code as the class,
// and the error says nothing of the body. A redirect is not followed: the
// token never goes elsewhere.
func TestReadyFailsOnEveryOtherAnswer(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusUnauthorized,
		http.StatusForbidden, http.StatusNoContent, http.StatusFound} {
		s := newServer(t, code)
		r := reader(t, caOf(s.Server))
		err := r.Ready(context.Background(), "127.0.0.1", portOf(t, s.Server))
		if err == nil {
			t.Errorf("%d passed", code)
			continue
		}
		if got := classOfErr(err); got != StatusClass(code) {
			t.Errorf("%d: class %q", code, got)
		}
		if strings.Contains(err.Error(), "marker") || strings.Contains(err.Error(), "etcd") {
			t.Errorf("%d: the error holds the body: %q", code, err.Error())
		}
		s.mu.Lock()
		if len(s.paths) != 1 {
			t.Errorf("%d: %d requests (a redirect followed?)", code, len(s.paths))
		}
		s.mu.Unlock()
	}
}

// selfSigned is a certificate, made now, that signs itself, for the
// names given.
func selfSigned(t *testing.T, dns []string, ips []net.IP) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "readyz test"},
		DNSNames: dns, IPAddresses: ips, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der, key
}

// A server whose certificate the cluster's CA did not sign is refused
// before anything is sent: nothing reaches its handler, the token least
// of all. (Every httptest TLS server serves the same certificate: the
// other CA is made here.)
func TestReadyRefusesAnotherCA(t *testing.T) {
	s := newServer(t, http.StatusOK)
	other, _ := selfSigned(t, nil, []net.IP{net.ParseIP("127.0.0.1")})
	r := reader(t, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other}))
	err := r.Ready(context.Background(), "127.0.0.1", portOf(t, s.Server))
	if got := classOfErr(err); got != ClassTLS {
		t.Errorf("another CA: %v (class %q)", err, got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) != 0 {
		t.Errorf("the server was asked %d times", len(s.auth))
	}
}

// The certificate must name the address asked: a server whose
// certificate, signed by the CA given, names only a DNS name is refused
// at 127.0.0.1. A server that speaks no TLS is tls too.
func TestReadyChecksTheAddressAndTheProtocol(t *testing.T) {
	der, key := selfSigned(t, []string{"example.com"}, nil)
	var asked atomic.Int32
	named := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); w.WriteHeader(http.StatusOK) }))
	named.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	named.StartTLS()
	defer named.Close()
	r := reader(t, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", portOf(t, named))); got != ClassTLS || asked.Load() != 0 {
		t.Errorf("a certificate that does not name the address: %q, asked %d times", got, asked.Load())
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer plain.Close()
	s := newServer(t, http.StatusOK)
	r = reader(t, caOf(s.Server))
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", portOf(t, plain))); got != ClassTLS {
		t.Errorf("a server without TLS: %q", got)
	}
}

// A port nothing listens on is refused; a server that never answers is a
// timeout within the caller's time; the caller's call-off is canceled; an
// address that is not an IP, or a port out of range, is never asked.
func TestReadyClassesOfNoAnswer(t *testing.T) {
	s := newServer(t, http.StatusOK)
	r := reader(t, caOf(s.Server))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(t, &httptest.Server{Listener: l})
	_ = l.Close()
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", port)); got != ClassRefused {
		t.Errorf("nothing listening: %q", got)
	}
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got := classOfErr(r.Ready(ctx, "127.0.0.1", portOf(t, &httptest.Server{Listener: silent}))); got != ClassTimeout {
		t.Errorf("a silent server: %q", got)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the timeout took %v", time.Since(start))
	}
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if got := classOfErr(r.Ready(ctx, "127.0.0.1", portOf(t, s.Server))); got != ClassCanceled {
		t.Errorf("called off: %q", got)
	}
	for _, a := range []struct {
		addr string
		port int
	}{{"kubernetes.default.svc", 443}, {"localhost", portOf(t, s.Server)}, {"fe80::1%eth0", 6443}, {"127.0.0.1", 0}, {"127.0.0.1", 70000}} {
		if got := classOfErr(r.Ready(context.Background(), a.addr, a.port)); got != ClassAddress {
			t.Errorf("%s:%d: %q", a.addr, a.port, got)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) != 0 {
		t.Errorf("asked %d times", len(s.auth))
	}
}

// A configuration without a token or without a CA, or one that skips the
// check, makes no reader.
func TestNewRefusesWhatCannotBeChecked(t *testing.T) {
	for name, cfg := range map[string]*rest.Config{
		"nothing":  nil,
		"no token": {TLSClientConfig: rest.TLSClientConfig{CAData: []byte("x")}},
		"no CA":    {BearerToken: testToken},
		"insecure": {BearerToken: testToken, TLSClientConfig: rest.TLSClientConfig{Insecure: true, CAData: []byte("x")}},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	// A CA file that holds no certificate: nothing is asked.
	s := newServer(t, http.StatusOK)
	r := reader(t, []byte("not a certificate"))
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", portOf(t, s.Server))); got != ClassTLS {
		t.Errorf("a CA that does not read: %q", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) != 0 {
		t.Errorf("asked %d times", len(s.auth))
	}
}
