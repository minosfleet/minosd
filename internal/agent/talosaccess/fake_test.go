package talosaccess

// The fakes: machined on a Unix socket (the mint, the machine configuration
// and the node name, over the same gRPC services Talos serves), the own
// apid on a TLS port, and an API server. All of them read one test clock,
// as the machine's own services read the machine's clock. Every key here is
// made by the test; none is a fixture.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	cosiapi "github.com/cosi-project/runtime/api/v1alpha1"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	cosiserver "github.com/cosi-project/runtime/pkg/state/protobuf/server"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// clock is the test's clock: the agent's, machined's, apid's and the API
// server's.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock {
	return &clock{t: time.Now().UTC().Truncate(time.Second)}
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// testCA is a certificate authority made by the test.
type testCA struct {
	crt *x509.Certificate
	key *ecdsa.PrivateKey
	pem []byte
}

func newCA(t *testing.T, cn string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	crt, _ := x509.ParseCertificate(der)
	return testCA{crt: crt, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca testCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.crt)
	return p
}

// leaf signs a certificate; it returns the pair and the key's PEM.
func (ca testCA) leaf(t *testing.T, tmpl *x509.Certificate) (tls.Certificate, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl.SerialNumber = serial
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.crt, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalECPrivateKey(key)
	crtPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	pair, err := tls.X509KeyPair(crtPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return pair, crtPEM, keyPEM
}

func serverCert(t *testing.T, ca testCA) tls.Certificate {
	t.Helper()
	pair, _, _ := ca.leaf(t, &x509.Certificate{
		Subject:   pkix.Name{CommonName: "server"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	})
	return pair
}

// mintSeen is one request of a key as machined received it.
type mintSeen struct {
	roles []string
	ttl   time.Duration
}

// fakeMachined serves the socket and the own apid.
type fakeMachined struct {
	machineapi.UnimplementedMachineServiceServer

	t    *testing.T
	clk  *clock
	path string
	st   state.State
	srv  *grpc.Server

	mu sync.Mutex
	// talosCA mints the keys; apidCA is what apid presents and accepts.
	// They are the same unless a test parts them.
	talosCA, apidCA testCA
	apidCert        tls.Certificate
	mints           []mintSeen
	socketRoles     [][]string
	socketCalls     []string
	kubeconfigAsks  int
	refuse          bool
	longer          time.Duration
	shorter         time.Duration
	otherRole       string
	extraRole       string
	blockGet        chan struct{}
	block           chan struct{}
	entered         chan struct{}
	keysHandedOut   [][]byte
	apidHandshakes  int
	apidClientCerts int
	versions        int
	apidAddr        string
	apidSrv         *grpc.Server
	apidConns       *tracking
}

// The message a refusing machined gives: never to be seen in an error.
const machinedSecretText = "machined-text-c4n4ry"

func startMachined(t *testing.T, clk *clock, cfg config.Provider, nodeName string) *fakeMachined {
	t.Helper()
	dir, err := os.MkdirTemp("", "ta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeMachined{t: t, clk: clk, path: filepath.Join(dir, "machined.sock")}
	f.talosCA = newCA(t, "talos")
	f.apidCA = f.talosCA
	f.apidCert = serverCert(t, f.apidCA)

	f.st = state.WrapCore(inmem.NewState())
	if cfg != nil {
		if err := f.st.Create(context.Background(), configres.NewMachineConfig(cfg)); err != nil {
			t.Fatal(err)
		}
	}
	nn := k8s.NewNodename(k8s.NamespaceName, k8s.NodenameID)
	nn.TypedSpec().Nodename = nodeName
	if err := f.st.Create(context.Background(), nn); err != nil {
		t.Fatal(err)
	}
	f.serveSocket()
	f.serveApid()
	t.Cleanup(func() {
		f.stopSocket()
		f.apidSrv.Stop()
		if n := f.kubeconfigAsked(); n != 0 {
			t.Errorf("the administrator's kubeconfig was asked for %d times; never", n)
		}
	})
	return f
}

func (f *fakeMachined) serveSocket() {
	l, err := net.Listen("unix", f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	record := func(ctx context.Context, method string) {
		md, _ := metadata.FromIncomingContext(ctx)
		f.mu.Lock()
		f.socketRoles = append(f.socketRoles, md.Get(constants.APIAuthzRoleMetadataKey))
		f.socketCalls = append(f.socketCalls, method)
		f.mu.Unlock()
	}
	srv := grpc.NewServer(
		grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			record(ctx, info.FullMethod)
			f.mu.Lock()
			block := f.blockGet
			f.mu.Unlock()
			if block != nil && info.FullMethod == "/cosi.resource.State/Get" {
				select {
				case <-block:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return h(ctx, req)
		}),
		grpc.StreamInterceptor(func(s any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
			record(ss.Context(), info.FullMethod)
			return h(s, ss)
		}))
	machineapi.RegisterMachineServiceServer(srv, f)
	cosiapi.RegisterStateServer(srv, cosiserver.NewState(f.st))
	f.mu.Lock()
	f.srv = srv
	f.mu.Unlock()
	go func() { _ = srv.Serve(l) }()
}

// stopSocket takes the socket away.
func (f *fakeMachined) stopSocket() {
	f.mu.Lock()
	srv := f.srv
	f.srv = nil
	f.mu.Unlock()
	if srv != nil {
		srv.Stop()
		_ = os.Remove(f.path)
	}
}

func (f *fakeMachined) serveApid() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	f.apidAddr = l.Addr().String()
	f.apidConns = &tracking{Listener: l}
	l = f.apidConns
	creds := credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.apidHandshakes++
			return &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{f.apidCert},
				ClientCAs:    f.apidCA.pool(),
				ClientAuth:   tls.RequireAndVerifyClientCert,
				Time:         f.clk.now,
				// Called only when a client certificate arrived: the count
				// of the agent's key reaching apid.
				VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
					if len(raw) > 0 {
						f.mu.Lock()
						f.apidClientCerts++
						f.mu.Unlock()
					}
					return nil
				},
			}, nil
		},
	})
	f.apidSrv = grpc.NewServer(grpc.Creds(creds))
	machineapi.RegisterMachineServiceServer(f.apidSrv, &fakeApid{f: f})
	go func() { _ = f.apidSrv.Serve(l) }()
}

// fakeApid answers Version, and nothing else.
type fakeApid struct {
	machineapi.UnimplementedMachineServiceServer
	f *fakeMachined
}

func (a *fakeApid) Version(context.Context, *emptypb.Empty) (*machineapi.VersionResponse, error) {
	a.f.mu.Lock()
	a.f.versions++
	a.f.mu.Unlock()
	return &machineapi.VersionResponse{Messages: []*machineapi.Version{{Version: &machineapi.VersionInfo{Tag: "v1.15.0"}}}}, nil
}

// GenerateClientConfiguration mints as Talos does: the asked roles in the
// organisation, NotBefore a minute back, NotAfter the asked life ahead.
func (f *fakeMachined) GenerateClientConfiguration(ctx context.Context, req *machineapi.GenerateClientConfigurationRequest) (*machineapi.GenerateClientConfigurationResponse, error) {
	f.mu.Lock()
	f.mints = append(f.mints, mintSeen{roles: append([]string(nil), req.GetRoles()...), ttl: req.GetCrtTtl().AsDuration()})
	refuse, block, entered := f.refuse, f.block, f.entered
	ca, longer, shorter, org := f.talosCA, f.longer, f.shorter, req.GetRoles()
	if f.otherRole != "" {
		org = []string{f.otherRole}
	}
	if f.extraRole != "" {
		org = append(append([]string(nil), org...), f.extraRole)
	}
	f.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if refuse {
		return nil, status.Error(codes.PermissionDenied, machinedSecretText)
	}
	now := f.clk.now()
	_, crt, key := ca.leaf(f.t, &x509.Certificate{
		Subject:   pkix.Name{CommonName: "client", Organization: org},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(req.GetCrtTtl().AsDuration() + longer - shorter),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	f.mu.Lock()
	f.keysHandedOut = append(f.keysHandedOut, append([]byte(nil), key...))
	f.mu.Unlock()
	return &machineapi.GenerateClientConfigurationResponse{Messages: []*machineapi.GenerateClientConfiguration{{
		Ca: ca.pem, Crt: crt, Key: key, Talosconfig: []byte("talosconfig with " + string(key)),
	}}}, nil
}

// Kubeconfig is the administrator's kubeconfig: counted, never served.
func (f *fakeMachined) Kubeconfig(*emptypb.Empty, grpc.ServerStreamingServer[common.Data]) error {
	f.mu.Lock()
	f.kubeconfigAsks++
	f.mu.Unlock()
	return status.Error(codes.PermissionDenied, "not here")
}

func (f *fakeMachined) kubeconfigAsked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kubeconfigAsks
}

// set changes the fake under its lock.
func (f *fakeMachined) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeMachined) mintCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.mints)
}

// configReads counts the reads of the machine configuration: one for each
// signing.
func (f *fakeMachined) configReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.socketCalls {
		if m == "/cosi.resource.State/Get" {
			n++
		}
	}
	return n / 2 // the configuration and the node name
}

// startAPIServerPresenting is an API server that takes the cluster's client
// certificates and presents a certificate of another CA.
func startAPIServerPresenting(t *testing.T, clk *clock, clientCA, servingCA testCA) *fakeAPIServer {
	t.Helper()
	s := startAPIServer(t, clk, clientCA)
	crt := serverCert(t, servingCA)
	s.mu.Lock()
	s.serving = crt
	s.mu.Unlock()
	return s
}

func (f *fakeMachined) handshakes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.apidHandshakes
}

// rotateTalosCA retires every key at once, as a rotation of the Talos CA
// does: new keys come from the new CA, apid takes and presents only it.
func (f *fakeMachined) rotateTalosCA() {
	ca := newCA(f.t, "talos-2")
	crt := serverCert(f.t, ca)
	f.mu.Lock()
	f.talosCA, f.apidCA, f.apidCert = ca, ca, crt
	f.mu.Unlock()
	// apid restarts on a rotation: open connections end.
	f.apidConns.drop()
}

// partCAs makes apid present a certificate of a CA that machined does not
// hand out: every key minted is refused at the handshake.
func (f *fakeMachined) partCAs() {
	ca := newCA(f.t, "talos-elsewhere")
	crt := serverCert(f.t, ca)
	f.mu.Lock()
	f.apidCA, f.apidCert = ca, crt
	f.mu.Unlock()
	f.apidConns.drop()
}

// presentForeign makes apid present a certificate of another CA while it
// still accepts the keys machined mints: only the client's own
// verification of apid can refuse the connection.
func (f *fakeMachined) presentForeign() {
	f.present(serverCert(f.t, newCA(f.t, "talos-elsewhere")))
}

// present makes apid present crt while it still accepts the minted keys.
func (f *fakeMachined) present(crt tls.Certificate) {
	f.mu.Lock()
	f.apidCert = crt
	f.mu.Unlock()
	f.apidConns.drop()
}

// tracking is a listener that can end every connection it accepted.
type tracking struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *tracking) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *tracking) drop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		_ = c.Close()
	}
	l.conns = nil
}

// replaceConfig puts another machine configuration in place.
func (f *fakeMachined) replaceConfig(cfg config.Provider) {
	ctx := context.Background()
	if err := f.st.Destroy(ctx, configres.NewMachineConfig(cfg).Metadata()); err != nil {
		f.t.Fatal(err)
	}
	if err := f.st.Create(ctx, configres.NewMachineConfig(cfg)); err != nil {
		f.t.Fatal(err)
	}
}

// access makes the package's Access on the fakes.
func (f *fakeMachined) access() *Access {
	a := newAccess(f.path, f.apidAddr, f.clk.now)
	a.socketTimeout, a.turnWait, a.probeWait = 3*time.Second, 4*time.Second, time.Second
	f.t.Cleanup(a.Close)
	return a
}

// heldTalos and heldKube are the held entries, read under the lock.
func (a *Access) heldTalos() *entry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.talos.cur
}

func (a *Access) heldKube() *entry {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kube.cur
}

// eventually waits, at most ten seconds, for a condition of a background
// renewal.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("not within 10s: %s", what)
}

// recv waits for a channel at most ten seconds.
func recv[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("not within 10s: %s", what)
	}
	var zero T
	return zero
}

// generated is a machine configuration made by the Talos generator, with
// secrets made in this run.
func generated(t *testing.T, mt machine.Type) config.Provider {
	t.Helper()
	in, err := generate.NewInput("minosd-access", "https://10.5.0.2:6443", "1.37.1",
		generate.WithVersionContract(config.TalosVersion1_15))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// issuingCA reads the Kubernetes CA of a generated configuration, as the
// fake API server needs it.
func issuingCA(t *testing.T, cfg config.Provider) testCA {
	t.Helper()
	ic := cfg.K8sAPIServerCAConfig().IssuingCA()
	cb, _ := pem.Decode(ic.Crt)
	kb, _ := pem.Decode(ic.Key)
	crt, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	k := parseSigner(kb.Bytes)
	key, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("the generated Kubernetes CA key is %T, the fake needs ECDSA", k)
	}
	return testCA{crt: crt, key: key, pem: append([]byte(nil), ic.Crt...)}
}

// kubeSeen is one request as the fake API server authenticated it.
type kubeSeen struct {
	cn     string
	groups []string
	serial string
	leaf   *x509.Certificate
}

// fakeAPIServer authenticates client certificates as kube-apiserver does:
// a chain to its client CA at the time of the request, else 401.
type fakeAPIServer struct {
	t   *testing.T
	clk *clock
	srv *httptest.Server

	mu         sync.Mutex
	clientCA   testCA
	serving    tls.Certificate
	seen       []kubeSeen
	refused    int
	revoked    map[string]bool
	refuseAll  bool
	handshakes int
	// inHandshake verifies the client's certificate in the handshake,
	// against clientCA, as a server with a client CA set does.
	inHandshake bool
}

func startAPIServer(t *testing.T, clk *clock, ca testCA) *fakeAPIServer {
	t.Helper()
	s := &fakeAPIServer{t: t, clk: clk, clientCA: ca, serving: serverCert(t, ca), revoked: map[string]bool{}}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.TLS = &tls.Config{
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.handshakes++
			c := &tls.Config{Certificates: []tls.Certificate{s.serving}, ClientAuth: tls.RequestClientCert,
				NextProtos: []string{"http/1.1"}}
			if s.inHandshake {
				c.ClientAuth, c.ClientCAs, c.Time = tls.RequireAndVerifyClientCert, s.clientCA.pool(), s.clk.now
			}
			return c, nil
		},
	}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *fakeAPIServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ca, refuseAll := s.clientCA, s.refuseAll
	s.mu.Unlock()
	unauthorized := func() {
		s.mu.Lock()
		s.refused++
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Unauthorized","reason":"Unauthorized","code":401}`))
	}
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || refuseAll {
		unauthorized()
		return
	}
	leaf := r.TLS.PeerCertificates[0]
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: ca.pool(), CurrentTime: s.clk.now(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		unauthorized()
		return
	}
	s.mu.Lock()
	revoked := s.revoked[leaf.SerialNumber.String()]
	s.mu.Unlock()
	if revoked {
		unauthorized()
		return
	}
	s.mu.Lock()
	s.seen = append(s.seen, kubeSeen{cn: leaf.Subject.CommonName, groups: leaf.Subject.Organization,
		serial: leaf.SerialNumber.String(), leaf: leaf})
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"kind":"NodeList","apiVersion":"v1","metadata":{},"items":[]}`))
}

func (s *fakeAPIServer) lastSeen() kubeSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) == 0 {
		s.t.Fatal("the API server saw no authenticated request")
	}
	return s.seen[len(s.seen)-1]
}

func (s *fakeAPIServer) serials() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, k := range s.seen {
		out[k.serial] = true
	}
	return out
}

func (s *fakeAPIServer) tlsHandshakes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handshakes
}

// rotate makes the API server take and present only a new CA.
func (s *fakeAPIServer) rotate(ca testCA) {
	crt := serverCert(s.t, ca)
	s.mu.Lock()
	s.clientCA, s.serving = ca, crt
	s.mu.Unlock()
}
