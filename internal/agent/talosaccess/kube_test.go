package talosaccess

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/minosfleet/minosd/internal/agent/observe"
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
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("key usage %v; want digital signature only", leaf.KeyUsage)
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

// noCAKeyIn holds that an error carries no form of the cluster's CA key.
func noCAKeyIn(t *testing.T, cfg config.Provider, err error) {
	t.Helper()
	if err == nil {
		return
	}
	ic := cfg.K8sAPIServerCAConfig().IssuingCA()
	b, _ := pem.Decode(ic.Key)
	if b == nil {
		t.Fatal("the CA key of the configuration does not decode: the check is not looking")
	}
	for _, c := range []string{base64.StdEncoding.EncodeToString(b.Bytes)[:40], hex.EncodeToString(b.Bytes)[:40], string(ic.Key[:40])} {
		if strings.Contains(err.Error(), c) {
			t.Errorf("the error carries the cluster's CA key")
		}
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
		noCAKeyIn(t, s.cfg, err)
		if n := len(s.api.serials()); n != 0 {
			t.Errorf("node name %q: the API server saw %d certificates", name, n)
		}
	}
}

// A configuration larger than the bound every reader of a machine's
// configuration in the agent keeps is refused by its own class, and
// nothing is signed: the API server sees no certificate.
func TestAConfigurationOverTheBoundSignsNothing(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	big, err := s.cfg.PatchV1Alpha1(func(c *v1alpha1.Config) error {
		c.MachineConfig.MachineFiles = append(c.MachineConfig.MachineFiles, &v1alpha1.MachineFile{
			FileContent:     strings.Repeat("a", observe.MaxConfigBytes+1),
			FilePermissions: 0o644,
			FilePath:        "/var/minosd-test/large",
			FileOp:          "create",
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := big.Bytes(); err != nil || len(raw) <= observe.MaxConfigBytes {
		t.Fatalf("the large configuration is %d bytes (%v): the case is not what it says", len(raw), err)
	}
	s.f.replaceConfig(big)
	err = s.a.Kubernetes(ctxT(t), listNodes)
	if !errors.Is(err, ErrConfigTooLarge) {
		t.Errorf("err %v; want ErrConfigTooLarge", err)
	}
	noCAKeyIn(t, s.cfg, err)
	if err != nil && strings.Contains(err.Error(), "aaaa") {
		t.Errorf("the error quotes the configuration: %v", err)
	}
	if n := len(s.api.serials()); n != 0 {
		t.Errorf("the API server saw %d certificates", n)
	}
}

// A configuration whose text cannot be had has no size to bound: the
// signing refuses it by its own class, and nothing is signed. Talos's
// wire always carries the text, so the case is given to the signing past
// the read: a read-only container of the machine's own documents without
// its bytes, which Talos's library makes.
func TestAConfigurationWithoutTextSignsNothing(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	noText, err := container.NewReadonly(nil, s.cfg.Documents()...)
	if err != nil {
		t.Fatal(err)
	}
	if noText.K8sAPIServerCAConfig() == nil || noText.K8sAPIServerCAConfig().IssuingCA() == nil {
		t.Fatal("the configuration without text holds no issuing CA: the case is not what it says")
	}
	e, err := s.a.signFor(noText, "cp-1")
	if !errors.Is(err, ErrConfigNoText) || e != nil {
		t.Errorf("err %v, an entry %v; want ErrConfigNoText and none", err, e != nil)
	}
	noCAKeyIn(t, s.cfg, err)
	if e != nil {
		// What a signed entry would let reach the API server.
		_, _ = e.kube.CoreV1().Nodes().List(ctxT(t), metav1.ListOptions{})
	}
	if n := len(s.api.serials()); n != 0 {
		t.Errorf("the API server saw %d certificates", n)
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
	first := s.a.heldKube()
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a second signing", func() bool { return s.f.configReads() == 2 && s.a.heldKube() != first })
	if err := s.a.Kubernetes(ctx, listNodes); err != nil {
		t.Fatal(err)
	}
	if n, h := len(s.api.serials()), s.api.tlsHandshakes(); n != 2 || h != 2 {
		t.Errorf("at 6m30s: %d certificates, %d handshakes; want 2 and 2", n, h)
	}
}

// A refusal of the certificate (401): the configuration is read once more, a
// new certificate signed, the call run once more on a new client; a second
// refusal within renewFloor is returned without a signing, one after it
// signs again.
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
	// Refused again, after renewFloor: reported after one more signing.
	s.clk.add(renewFloor)
	s.api.mu.Lock()
	s.api.refuseAll = true
	s.api.mu.Unlock()
	runs = 0
	count := func(ctx context.Context, cs kubernetes.Interface) error { runs++; return listNodes(ctx, cs) }
	err = s.a.Kubernetes(ctx, count)
	if !errors.Is(err, ErrKubeRefused) {
		t.Fatalf("err %v; want ErrKubeRefused", err)
	}
	if reads := s.f.configReads(); runs != 2 || reads != 3 {
		t.Errorf("%d runs, %d configuration reads; want 2 and 3", runs, reads)
	}
	// Within renewFloor a refusal is reported without a signing.
	for range 20 {
		runs = 0
		if err := s.a.Kubernetes(ctx, count); !errors.Is(err, ErrKubeRefused) || runs != 1 {
			t.Fatalf("within the floor: err %v, %d runs; want ErrKubeRefused after 1", err, runs)
		}
	}
	if reads := s.f.configReads(); reads != 3 {
		t.Errorf("within the floor: %d configuration reads; want 3", reads)
	}
	s.clk.add(renewFloor)
	_ = s.a.Kubernetes(ctx, count)
	if reads := s.f.configReads(); reads != 4 {
		t.Errorf("after the floor: %d configuration reads; want 4", reads)
	}
	noCAKeyIn(t, s.cfg, err)
}

// An API server whose certificate is not of the cluster's accepted CAs is
// refused, even when it would take the agent's certificate: it serves
// nothing.
func TestAnAPIServerOfAnotherCAIsRefused(t *testing.T) {
	cfg := generated(t, machine.TypeControlPlane)
	clk := newClock()
	clk.add(time.Second)
	f := startMachined(t, clk, cfg, "cp-1")
	api := startAPIServerPresenting(t, clk, issuingCA(t, cfg), newCA(t, "elsewhere"))
	a := f.access()
	a.kubeAt = api.srv.URL
	err := a.Kubernetes(ctxT(t), listNodes)
	if !errors.Is(err, ErrKubeRefused) {
		t.Errorf("err %v; want ErrKubeRefused", err)
	}
	if n := len(api.serials()); n != 0 {
		t.Errorf("the API server served %d requests; want 0", n)
	}
	if reads := f.configReads(); reads != 2 {
		t.Errorf("%d configuration reads; want 2", reads)
	}
}

// An error of fn that only quotes a TLS refusal (a webhook's 500, an error
// of fn's own) is not one: fn runs once, nothing is signed again.
func TestAKubernetesErrorThatQuotesTLSIsNotARefusal(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	for _, quoted := range []error{
		apierrors.NewInternalError(errors.New("failed calling webhook: x509: certificate signed by unknown authority")),
		errors.New("tls: bad certificate"),
	} {
		runs := 0
		err := s.a.Kubernetes(ctxT(t), func(context.Context, kubernetes.Interface) error { runs++; return quoted })
		if !errors.Is(err, quoted) || runs != 1 {
			t.Errorf("%v: err %v, %d runs; want fn's error after 1 run", quoted, err, runs)
		}
	}
	if reads := s.f.configReads(); reads != 1 {
		t.Errorf("%d configuration reads; want 1", reads)
	}
}

// A Close during a signing: the certificate made is not stored, the call
// returns ErrClosed.
func TestACloseDuringASigningStoresNothing(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	block := make(chan struct{})
	s.f.set(func() { s.f.blockGet = block })
	res := make(chan error, 1)
	go func() { res <- s.a.Kubernetes(ctxT(t), listNodes) }()
	eventually(t, "the configuration read asked", func() bool {
		s.f.mu.Lock()
		defer s.f.mu.Unlock()
		return len(s.f.socketCalls) > 0
	})
	s.a.Close()
	close(block)
	if err := recv(t, "the call", res); !errors.Is(err, ErrClosed) {
		t.Errorf("err %v; want ErrClosed", err)
	}
	if s.a.heldKube() != nil {
		t.Error("the certificate signed during Close is held")
	}
	if n := len(s.api.serials()); n != 0 {
		t.Errorf("the API server saw %d certificates; want 0", n)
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

// A panic of fn releases its hold on the certificate all the same.
func TestAPanicOfFnReleasesTheCertificate(t *testing.T) {
	s := newKubeStand(t, "cp-1")
	func() {
		defer func() { _ = recover() }()
		_ = s.a.Kubernetes(ctxT(t), func(context.Context, kubernetes.Interface) error { panic("fn") })
	}()
	s.a.mu.Lock()
	refs := s.a.kube.cur.refs
	s.a.mu.Unlock()
	if refs != 0 {
		t.Errorf("after a panic of fn the certificate is held %d times; want 0", refs)
	}
}

// An API server that refuses the agent's certificate in the handshake:
// crypto/tls hands the alert on inside a net.OpError, so the call reads as
// the API server away, and nothing is signed again.
func TestACertificateRefusedInTheHandshakeReadsAsAway(t *testing.T) {
	cfg := generated(t, machine.TypeControlPlane)
	clk := newClock()
	clk.add(time.Second)
	f := startMachined(t, clk, cfg, "cp-1")
	api := startAPIServerPresenting(t, clk, newCA(t, "elsewhere"), issuingCA(t, cfg))
	api.mu.Lock()
	api.inHandshake = true
	api.mu.Unlock()
	a := f.access()
	a.kubeAt = api.srv.URL
	if err := a.Kubernetes(ctxT(t), listNodes); !errors.Is(err, ErrKubeAway) {
		t.Errorf("err %v; want ErrKubeAway", err)
	}
	if reads := f.configReads(); reads != 1 {
		t.Errorf("%d configuration reads; want 1", reads)
	}
}
