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
	ca    []byte // the CA that signed its certificate (the API server's subject)
	mu    sync.Mutex
	auth  []string
	paths []string
	code  int
}

func newServer(t *testing.T, code int) *server {
	t.Helper()
	s := &server{code: code}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	ca, leaf := signed(t, APIServerCommonName, []string{APIServerOrganization})
	s.ca = ca
	s.Server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	s.Server.StartTLS()
	t.Cleanup(s.Close)
	return s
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
	r := reader(t, s.ca)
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
		r := reader(t, s.ca)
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
	r = reader(t, s.ca)
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", portOf(t, plain))); got != ClassTLS {
		t.Errorf("a server without TLS: %q", got)
	}
}

// A port nothing listens on is refused; a server that never answers is a
// timeout within the caller's time; the caller's call-off is canceled; an
// address that is not an IP, or a port out of range, is never asked.
func TestReadyClassesOfNoAnswer(t *testing.T) {
	s := newServer(t, http.StatusOK)
	r := reader(t, s.ca)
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

// signed is a CA made now and a serving certificate it signs for
// 127.0.0.1 with the subject given.
func signed(t *testing.T, cn string, orgs []string) (caPEM []byte, leaf tls.Certificate) {
	t.Helper()
	caDER, caKey := selfSigned(t, nil, nil)
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: cn, Organization: orgs},
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}
}

// serving is a TLS server with the certificate given that records the
// Authorization header of every request, and how each asked to close.
type serving struct {
	*httptest.Server
	mu    sync.Mutex
	auth  []string
	close []bool
}

func serve(t *testing.T, leaf tls.Certificate) *serving {
	t.Helper()
	s := &serving{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.close = append(s.close, r.Close)
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	s.Server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	s.Server.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// Only an API server's certificate gets the request: one the cluster's CA
// signed for the address with another subject (a kubelet's serving
// certificate, which a cluster that signs them with its CA gives every
// node) is refused in the handshake, notAPIServer, and the server sees no
// request and no token. Talos's API server certificate passes.
func TestOnlyAnAPIServersCertificateGetsTheToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		cn   string
		orgs []string
		want string
	}{
		{"Talos's API server", "kube-apiserver", []string{"kube-master"}, ""},
		{"a kubelet's serving certificate", "system:node:worker-1", []string{"system:nodes"}, ClassNotAPIServer},
		{"the API server's name in another organization", "kube-apiserver", []string{"system:nodes"}, ClassNotAPIServer},
		{"no organization", "kube-apiserver", nil, ClassNotAPIServer},
		{"a second organization", "kube-apiserver", []string{"kube-master", "system:masters"}, ClassNotAPIServer},
		{"another name", "kube-apiserver-x", []string{"kube-master"}, ClassNotAPIServer},
	} {
		ca, leaf := signed(t, tc.cn, tc.orgs)
		s := serve(t, leaf)
		err := reader(t, ca).Ready(context.Background(), "127.0.0.1", portOf(t, s.Server))
		got := ""
		if err != nil {
			got = classOfErr(err)
		}
		if got != tc.want {
			t.Errorf("%s: class %q, want %q", tc.name, got, tc.want)
		}
		s.mu.Lock()
		if n := len(s.auth); tc.want != "" && n != 0 || tc.want == "" && n != 1 {
			t.Errorf("%s: the server was asked %d times", tc.name, n)
		}
		s.mu.Unlock()
	}
}

// The request asks the server to close the connection: none is kept.
func TestNoConnectionIsKept(t *testing.T) {
	ca, leaf := signed(t, "kube-apiserver", []string{"kube-master"})
	s := serve(t, leaf)
	if err := reader(t, ca).Ready(context.Background(), "127.0.0.1", portOf(t, s.Server)); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.close) != 1 || !s.close[0] {
		t.Errorf("the request did not ask to close: %v", s.close)
	}
}

// The transport never uses a proxy (one from the environment would see the
// token's connection), keeps no connection, and holds the certificate to
// the API server's subject.
func TestTheTransportGoesStraightToTheMachine(t *testing.T) {
	tr := transport(&tls.Config{})
	if tr.Proxy != nil {
		t.Error("the transport has a proxy")
	}
	if !tr.DisableKeepAlives {
		t.Error("the transport keeps connections")
	}
	if tr.TLSClientConfig.VerifyConnection == nil || tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("the transport does not check the certificate's subject")
	}
}

// counting counts the connections a listener accepts.
type counting struct {
	net.Listener
	n atomic.Int32
}

func (c *counting) Accept() (net.Conn, error) {
	conn, err := c.Listener.Accept()
	if err == nil {
		c.n.Add(1)
	}
	return conn, err
}

// A reader whose CA gives no root pool (made around New) dials nothing:
// without the cluster's CA the system's roots would be used.
func TestNoRootPoolDialsNothing(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cl := &counting{Listener: l}
	defer cl.Close()
	go func() {
		for {
			c, err := cl.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	r := &Reader{base: &rest.Config{BearerToken: testToken}}
	_, p, _ := net.SplitHostPort(l.Addr().String())
	port, _ := strconv.Atoi(p)
	if got := classOfErr(r.Ready(context.Background(), "127.0.0.1", port)); got != ClassTLS {
		t.Errorf("no root pool: %q", got)
	}
	if n := cl.n.Load(); n != 0 {
		t.Errorf("%d connections made", n)
	}
}

// Outside a pod there is no reader: the command's wiring is held to it.
func TestInClusterNeedsAPod(t *testing.T) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		t.Skip("runs in a pod")
	}
	if _, err := InCluster(); !errors.Is(err, ErrNotInPod) {
		t.Errorf("outside a pod: %v", err)
	}
}
