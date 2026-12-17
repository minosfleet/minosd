package observe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/types/known/emptypb"
)

func addrs(s ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(s))
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

// endpointsOf opens a client with ClientOptions and returns the endpoints
// it dials. The client connects lazily: nothing is dialled here.
func endpointsOf(t *testing.T, cfg *clientconfig.Config, contextName string, e *TalosEndpoints) []string {
	t.Helper()
	c, err := client.New(context.Background(), ClientOptions(cfg, contextName, e)...)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	defer c.Close() //nolint:errcheck
	return c.GetEndpoints()
}

func talosconfig(t *testing.T, yaml string) *clientconfig.Config {
	t.Helper()
	cfg, err := clientconfig.FromString(yaml)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// With learned addresses a client dials the context's own endpoint, as the
// file names it, and each learned address at Talos's port, IPv6 in
// brackets; with none learned the file's list stands alone.
func TestTheClientDialsTheContextsEndpointAndTheLearnedOnes(t *testing.T) {
	cfg := talosconfig(t, "context: pod\ncontexts:\n  pod:\n    endpoints:\n      - talos.default\n  other:\n    endpoints:\n      - 192.0.2.9\n")

	if got := endpointsOf(t, cfg, "", nil); !slices.Equal(got, []string{"talos.default"}) {
		t.Errorf("no set: %q", got)
	}
	e := &TalosEndpoints{}
	if got := endpointsOf(t, cfg, "", e); !slices.Equal(got, []string{"talos.default"}) {
		t.Errorf("nothing learned: %q", got)
	}

	e.set(addrs("10.5.0.3", "fd00::2", "10.5.0.2", "10.5.0.2"))
	want := []string{"talos.default", "10.5.0.2:50000", "10.5.0.3:50000", "[fd00::2]:50000"}
	if got := endpointsOf(t, cfg, "", e); !slices.Equal(got, want) {
		t.Errorf("learned: %q, want %q", got, want)
	}
	// A named context keeps its own endpoint (the order is only of the list: calls go to any that answers).
	want = []string{"192.0.2.9", "10.5.0.2:50000", "10.5.0.3:50000", "[fd00::2]:50000"}
	if got := endpointsOf(t, cfg, "other", e); !slices.Equal(got, want) {
		t.Errorf("named context: %q, want %q", got, want)
	}
	// A learned address the file already names is not dialled twice.
	cfg2 := talosconfig(t, "context: pod\ncontexts:\n  pod:\n    endpoints:\n      - talos.default\n      - 10.5.0.2:50000\n")
	want = []string{"talos.default", "10.5.0.2:50000", "10.5.0.3:50000", "[fd00::2]:50000"}
	if got := endpointsOf(t, cfg2, "", e); !slices.Equal(got, want) {
		t.Errorf("file names a learned address: %q, want %q", got, want)
	}
	// A context the file does not hold is still refused.
	if c, err := client.New(context.Background(), ClientOptions(cfg, "missing", e)...); err == nil {
		c.Close() //nolint:errcheck
		t.Error("a client was made for a context the file does not hold")
	}
}

// Only addresses a pod can dial are learned, at most MaxTalosEndpoints,
// sorted; a read that gives none keeps what was held.
func TestTheLearnedSetIsBoundedAndNeverEmptied(t *testing.T) {
	e := &TalosEndpoints{}
	undialable := append(addrs("127.0.0.1", "::1", "0.0.0.0", "fe80::1", "ff02::1", "224.0.0.1", "169.254.1.1"),
		// A zone on an address that is not link-local: netip keeps it.
		netip.MustParseAddr("fd00::1%eth0"))
	if n := e.set(undialable); n != 0 || len(e.Addrs()) != 0 {
		t.Fatalf("undialable addresses were learned: %d %v", n, e.Addrs())
	}
	if n := e.set(addrs("::ffff:10.0.0.1", "10.0.0.2")); n != 2 || !slices.Equal(e.Addrs(), addrs("10.0.0.1", "10.0.0.2")) {
		t.Fatalf("mapped IPv4: %d %v", n, e.Addrs())
	}
	if n := e.set(nil); n != 0 || len(e.Addrs()) != 2 {
		t.Fatalf("an empty read emptied the set: %v", e.Addrs())
	}
	var many []netip.Addr
	for i := range 100 {
		many = append(many, netip.AddrFrom4([4]byte{10, 1, byte(i / 256), byte(i)}))
	}
	if n := e.set(many); n != MaxTalosEndpoints || len(e.Addrs()) != MaxTalosEndpoints {
		t.Fatalf("bound: %d %d", n, len(e.Addrs()))
	}
	var nilSet *TalosEndpoints
	if nilSet.Addrs() != nil || nilSet.endpoints([]string{"talos.default"}) != nil {
		t.Error("a nil set is not empty")
	}
}

// apiReader is a reader whose members are anything a machine may say of
// itself, and which reads the API servers' addresses.
type apiReader struct {
	*fakeTalos
	mu       sync.Mutex
	apiAddrs []netip.Addr
	apiErr   error
	apiReads int
	// hang, when set, makes the read wait for its context.
	hang        bool
	hangEnded   error
	memberReads int
}

func (r *apiReader) Members(ctx context.Context) ([]Member, error) {
	r.mu.Lock()
	r.memberReads++
	r.mu.Unlock()
	return r.fakeTalos.Members(ctx)
}

func (r *apiReader) APIServerAddresses(ctx context.Context) ([]netip.Addr, error) {
	r.mu.Lock()
	r.apiReads++
	hang := r.hang
	r.mu.Unlock()
	if hang {
		<-ctx.Done()
		r.mu.Lock()
		r.hangEnded = ctx.Err()
		r.mu.Unlock()
		return nil, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.apiAddrs, r.apiErr
}

// Only the API servers' addresses Talos holds are learned. A member that
// says it is a control plane, at any address, is not: discovery's members
// are each machine's own words. A failed or empty read keeps the set; a
// reader that cannot read the API servers' addresses learns nothing.
func TestLearnTakesOnlyTheAPIServersAddresses(t *testing.T) {
	members := []Member{
		{ID: "cp1", MachineType: "controlplane", ControlPlane: true, Addresses: addrs("10.5.0.2")},
		// A worker's configuration can publish this.
		{ID: "w-evil", MachineType: "controlplane", ControlPlane: true, Addresses: addrs("203.0.113.50")},
	}
	r := &apiReader{fakeTalos: &fakeTalos{members: members}, apiAddrs: addrs("10.5.0.2", "fd00::2")}
	e := &TalosEndpoints{}
	if n, err := e.Learn(context.Background(), r); n != 2 || err != nil {
		t.Fatalf("learn: %d %v", n, err)
	}
	if got, want := e.Addrs(), addrs("10.5.0.2", "fd00::2"); !slices.Equal(got, want) {
		t.Errorf("learned %v, want %v", got, want)
	}
	if slices.Contains(e.Addrs(), netip.MustParseAddr("203.0.113.50")) || r.memberReads != 0 {
		t.Errorf("a member's own word was taken: %v, %d member reads", e.Addrs(), r.memberReads)
	}

	r.apiErr = errors.New("LEAK-api-down")
	if n, err := e.Learn(context.Background(), r); n != 0 || err == nil {
		t.Fatalf("a failed read: %d %v", n, err)
	}
	r.apiErr, r.apiAddrs = nil, nil
	if n, _ := e.Learn(context.Background(), r); n != 0 {
		t.Fatalf("an empty read learned %d", n)
	}
	if got := e.Addrs(); !slices.Equal(got, addrs("10.5.0.2", "fd00::2")) {
		t.Errorf("a failed or empty read changed the set: %v", got)
	}

	// A reader of members only learns nothing.
	if n, err := (&TalosEndpoints{}).Learn(context.Background(), &fakeTalos{members: members}); n != 0 || err == nil {
		t.Errorf("a members-only reader: %d %v", n, err)
	}
}

// timer is a clock for the learner: each wait is recorded and returns at
// once, until the test has seen enough.
type timer struct {
	mu    sync.Mutex
	waits []time.Duration
	stop  context.CancelFunc
	limit int
}

func (c *timer) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, d)
	ch := make(chan time.Time, 1)
	if len(c.waits) >= c.limit {
		// The last wait never ends: the learner stops with its context.
		c.stop()
		return ch
	}
	ch <- time.Time{}
	return ch
}

// The learner reads at once and on each tick of its timer, on its own: no
// Lease, no session. While it holds nothing it tries again sooner; a
// failed read keeps the set.
func TestTheLearnerReadsOnItsTimer(t *testing.T) {
	r := &apiReader{fakeTalos: &fakeTalos{}, apiErr: errors.New("LEAK-down")}
	opened := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := &timer{stop: cancel, limit: 4}
	e := &TalosEndpoints{}
	l := &Learner{Endpoints: e, Every: time.Hour, Retry: time.Minute, After: clock.after,
		Open: func(context.Context) (TalosReader, error) {
			opened++
			r.mu.Lock()
			defer r.mu.Unlock()
			switch opened {
			case 3: // The third read succeeds, the fourth fails again.
				r.apiErr, r.apiAddrs = nil, addrs("10.5.0.2")
			case 4:
				r.apiErr = errors.New("LEAK-down")
			}
			return r, nil
		}}
	l.Run(ctx)
	if opened != 4 {
		t.Fatalf("the learner read %d times on 4 ticks", opened)
	}
	in := func(d, base time.Duration) bool { return d >= base && d <= base+base/4 }
	w := clock.waits
	if len(w) != 4 || !in(w[0], time.Minute) || !in(w[1], time.Minute) || !in(w[2], time.Hour) || !in(w[3], time.Hour) {
		t.Errorf("the learner's waits: %v", w)
	}
	if !slices.Equal(e.Addrs(), addrs("10.5.0.2")) {
		t.Errorf("after a failed read the set is %v", e.Addrs())
	}
}

// A stopped agent reads nothing: while Stopped says so the learner opens
// no reader, and looks again on its timer; when the agent runs again, it
// reads.
func TestAStoppedAgentMakesNoLearnerRead(t *testing.T) {
	r := &apiReader{fakeTalos: &fakeTalos{}, apiAddrs: addrs("10.5.0.2")}
	opened := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := &timer{stop: cancel, limit: 4}
	stopped := true
	l := &Learner{Endpoints: &TalosEndpoints{}, Retry: time.Minute, After: clock.after,
		Stopped: func() bool {
			// Stopped for the first three looks, running at the fourth.
			if len(clock.waits) >= 3 {
				stopped = false
			}
			return stopped
		},
		Open: func(context.Context) (TalosReader, error) { opened++; return r, nil }}
	l.Run(ctx)
	if opened != 1 {
		t.Fatalf("the learner read %d times: a stopped agent read, or a running one did not", opened)
	}
	if len(clock.waits) != 4 {
		t.Errorf("the learner waited %d times", len(clock.waits))
	}
}

// One read is bounded: a read that never answers ends at the bound, and
// the learner goes on to its timer.
func TestTheLearnersReadIsBounded(t *testing.T) {
	r := &apiReader{fakeTalos: &fakeTalos{}, hang: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := &timer{stop: cancel, limit: 1}
	l := &Learner{Endpoints: &TalosEndpoints{}, Timeout: 100 * time.Millisecond, After: clock.after,
		Open: func(context.Context) (TalosReader, error) { return r, nil }}
	done := make(chan struct{})
	start := time.Now()
	go func() { l.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("a hung read held the learner")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !errors.Is(r.hangEnded, context.DeadlineExceeded) {
		t.Errorf("the hung read ended with %v, not its bound", r.hangEnded)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the read took %v", took)
	}
}

// pki is a CA with a server certificate for 127.0.0.1 and a client
// certificate, as PEM.
type pki struct {
	ca, serverCert, serverKey, clientCert, clientKey []byte
}

func newPKI(t *testing.T) pki {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leaf := func(serial int64, usage x509.ExtKeyUsage, ips []net.IP) ([]byte, []byte) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "leaf"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, IPAddresses: ips}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kd, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
	}
	var p pki
	p.ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	p.serverCert, p.serverKey = leaf(2, x509.ExtKeyUsageServerAuth, []net.IP{net.ParseIP("127.0.0.1")})
	p.clientCert, p.clientKey = leaf(3, x509.ExtKeyUsageClientAuth, nil)
	return p
}

// apid answers MachineService/Version, as Talos's API does.
type apid struct {
	machineapi.UnimplementedMachineServiceServer
}

func (apid) Version(context.Context, *emptypb.Empty) (*machineapi.VersionResponse, error) {
	return &machineapi.VersionResponse{Messages: []*machineapi.Version{{Version: &machineapi.VersionInfo{Tag: "v1.14.6"}}}}, nil
}

// A client whose credential names Talos by a name that cannot be resolved
// (the cluster's DNS is down) still serves a call through a learned
// address, verified by the cluster's CA; without a learned address the same
// call fails.
func TestALearnedAddressServesWhenTheNameCannotBeResolved(t *testing.T) {
	p := newPKI(t)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(p.ca)
	serverPair, err := tls.X509KeyPair(p.serverCert, p.serverKey)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{serverPair}, ClientCAs: pool,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13,
	})))
	machineapi.RegisterMachineServiceServer(srv, apid{})
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis) //nolint:errcheck
	t.Cleanup(srv.Stop)
	port := lis.Addr().(*net.TCPAddr).Port

	b64 := base64.StdEncoding.EncodeToString
	file := filepath.Join(t.TempDir(), "talosconfig")
	cfg := fmt.Sprintf("context: pod\ncontexts:\n  pod:\n    endpoints:\n      - talos.default.invalid\n    ca: %s\n    crt: %s\n    key: %s\n",
		b64(p.ca), b64(p.clientCert), b64(p.clientKey))
	if err := os.WriteFile(file, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	call := func(e *TalosEndpoints, bound time.Duration) (Version, time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), bound)
		defer cancel()
		start := time.Now()
		r, err := OpenTalos(ctx, file, "", e, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close() //nolint:errcheck
		v, err := r.Version(ctx, "127.0.0.1")
		return v, time.Since(start), err
	}

	if _, _, err := call(nil, 3*time.Second); err == nil {
		t.Fatal("a call through an unresolvable name alone was answered: the test proves nothing")
	}

	e := &TalosEndpoints{port: port}
	e.mu.Lock()
	e.addrs = addrs("127.0.0.1") // a loopback address is never learned; the test puts it in place
	e.mu.Unlock()
	v, took, err := call(e, 10*time.Second)
	if err != nil {
		t.Fatalf("the call through the learned address: %v", err)
	}
	if v.Tag != "v1.14.6" {
		t.Errorf("the answer: %+v", v)
	}
	if took > 5*time.Second {
		t.Errorf("the call took %v", took)
	}
	t.Logf("answered through %s in %v", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), took)
}

// testCA is a CA of a test, with its key.
type testCA struct {
	key *ecdsa.PrivateKey
	crt *x509.Certificate
	pem []byte
}

func newTestCA(t *testing.T, cn string) testCA {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	crt, _ := x509.ParseCertificate(der)
	return testCA{key: k, crt: crt, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca testCA) leaf(t *testing.T, serial int64, usage x509.ExtKeyUsage, ips ...string) (certPEM, keyPEM []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var addrs []net.IP
	for _, s := range ips {
		addrs = append(addrs, net.ParseIP(s))
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "leaf"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, IPAddresses: addrs}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.crt, &k.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

// countingApid answers MachineService/Version and counts the calls it
// served.
type countingApid struct {
	machineapi.UnimplementedMachineServiceServer
	mu     sync.Mutex
	served int
}

func (s *countingApid) Version(context.Context, *emptypb.Empty) (*machineapi.VersionResponse, error) {
	s.mu.Lock()
	s.served++
	s.mu.Unlock()
	return &machineapi.VersionResponse{Messages: []*machineapi.Version{{Version: &machineapi.VersionInfo{Tag: "v1.14.6"}}}}, nil
}

// A learned address is verified as the credential's own endpoint is: a
// server whose certificate is of another CA, of the cluster's CA for
// another address, or of the cluster's CA with no address, is refused,
// and no call reaches it.
func TestALearnedAddressIsVerified(t *testing.T) {
	ca := newTestCA(t, "os ca")
	other := newTestCA(t, "other ca")
	clientCert, clientKey := ca.leaf(t, 4, x509.ExtKeyUsageClientAuth)
	cases := map[string]func() ([]byte, []byte){
		"another CA":              func() ([]byte, []byte) { return other.leaf(t, 2, x509.ExtKeyUsageServerAuth, "127.0.0.1") },
		"the CA, another address": func() ([]byte, []byte) { return ca.leaf(t, 2, x509.ExtKeyUsageServerAuth, "127.0.0.2") },
		"the CA, no address":      func() ([]byte, []byte) { return ca.leaf(t, 2, x509.ExtKeyUsageServerAuth) },
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			cert, key := mk()
			pair, err := tls.X509KeyPair(cert, key)
			if err != nil {
				t.Fatal(err)
			}
			pool := x509.NewCertPool()
			pool.AddCert(ca.crt)
			srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
				Certificates: []tls.Certificate{pair}, ClientCAs: pool,
				ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13,
			})))
			served := &countingApid{}
			machineapi.RegisterMachineServiceServer(srv, served)
			lis, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go srv.Serve(lis) //nolint:errcheck
			t.Cleanup(srv.Stop)

			b64 := base64.StdEncoding.EncodeToString
			file := filepath.Join(t.TempDir(), "talosconfig")
			y := fmt.Sprintf("context: pod\ncontexts:\n  pod:\n    endpoints:\n      - talos.default.invalid\n    ca: %s\n    crt: %s\n    key: %s\n",
				b64(ca.pem), b64(clientCert), b64(clientKey))
			if err := os.WriteFile(file, []byte(y), 0o600); err != nil {
				t.Fatal(err)
			}
			e := &TalosEndpoints{port: lis.Addr().(*net.TCPAddr).Port}
			e.mu.Lock()
			e.addrs = addrs("127.0.0.1")
			e.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			r, err := OpenTalos(ctx, file, "", e, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close() //nolint:errcheck
			_, err = r.Version(ctx, "127.0.0.1")
			served.mu.Lock()
			n := served.served
			served.mu.Unlock()
			if err == nil || n != 0 {
				t.Fatalf("a server whose certificate does not verify was used: err=%v, %d calls served", err, n)
			}
		})
	}
}
