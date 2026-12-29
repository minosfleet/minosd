package talosaccess

import (
	"context"
	"crypto/x509"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"k8s.io/client-go/kubernetes"
)

// kubeStand is a machine and an API server that takes its Kubernetes CA.
type kubeStand struct {
	clk *clock
	f   *fakeMachined
	api *fakeAPIServer
	a   *Access
	cfg config.Provider
}

func newKubeStand(t *testing.T, nodeName string) *kubeStand {
	t.Helper()
	// The cluster's CA is made first: its life starts when it is made, and
	// the machine's clock runs after it.
	cfg := generated(t, machine.TypeControlPlane)
	clk := newClock()
	clk.add(time.Second)
	f := startMachined(t, clk, cfg, nodeName)
	api := startAPIServer(t, clk, issuingCA(t, cfg))
	a := f.access()
	a.kubeAt = api.srv.URL
	return &kubeStand{clk: clk, f: f, api: api, a: a, cfg: cfg}
}

// The certificate as the API server sees it, against the requirement: the
// subject minosd-agent:<the machine's node name>, the build's groups (in
// groups_*_test.go), fifteen minutes from NotBefore to NotAfter, NotAfter
// no later than fifteen minutes after the signing, for client
// authentication only, not a CA, signed by the cluster's issuing CA.
func TestTheKubernetesCertificateIsTheAgentsAloneForFifteenMinutes(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	signedAt := s.clk.now()
	if err := s.a.Kubernetes(ctxT(t), listNodes); err != nil {
		t.Fatalf("Kubernetes: %v", err)
	}
	seen := s.api.lastSeen()
	if seen.cn != "minosd-agent:cp-1" {
		t.Errorf("CN %q; want minosd-agent:cp-1", seen.cn)
	}
	// As a set: DER sorts the values of the organisation.
	if !equalStrings(sorted(seen.groups), sorted(wantGroups)) {
		t.Errorf("groups %v; want %v", seen.groups, wantGroups)
	}
	for _, g := range seen.groups {
		if len(g) >= 7 && g[:7] == "system:" {
			t.Errorf("a system group: %q", g)
		}
	}
	leaf := seen.leaf
	if got := leaf.NotAfter.Sub(leaf.NotBefore); got != 15*time.Minute {
		t.Errorf("life %v; want 15m0s", got)
	}
	if leaf.NotAfter.After(signedAt.Add(15 * time.Minute)) {
		t.Errorf("NotAfter %v is later than 15 minutes after the signing at %v", leaf.NotAfter, signedAt)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("extended key usage %v; want client authentication only", leaf.ExtKeyUsage)
	}
	if leaf.IsCA {
		t.Error("the certificate is a CA")
	}
	ca := issuingCA(t, s.cfg)
	if err := leaf.CheckSignatureFrom(ca.crt); err != nil {
		t.Errorf("not signed by the cluster's issuing CA: %v", err)
	}
}

func sorted(s []string) []string {
	s = append([]string(nil), s...)
	sort.Strings(s)
	return s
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

// The name is the machine's: one Kubernetes would not give a node is
// refused, and nothing is signed.
func TestANodeNameThatIsNotANameIsRefused(t *testing.T) {
	for _, name := range []string{"", "cp-1,O=system:masters", "CP_1", "a/b", "minosd-agent:cp-1"} {
		s := newKubeStand(t, name)
		err := s.a.Kubernetes(ctxT(t), listNodes)
		if !errors.Is(err, ErrNodeName) {
			t.Errorf("node name %q: err %v; want ErrNodeName", name, err)
		}
		if n := len(s.api.serials()); n != 0 {
			t.Errorf("node name %q: the API server saw %d certificates", name, n)
		}
	}
}

// A worker holds no issuing CA: nothing is signed.
func TestAWorkerSignsNothing(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeWorker), "w-1")
	a := f.access()
	if err := a.Kubernetes(ctxT(t), listNodes); !errors.Is(err, ErrNoIssuingCA) {
		t.Errorf("err %v; want ErrNoIssuingCA", err)
	}
}

// Half of fifteen minutes from NotBefore, which lies a minute before the
// signing: no new certificate before 6m30s after the signing, a new one and
// a new connection at 6m30s.
func TestTheKubernetesCertificateIsRenewedAtHalfItsLifeOnANewClient(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	s.clk.add(6*time.Minute + 29*time.Second)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	if n, h := len(s.api.serials()), s.api.tlsHandshakes(); n != 1 || h != 1 {
		t.Fatalf("at 6m29s: %d certificates, %d handshakes; want 1 and 1", n, h)
	}
	s.clk.add(time.Second)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	if n, h := len(s.api.serials()), s.api.tlsHandshakes(); n != 2 || h != 2 {
		t.Errorf("at 6m30s: %d certificates, %d handshakes; want 2 and 2", n, h)
	}
}

// A refusal of the certificate (401): the configuration is read once more, a
// new certificate signed, the call run once more on a new client.
func TestARefusedKubernetesCertificateIsSignedAgainOnce(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	first := s.api.lastSeen().serial
	s.api.mu.Lock()
	s.api.revoked[first] = true
	s.api.mu.Unlock()
	runs := 0
	err := s.a.Kubernetes(ctx, func(ctx context.Context, cs kubernetes.Interface) error { runs++; return listNodes(ctx, cs) })
	if err != nil {
		t.Fatalf("after the refusal: %v", err)
	}
	if reads := s.f.configReads(); runs != 2 || reads != 2 {
		t.Errorf("%d runs, %d configuration reads; want 2 and 2", runs, reads)
	}
	// Refused again: reported after one more signing.
	s.api.mu.Lock()
	s.api.refuseAll = true
	s.api.mu.Unlock()
	runs = 0
	err = s.a.Kubernetes(ctx, func(ctx context.Context, cs kubernetes.Interface) error { runs++; return listNodes(ctx, cs) })
	if !errors.Is(err, ErrKubeRefused) {
		t.Fatalf("err %v; want ErrKubeRefused", err)
	}
	if reads := s.f.configReads(); runs != 2 || reads != 3 {
		t.Errorf("%d runs, %d configuration reads; want 2 and 3", runs, reads)
	}
}

// The Kubernetes CA changed in the middle: the API server presents and
// takes the new CA, the machine configuration carries it; the call meets a
// TLS refusal, the configuration is read again and the call passes.
func TestAKubernetesCAChangedInTheMiddleIsReadAgain(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	next := generated(t, machine.TypeControlPlane)
	s.clk.add(time.Minute) // the rotation comes after the new CA is made
	s.f.replaceConfig(next)
	s.api.rotate(issuingCA(t, next))
	s.api.srv.CloseClientConnections()
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatalf("after the rotation: %v", err)
	}
	if reads := s.f.configReads(); reads != 2 {
		t.Errorf("%d configuration reads; want 2", reads)
	}
	if err := s.api.lastSeen().leaf.CheckSignatureFrom(issuingCA(t, next).crt); err != nil {
		t.Errorf("the certificate is not of the new CA: %v", err)
	}
}

// The API server away: the class of the failure, nothing signed again; the
// Talos side goes on.
func TestTheAPIServerAwayIsReportedAndTalosGoesOn(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	s.api.srv.Close()
	if err := s.a.Kubernetes(ctx, listNodes); !errors.Is(err, ErrKubeAway) {
		t.Fatalf("err %v; want ErrKubeAway", err)
	}
	if reads := s.f.configReads(); reads != 1 {
		t.Errorf("%d configuration reads; want 1: nothing is signed for a server that is away", reads)
	}
	if err := s.a.Talos(ctx, version); err != nil {
		t.Errorf("Talos with the API server away: %v", err)
	}
}

// A clock set back before the certificate's NotBefore signs a new one.
func TestAClockSetBackSignsAgain(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	// The machine's clock runs two hours after the cluster's CA was made,
	// so that an hour back is still inside the CA's life.
	s.clk.add(2 * time.Hour)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	s.clk.add(-time.Hour)
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	if reads := s.f.configReads(); reads != 2 {
		t.Errorf("%d configuration reads; want 2", reads)
	}
}

// Callers at once share one signing.
func TestCallersAtOnceShareOneSigning(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx := ctxT(t)
	errs := make(chan error, 8)
	for range 8 {
		go func() { errs <- s.a.Kubernetes(ctx, listNodes) }()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if reads := s.f.configReads(); reads != 1 {
		t.Errorf("%d configuration reads; want 1", reads)
	}
}

// A cancelled context signs nothing.
func TestACancelledContextSignsNothing(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.a.Kubernetes(ctx, listNodes); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v; want context.Canceled", err)
	}
	if reads := s.f.configReads(); reads != 0 {
		t.Errorf("%d configuration reads; want 0", reads)
	}
}

// Where the agent dials: KubePrism on the machine when it is on, else the
// cluster's endpoint.
func TestTheAPIServerIsKubePrismOrTheClusterEndpoint(t *testing.T) {
	host, _, ok := apiServerOf(generated(t, machine.TypeControlPlane))
	if !ok || host != "https://127.0.0.1:7445" {
		t.Errorf("with KubePrism: %q, %v; want https://127.0.0.1:7445", host, ok)
	}
	bare, err := configloader.NewFromBytes([]byte("version: v1alpha1\nmachine:\n  type: worker\ncluster:\n  controlPlane:\n    endpoint: https://cp.example:6443\n"))
	if err != nil {
		t.Fatal(err)
	}
	host, _, ok = apiServerOf(bare)
	if !ok || host != "https://cp.example:6443" {
		t.Errorf("without KubePrism: %q, %v; want https://cp.example:6443", host, ok)
	}
}
