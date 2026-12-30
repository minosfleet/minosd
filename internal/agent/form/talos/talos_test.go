package talos

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sx509 "github.com/siderolabs/crypto/x509"
	"github.com/siderolabs/talos/pkg/machinery/config"
	coreconfig "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	k8sdoc "github.com/siderolabs/talos/pkg/machinery/config/types/k8s"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/pemutils"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// The digest key is HKDF-SHA256 as the requirement writes it, the
// generation and a digest of the key as observe writes them. The values
// were computed outside this code, by a Python script of the standard
// library (hmac, hashlib) that writes RFC 5869 out by hand and was itself
// checked on the RFC's test case A.1 first:
//
//	key = HKDF(ikm=secret, salt=cluster id, info="minosd digest key v1\0"+hub id, 32)
//	gen = HMAC-SHA256(key, "minosd-observe/v1 generation")[:8], as hex
//	digest = HMAC-SHA256(key, "minosd-observe/v1\0talos/version\0version.tag\0v1.15.0")
//
// The secret is a text of no cluster.
func TestTheDigestKeyIsHKDFOfTheClusterSecret(t *testing.T) {
	const secret = "minosd test: a cluster secret of no cluster"
	for _, c := range []struct {
		id, hub, gen, digest string
	}{
		{"minosd-test-cluster-id", "cl-1", "baef8123dd02d442", "c419c2f5df7c5f32e2dffb35f642743dc7e41bc45c1015a8b384c293c0c8f5de"},
		{"minosd-test-cluster-id", "cl-2", "06beec252dcffde1", "71e9f2cb24fa964d3b527f4a6dc7bc873d9338efc6f30f47b4f2c195a0e29716"},
		{"minosd-test-cluster-id-2", "cl-1", "eaae6fff85d1537b", "09c2723f5e90c9c4243ca5dcbf34ef2a5ad7c1b2945be7ff3ec2926dc967a4f5"},
	} {
		k, err := derive(c.id, secret, c.hub)
		if err != nil {
			t.Fatal(err)
		}
		if k.Gen() != c.gen {
			t.Errorf("%s at %s: generation %s, want %s", c.id, c.hub, k.Gen(), c.gen)
		}
		d := k.Digest("talos/version", "version.tag", []byte("v1.15.0"))
		if got := hex.EncodeToString(d.Digest[:]); got != c.digest || d.KeyGen != c.gen {
			t.Errorf("%s at %s: digest %s of %s, want %s", c.id, c.hub, got, d.KeyGen, c.digest)
		}
	}
}

// keyOf is the digest key the form derives on a machine of cfg.
func keyOf(t *testing.T, cfg config.Provider, hub string) *observe.Key {
	t.Helper()
	f, err := New(newMachine(t, cfg, "cp-1"), hub, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	k, err := keyStore{f: f}.Key(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func digestOf(k *observe.Key) observe.Value {
	return k.Digest("talos/version", "version.tag", []byte("v1.15.0"))
}

// One cluster gives one key on every control plane: two control planes of
// one secrets bundle, one of them with the cluster's identity in the old
// field of the configuration (a cluster from before Talos 1.14), send
// digests that compare. Two clusters never share one, nor one cluster
// attached under two ids.
func TestOneClusterGivesOneKeyAndTwoNever(t *testing.T) {
	b := bundle(t)
	cp1 := controlPlane(t, b, config.TalosVersion1_15)
	cp2 := controlPlane(t, b, config.TalosVersion1_15)
	old := controlPlane(t, b, config.TalosVersion1_13)
	if old.RawV1Alpha1().ClusterConfig.ClusterSecret == "" { //nolint:staticcheck // the old field is what is tried
		t.Fatal("the 1.13 contract's configuration holds no secret in the old field: the case is not what it says")
	}
	k1, k2, k3 := keyOf(t, cp1, "cl-1"), keyOf(t, cp2, "cl-1"), keyOf(t, old, "cl-1")
	if k1.Gen() != k2.Gen() || k1.Gen() != k3.Gen() || digestOf(k1) != digestOf(k2) || digestOf(k1) != digestOf(k3) {
		t.Errorf("one cluster gives generations %s, %s, %s", k1.Gen(), k2.Gen(), k3.Gen())
	}
	other := keyOf(t, controlPlane(t, bundle(t), config.TalosVersion1_15), "cl-1")
	again := keyOf(t, cp1, "cl-2")
	for name, k := range map[string]*observe.Key{"another cluster": other, "the cluster under another id": again} {
		if k.Gen() == k1.Gen() || digestOf(k).Digest == digestOf(k1).Digest {
			t.Errorf("%s shares the key", name)
		}
	}
	// The hub's rule for a generation (the link's names) and the agent's
	// own for a key it keeps, written out here from the requirement.
	hub := regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	own := regexp.MustCompile(`^[0-9a-f]{16}$`)
	for _, k := range []*observe.Key{k1, other, again} {
		if !hub.MatchString(k.Gen()) || !own.MatchString(k.Gen()) {
			t.Errorf("the generation %q breaks the hub's rule", k.Gen())
		}
	}
}

// Without the cluster's identity no key is derived, and a secret too short
// is refused; the errors say so in words and quote nothing.
func TestNoKeyWithoutTheClusterIdentity(t *testing.T) {
	b := bundle(t)
	cfg := controlPlane(t, b, config.TalosVersion1_13)
	none, err := cfg.PatchV1Alpha1(func(c *v1alpha1.Config) error {
		c.ClusterConfig.ClusterID, c.ClusterConfig.ClusterSecret = "", "" //nolint:staticcheck // the old field
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := New(newMachine(t, none, "cp-1"), "cl-1", t.TempDir())
	if _, err := (keyStore{f: f}).Key(context.Background()); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("without an identity: %v", err)
	}
	short := strings.Repeat("s", minSecret-1)
	if _, err := derive("id", short, "cl-1"); !errors.Is(err, ErrWeakSecret) || strings.Contains(err.Error(), short) {
		t.Errorf("a short secret: %v", err)
	}
	if _, err := derive("", canary+canary, "cl-1"); !errors.Is(err, ErrNoIdentity) {
		t.Errorf("no cluster id: %v", err)
	}
	if k, err := derive("id", canary+canary, "cl-1"); err != nil || strings.Contains(k.String(), canary) {
		t.Errorf("a key of a long secret: %v", err)
	}
}

// A read the machine refuses is a class of failure, without Talos's text.
func TestAFailedReadSaysNoText(t *testing.T) {
	m := newMachine(t, controlPlane(t, bundle(t), config.TalosVersion1_15), "cp-1")
	m.refuse.Store(true)
	for name, machine := range map[string]Machine{"refused": m, "failed": failingMachine{}} {
		f, _ := New(machine, "cl-1", t.TempDir())
		_, err := (keyStore{f: f}).Key(context.Background())
		_, err2 := f.Self()
		if !errors.Is(err, ErrRead) || !errors.Is(err2, ErrNodeName) {
			t.Errorf("%s: %v, %v", name, err, err2)
		}
		for _, e := range []error{err, err2} {
			if e != nil && strings.Contains(e.Error(), canary) {
				t.Errorf("%s: the error quotes the machine: %v", name, e)
			}
		}
		if f.ClusterCA() != nil {
			t.Errorf("%s: digests of a configuration not read", name)
		}
	}
}

// derOf is the DER of each certificate of a PEM text, decoded here.
func derOf(t *testing.T, b []byte) (out [][]byte) {
	t.Helper()
	for {
		var blk *pem.Block
		if blk, b = pem.Decode(b); blk == nil {
			return out
		}
		out = append(out, blk.Bytes)
	}
}

// newCAPEM is a CA certificate made by the test, as PEM, with its DER.
func newCAPEM(t *testing.T, cn string) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), der
}

func sumOf(ders ...[]byte) []string {
	var out []string
	for _, d := range ders {
		s := sha256.Sum256(d)
		out = append(out, hex.EncodeToString(s[:]))
	}
	slices.Sort(out)
	return out
}

// The cluster's identity digests are those a pod's agent of the same
// cluster sends: Talos writes the pod's CA file as its accepted CAs joined
// (pemutils.JoinCertificates, the file the controller manager publishes to
// every pod), and the pod's agent digests that file (clusterca.OfPod). By
// hand besides: the SHA-256 of each CA certificate's DER, sorted. For one
// CA, and for one with two more accepted, as during a rotation, in both
// places a configuration keeps them: the document of Talos 1.15's
// contract and the field of before.
func TestTheClusterCAIsWhatAPodOfTheClusterSends(t *testing.T) {
	b := bundle(t)
	doc := controlPlane(t, b, config.TalosVersion1_15)
	old := controlPlane(t, b, config.TalosVersion1_13)
	extra1, der1 := newCAPEM(t, "old one")
	extra2, der2 := newCAPEM(t, "older one")
	oldRotating, err := old.PatchV1Alpha1(func(c *v1alpha1.Config) error {
		c.ClusterConfig.ClusterAcceptedCAs = append(c.ClusterConfig.ClusterAcceptedCAs,
			&sx509.PEMEncodedCertificate{Crt: extra1}, &sx509.PEMEncodedCertificate{Crt: extra2})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var docs []coreconfig.Document
	found := 0
	for _, d := range doc.Documents() {
		if ca, ok := d.(*k8sdoc.KubeAPIServerCAConfigV1Alpha1); ok {
			ca = ca.Clone().(*k8sdoc.KubeAPIServerCAConfigV1Alpha1)
			ca.APIAcceptedCAs = append(ca.APIAcceptedCAs, string(extra1), string(extra2))
			d, found = ca, found+1
		}
		docs = append(docs, d)
	}
	if found != 1 {
		t.Fatalf("%d documents of the API servers' CA in the 1.15 configuration", found)
	}
	docRotating, err := container.New(docs...)
	if err != nil {
		t.Fatal(err)
	}
	issuing := derOf(t, doc.K8sAPIServerCAConfig().IssuingCA().Crt)
	if len(issuing) != 1 {
		t.Fatalf("%d certificates in the issuing CA", len(issuing))
	}
	for name, c := range map[string]struct {
		cfg    config.Provider
		byHand []string
	}{
		"one CA, in its document":       {doc, sumOf(issuing[0])},
		"one CA, in the old field":      {old, sumOf(issuing[0])},
		"three accepted, in a document": {docRotating, sumOf(issuing[0], der1, der2)},
		"three accepted, the old field": {oldRotating, sumOf(issuing[0], der1, der2)},
	} {
		f, _ := New(newMachine(t, c.cfg, "cp-1"), "cl-1", t.TempDir())
		got := f.ClusterCA()
		pods := clusterca.Digests(pemutils.JoinCertificates(c.cfg.K8sAPIServerCAConfig().AcceptedCAs()))
		if !slices.Equal(got, pods) || !slices.Equal(got, c.byHand) {
			t.Errorf("%s: the form says %v, a pod %v, by hand %v", name, got, pods, c.byHand)
		}
	}
}

// The process's name is the machine's node name as Talos holds it, and a
// random part; a name Kubernetes would not give a node is refused.
func TestTheNodeNameComesFromTheMachine(t *testing.T) {
	cfg := controlPlane(t, bundle(t), config.TalosVersion1_15)
	f, _ := New(newMachine(t, cfg, "cp-1.example"), "cl-1", t.TempDir())
	a, err := f.Self()
	b, err2 := f.Self()
	if err != nil || err2 != nil || a == b ||
		!regexp.MustCompile(`^cp-1\.example_[0-9a-f]{16}$`).MatchString(a) {
		t.Errorf("Self: %q, %q, %v, %v", a, b, err, err2)
	}
	for _, bad := range []string{"", "CP_1", strings.Repeat("a", 254)} {
		f, _ := New(newMachine(t, cfg, bad), "cl-1", t.TempDir())
		if _, err := f.Self(); !errors.Is(err, ErrNodeName) {
			t.Errorf("the node name %q: %v", bad, err)
		}
	}
	random = func([]byte) (int, error) { return 0, errors.New("no") }
	defer func() { random = rand.Read }()
	if _, err := f.Self(); err == nil {
		t.Error("a name without its random part")
	}
}

func TestNewRefusesWhatItCannotUse(t *testing.T) {
	if _, err := New(nil, "cl-1", "/x"); err == nil {
		t.Error("no machine")
	}
	if _, err := New(failingMachine{}, "", "/x"); err == nil {
		t.Error("no cluster id")
	}
}

// oversized is cfg with one file in it whose content alone is one byte
// over the agent's bound of a machine's configuration.
func oversized(t *testing.T, cfg config.Provider) config.Provider {
	t.Helper()
	big, err := cfg.PatchV1Alpha1(func(c *v1alpha1.Config) error {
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
	return big
}

// A configuration larger than the agent's bound is refused, by its own
// class, and nothing is derived from it: no key, no CA. The same machine's
// configuration within the bound gives both.
func TestAConfigurationOverTheBoundGivesNothing(t *testing.T) {
	cp := controlPlane(t, bundle(t), config.TalosVersion1_15)
	big := oversized(t, cp)
	if raw, err := big.Bytes(); err != nil || len(raw) <= observe.MaxConfigBytes {
		t.Fatalf("the large configuration is %d bytes (%v): the case is not what it says", len(raw), err)
	}
	f, _ := New(newMachine(t, big, "cp-1"), "cl-1", t.TempDir())
	k, err := keyStore{f: f}.Key(context.Background())
	if !errors.Is(err, ErrConfigTooLarge) || errors.Is(err, ErrConfigUnreadable) || k != nil {
		t.Errorf("a key of a configuration over the bound: %v, %v", k, err)
	}
	if err != nil && (strings.Contains(err.Error(), "aaaa") || strings.Contains(err.Error(), canary)) {
		t.Errorf("the error quotes the configuration: %v", err)
	}
	if ds := f.ClusterCA(); ds != nil {
		t.Errorf("digests of a configuration over the bound: %v", ds)
	}
	within, _ := New(newMachine(t, cp, "cp-1"), "cl-1", t.TempDir())
	if k, err := (keyStore{f: within}).Key(context.Background()); err != nil || k == nil {
		t.Errorf("the configuration within the bound: %v", err)
	}
	if within.ClusterCA() == nil {
		t.Error("no digests of the configuration within the bound")
	}
}

// agentDocs are the agent's own four documents, as the owner adds them to
// a control plane's configuration.
const agentDocs = `---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: minosd-agent
provisioning:
  diskSelector:
    match: system_disk
  maxSize: 100MiB
---
apiVersion: v1alpha1
kind: ContainerConfig
name: minosd-agent
image: ghcr.io/minosfleet/minosd-agent:v0.0.0
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: minosd-agent-manage
provisioning:
  diskSelector:
    match: system_disk
  maxSize: 100MiB
---
apiVersion: v1alpha1
kind: ContainerConfig
name: minosd-agent-manage
image: ghcr.io/minosfleet/minosd-agent:v0.0.0
`

// The agent's own documents change nothing the form derives: a machine
// with them gives the key and the CA digests of the same machine without
// them, and the configuration is read, not refused.
func TestTheAgentsDocumentsChangeNothingDerived(t *testing.T) {
	cp := controlPlane(t, bundle(t), config.TalosVersion1_15)
	raw, err := cp.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	plain, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	withDocs, err := configloader.NewFromBytes(append(slices.Clone(raw), agentDocs...), configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	if n, m := len(withDocs.Documents()), len(plain.Documents()); n != m+4 {
		t.Fatalf("%d documents with the agent's, %d without: the case is not what it says", n, m)
	}
	k1, k2 := keyOf(t, plain, "cl-1"), keyOf(t, withDocs, "cl-1")
	if k1.Gen() != k2.Gen() || digestOf(k1) != digestOf(k2) {
		t.Errorf("the agent's documents change the key: %s, %s", k1.Gen(), k2.Gen())
	}
	f1, _ := New(newMachine(t, plain, "cp-1"), "cl-1", t.TempDir())
	f2, _ := New(newMachine(t, withDocs, "cp-1"), "cl-1", t.TempDir())
	d1, d2 := f1.ClusterCA(), f2.ClusterCA()
	if d1 == nil || !slices.Equal(d1, d2) {
		t.Errorf("the agent's documents change the CA digests: %v, %v", d1, d2)
	}
}
