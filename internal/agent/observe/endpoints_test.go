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
	"encoding/json"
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
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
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

// With learned addresses a client dials the context's own endpoint first,
// as the file names it, and then each learned address at Talos's port,
// IPv6 in brackets; with none learned the file's list stands alone.
func TestTheClientDialsTheContextsEndpointThenTheLearnedOnes(t *testing.T) {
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
	// A named context keeps its own endpoint first.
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
	if n := e.set(addrs("127.0.0.1", "::1", "0.0.0.0", "fe80::1", "ff02::1", "224.0.0.1", "169.254.1.1")); n != 0 || len(e.Addrs()) != 0 {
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

// apiReader is a reader of members that also reads the API servers'
// addresses.
type apiReader struct {
	*fakeTalos
	mu       sync.Mutex
	apiAddrs []netip.Addr
	apiErr   error
	apiReads int
}

func (r *apiReader) APIServerAddresses(context.Context) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.apiReads++
	return r.apiAddrs, r.apiErr
}

// Members of the control plane are learned, workers never; when the
// members list no control plane, the API servers' addresses are; a failed
// read keeps what was learned.
func TestLearnTakesControlPlanesOnly(t *testing.T) {
	members := []Member{
		{ID: "cp1", MachineType: "controlplane", Addresses: addrs("10.5.0.2", "fd00::2")},
		{ID: "cp0", MachineType: "init", Addresses: addrs("10.5.0.1")},
		{ID: "w1", MachineType: "worker", Addresses: addrs("10.5.0.10")},
		{ID: "w2", MachineType: "worker", ControlPlane: true, Addresses: addrs("10.5.0.11")},
	}
	r := &apiReader{fakeTalos: &fakeTalos{members: members}, apiAddrs: addrs("10.9.9.9")}
	e := &TalosEndpoints{}
	if n, err := e.Learn(context.Background(), r); n != 3 || err != nil {
		t.Fatalf("learn: %d %v", n, err)
	}
	if got, want := e.Addrs(), addrs("10.5.0.1", "10.5.0.2", "fd00::2"); !slices.Equal(got, want) {
		t.Errorf("learned %v, want %v", got, want)
	}
	if r.apiReads != 0 {
		t.Error("the API servers were read although the members named control planes")
	}

	// The member list fails: what was learned stays.
	r.membersEr = errors.New("LEAK-members-down")
	r.apiErr = errors.New("LEAK-api-down")
	if n, err := e.Learn(context.Background(), r); n != 0 || err == nil {
		t.Fatalf("a failed read: %d %v", n, err)
	}
	if len(e.Addrs()) != 3 {
		t.Errorf("a failed read changed the set: %v", e.Addrs())
	}

	// Discovery off: members list workers only, or none.
	r.membersEr, r.apiErr = nil, nil
	r.members = members[2:3]
	if n, err := e.Learn(context.Background(), r); n != 1 || err != nil {
		t.Fatalf("from the API servers: %d %v", n, err)
	}
	if got := e.Addrs(); !slices.Equal(got, addrs("10.9.9.9")) {
		t.Errorf("from the API servers: %v", got)
	}
	// And the API servers' read is empty: the set stays.
	r.apiAddrs = nil
	if n, _ := e.Learn(context.Background(), r); n != 0 || !slices.Equal(e.Addrs(), addrs("10.9.9.9")) {
		t.Errorf("an empty read: %d %v", n, e.Addrs())
	}
}

// A pass's member read refreshes the set with the control planes only,
// and the snapshot is the same with it or without it.
func TestAPassLearnsTheControlPlanes(t *testing.T) {
	cp, w := "10.0.0.2", "10.0.0.3"
	// One configuration of each kind for both passes: a generated one
	// carries fresh secrets, which would change the digests.
	cpConfig, wConfig := generatedConfig(t, machine.TypeControlPlane), generatedConfig(t, machine.TypeWorker)
	cluster := func() *fakeTalos {
		return &fakeTalos{
			members: []Member{
				{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: addrs(cp)},
				{ID: "w-1", Hostname: "w-1", MachineType: "worker", Addresses: addrs(w)},
			},
			versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, w: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}},
			configs:  map[string][]byte{cp: cpConfig, w: wConfig},
		}
	}
	key := testKey(t)
	plain, err := collector(cluster(), key).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	e := &TalosEndpoints{}
	c := collector(cluster(), key)
	c.Endpoints = e
	learning, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(e.Addrs(), addrs(cp)) {
		t.Errorf("a pass learned %v, want %v", e.Addrs(), addrs(cp))
	}
	a, _ := json.Marshal(plain)
	b, _ := json.Marshal(learning)
	if string(a) != string(b) {
		t.Error("the snapshot of a pass that learns differs from one that does not")
	}

	// Discovery off: the member list names no control plane; the pass reads
	// the API servers' addresses.
	f := cluster()
	f.members = f.members[1:]
	r := &apiReader{fakeTalos: f, apiAddrs: addrs("10.0.0.9")}
	c = &Collector{Open: func(context.Context) (TalosReader, error) { return r, nil }, Keys: StaticKey{key}, Endpoints: e}
	if _, err := c.Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.apiReads != 1 || !slices.Equal(e.Addrs(), addrs("10.0.0.9")) {
		t.Errorf("without control planes among the members: %d reads, %v", r.apiReads, e.Addrs())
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
	r := &apiReader{fakeTalos: &fakeTalos{membersEr: errors.New("LEAK-down")}, apiErr: errors.New("LEAK-down")}
	var mu sync.Mutex
	opened := 0
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clock := &timer{stop: cancel, limit: 4}
	e := &TalosEndpoints{}
	l := &Learner{Endpoints: e, Every: time.Hour, Retry: time.Minute, After: clock.after,
		Open: func(context.Context) (TalosReader, error) {
			mu.Lock()
			defer mu.Unlock()
			opened++
			if opened == 3 {
				// The third read succeeds, the fourth fails again.
				r.fakeTalos.membersEr = nil
				r.fakeTalos.members = []Member{{ID: "cp", MachineType: "controlplane", Addresses: addrs("10.5.0.2")}}
			}
			if opened == 4 {
				r.fakeTalos.membersEr = errors.New("LEAK-down")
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
		r, err := OpenTalos(ctx, file, "", e)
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
