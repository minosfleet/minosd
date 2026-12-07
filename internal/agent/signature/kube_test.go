package signature

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"strings"
	"testing"

	intoto "github.com/in-toto/attestation/go/v1"
)

// The real signatures of three images a Kubernetes upgrade moves to, read
// on 2026-12-07: the ".sig" tags of registry.k8s.io/kube-apiserver v1.37.3
// (two layers, the staging identity's and the promoter's, neither with a
// certificate chain) and registry.k8s.io/kube-proxy v1.36.0 (the same two,
// each with a chain), both of the image list's digest, and the Sigstore
// bundle of ghcr.io/siderolabs/kubelet v1.37.3 under its referrers tag.
const (
	apiserverDigest = "sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773"
	proxyDigest     = "sha256:0585504d29fee419791fdbc36c88a9d39773376a565d6f0c688673243df139fc"
	kubeletDigest   = "sha256:d837231da0e02845b07752a2d12d9bba5086afb8dc4850926862015dcdef8eea"
	apiserverRepo   = "registry.k8s.io/kube-apiserver"
	proxyRepo       = "registry.k8s.io/kube-proxy"
	kubeletBundle   = "testdata/kube/kubelet-v1.37.3.sigstore.json"
	// The promoter's layer of each ".sig" tag; the other is staging's.
	apiserverTrust = "508f9232f4814388103415a02c414e60c2b9d0958a41bba2fcc493015eea0267"
	proxyTrust     = "ccb283e3d8543ffa79bc75730c821aa4eca539d369d09caa61676186963c4954"
)

// sigLayers are the layers of a recorded ".sig" tag, each with its payload,
// keyed by the layer's digest hex, in the manifest's order.
func sigLayers(t *testing.T, image string) ([]string, map[string]LegacyLayer) {
	t.Helper()
	var m struct {
		Layers []struct {
			MediaType   string            `json:"mediaType"`
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(read(t, "testdata/kube/"+image+".sig.json"), &m); err != nil {
		t.Fatal(err)
	}
	var order []string
	out := map[string]LegacyLayer{}
	for _, l := range m.Layers {
		if l.MediaType != "application/vnd.dev.cosign.simplesigning.v1+json" {
			t.Fatalf("a layer of type %s", l.MediaType)
		}
		h := strings.TrimPrefix(l.Digest, "sha256:")
		order = append(order, h)
		out[h] = LegacyLayer{Payload: read(t, "testdata/kube/"+image+"."+h+".payload"), Annotations: l.Annotations}
	}
	return order, out
}

func allLayers(t *testing.T, image string) []LegacyLayer {
	t.Helper()
	order, ls := sigLayers(t, image)
	var out []LegacyLayer
	for _, h := range order {
		out = append(out, ls[h])
	}
	return out
}

// otherLayers are the layers of image other than its promoter's.
func otherLayers(t *testing.T, image, trust string) []LegacyLayer {
	t.Helper()
	order, ls := sigLayers(t, image)
	var out []LegacyLayer
	for _, h := range order {
		if h != trust {
			out = append(out, ls[h])
		}
	}
	if len(out) != len(order)-1 {
		t.Fatalf("%s: the promoter's layer is not among %v", image, order)
	}
	return out
}

func kubeChecker(t *testing.T) *KubeChecker {
	t.Helper()
	c, err := NewKube()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// edited is a copy of l with fn applied to its annotations.
func edited(l LegacyLayer, fn func(map[string]string)) LegacyLayer {
	a := maps.Clone(l.Annotations)
	fn(a)
	return LegacyLayer{Payload: bytes.Clone(l.Payload), Annotations: a}
}

// The promoter's signatures of the control-plane images pass for exactly
// their list digests, and Sidero Labs' of the kubelet for its index digest,
// against the root built into the agent, offline.
func TestTheKubernetesSignaturesPass(t *testing.T) {
	c := kubeChecker(t)
	if w := c.CheckLegacy(allLayers(t, "kube-apiserver"), apiserverDigest, apiserverRepo); w != "" {
		t.Errorf("kube-apiserver v1.37.3: refused %q", w)
	}
	if w := c.CheckLegacy(allLayers(t, "kube-proxy"), proxyDigest, proxyRepo); w != "" {
		t.Errorf("kube-proxy v1.36.0: refused %q", w)
	}
	// The promoter's layer alone, with its chain annotation taken away:
	// the intermediate comes from the root, the chain is not needed.
	_, ls := sigLayers(t, "kube-proxy")
	if _, ok := ls[proxyTrust].Annotations["dev.sigstore.cosign/chain"]; !ok {
		t.Fatal("the recorded kube-proxy layer has no chain to take away")
	}
	noChain := edited(ls[proxyTrust], func(a map[string]string) { delete(a, "dev.sigstore.cosign/chain") })
	if w := c.CheckLegacy([]LegacyLayer{noChain}, proxyDigest, proxyRepo); w != "" {
		t.Errorf("kube-proxy without its chain: refused %q", w)
	}
	if w := c.CheckKubelet(read(t, kubeletBundle), kubeletDigest); w != "" {
		t.Errorf("kubelet v1.37.3: refused %q", w)
	}
}

// Every refusal of real material, with the word it gets.
func TestTheKubernetesRefusals(t *testing.T) {
	c := kubeChecker(t)
	_, api := sigLayers(t, "kube-apiserver")
	_, proxy := sigLayers(t, "kube-proxy")
	trust := api[apiserverTrust]
	stagingOnly := otherLayers(t, "kube-apiserver", apiserverTrust)
	flip := func(s string) string {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		b[len(b)/2] ^= 1
		return base64.StdEncoding.EncodeToString(b)
	}
	for _, tc := range []struct {
		name   string
		layers []LegacyLayer
		digest string
		repo   string
		want   string
	}{
		{"the staging identity's layer alone", stagingOnly, apiserverDigest, apiserverRepo, SignerOther},
		{"the promoter's signature of another image's digest", []LegacyLayer{trust}, proxyDigest, apiserverRepo, OtherDigest},
		{"every layer of kube-apiserver for kube-proxy's digest", allLayers(t, "kube-apiserver"), proxyDigest, proxyRepo, OtherDigest},
		{"the promoter's signature named for another repository", []LegacyLayer{trust}, apiserverDigest, proxyRepo, OtherDigest},
		{"a signature changed by one bit", []LegacyLayer{edited(trust, func(a map[string]string) {
			a[LegacySignatureAnnotation] = flip(a[LegacySignatureAnnotation])
		})}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"a payload changed after signing", []LegacyLayer{{
			Payload:     bytes.Replace(trust.Payload, []byte("1a00343a"), []byte("0585504d"), 1),
			Annotations: trust.Annotations,
		}}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"another layer's certificate", []LegacyLayer{edited(trust, func(a map[string]string) {
			a[LegacyCertificateAnnotation] = proxy[proxyTrust].Annotations[LegacyCertificateAnnotation]
		})}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"another layer's transparency log entry", []LegacyLayer{edited(trust, func(a map[string]string) {
			a[LegacyBundleAnnotation] = proxy[proxyTrust].Annotations[LegacyBundleAnnotation]
		})}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"no transparency log entry", []LegacyLayer{edited(trust, func(a map[string]string) {
			delete(a, LegacyBundleAnnotation)
		})}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"no certificate", []LegacyLayer{edited(trust, func(a map[string]string) {
			delete(a, LegacyCertificateAnnotation)
		})}, apiserverDigest, apiserverRepo, SignatureInvalid},
		{"no layer", nil, apiserverDigest, apiserverRepo, SignatureMissing},
		{"a digest of another form", []LegacyLayer{trust}, "sha512:" + apiserverDigest[7:], apiserverRepo, OtherDigest},
		{"a digest in upper case", []LegacyLayer{trust}, "sha256:" + strings.ToUpper(apiserverDigest[7:]), apiserverRepo, OtherDigest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := c.CheckLegacy(tc.layers, tc.digest, tc.repo); w != tc.want {
				t.Errorf("refused %q, want %q", w, tc.want)
			}
		})
	}
}

// The layers past MaxLegacyLayers are not judged: a tag that lists many
// layers before the promoter's is refused, not read to its end.
func TestOnlyTheFirstLayersAreJudged(t *testing.T) {
	c := kubeChecker(t)
	_, api := sigLayers(t, "kube-apiserver")
	staging := otherLayers(t, "kube-apiserver", apiserverTrust)[0]
	var layers []LegacyLayer
	for range MaxLegacyLayers {
		layers = append(layers, staging)
	}
	if w := c.CheckLegacy(append(layers[:MaxLegacyLayers-1:MaxLegacyLayers-1], api[apiserverTrust]), apiserverDigest, apiserverRepo); w != "" {
		t.Errorf("the promoter's layer last of %d: refused %q", MaxLegacyLayers, w)
	}
	if w := c.CheckLegacy(append(layers, api[apiserverTrust]), apiserverDigest, apiserverRepo); w != SignerOther {
		t.Errorf("the promoter's layer past the bound: refused %q, want %q", w, SignerOther)
	}
}

// The payload's rules, on payloads no real signature carries.
func TestThePayloadRules(t *testing.T) {
	for _, tc := range []struct {
		name, payload, want string
	}{
		{"the promoter's form", `{"critical":{"identity":{"docker-reference":"registry.k8s.io/kube-apiserver"},"image":{"docker-manifest-digest":"` + apiserverDigest + `"},"type":"cosign container image signature"},"optional":null}`, ""},
		{"another type", `{"critical":{"identity":{"docker-reference":"registry.k8s.io/kube-apiserver"},"image":{"docker-manifest-digest":"` + apiserverDigest + `"},"type":"other"}}`, NotSignature},
		{"no digest", `{"critical":{"identity":{"docker-reference":"registry.k8s.io/kube-apiserver"},"type":"cosign container image signature"}}`, OtherDigest},
		{"no reference", `{"critical":{"image":{"docker-manifest-digest":"` + apiserverDigest + `"},"type":"cosign container image signature"}}`, OtherDigest},
		{"the staging reference", `{"critical":{"identity":{"docker-reference":"gcr.io/k8s-staging-kubernetes/kube-apiserver"},"image":{"docker-manifest-digest":"` + apiserverDigest + `"},"type":"cosign container image signature"}}`, OtherDigest},
		{"not JSON", `{`, NotSignature},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := judgePayload([]byte(tc.payload), apiserverDigest, apiserverRepo); w != tc.want {
				t.Errorf("refused %q, want %q", w, tc.want)
			}
		})
	}
}

// The statement rules of the kubelet's signature, past sigstore-go's own
// tie of some subject to the digest: an image signature's predicate, one
// subject, one digest algorithm. No bundle of the right identity breaks
// them, so they are held here.
func TestTheKubeletStatementRules(t *testing.T) {
	want := strings.TrimPrefix(kubeletDigest, "sha256:")
	subject := func(d map[string]string) *intoto.ResourceDescriptor { return &intoto.ResourceDescriptor{Digest: d} }
	for _, tc := range []struct {
		name string
		st   *intoto.Statement
		want string
	}{
		{"the kubelet's form", &intoto.Statement{Type: statementType, PredicateType: SignPredicate, Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": want})}}, ""},
		{"no statement", nil, NotSignature},
		{"another statement type", &intoto.Statement{Type: "https://in-toto.io/Statement/v0.1", PredicateType: SignPredicate, Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": want})}}, NotSignature},
		{"another predicate (an SBOM of the same image)", &intoto.Statement{Type: statementType, PredicateType: "https://spdx.dev/Document", Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": want})}}, NotSignature},
		{"two subjects", &intoto.Statement{Type: statementType, PredicateType: SignPredicate, Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": want}), subject(map[string]string{"sha256": strings.Repeat("0", 64)})}}, OtherDigest},
		{"a second digest algorithm", &intoto.Statement{Type: statementType, PredicateType: SignPredicate, Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": want, "sha512": strings.Repeat("0", 128)})}}, OtherDigest},
		{"another digest", &intoto.Statement{Type: statementType, PredicateType: SignPredicate, Subject: []*intoto.ResourceDescriptor{subject(map[string]string{"sha256": strings.Repeat("0", 64)})}}, OtherDigest},
		{"no subject", &intoto.Statement{Type: statementType, PredicateType: SignPredicate}, OtherDigest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := judgeStatement(tc.st, kubeletDigest); w != tc.want {
				t.Errorf("refused %q, want %q", w, tc.want)
			}
		})
	}
}

// A payload over its bound is not made into a bundle, though its layer is
// otherwise whole: the bound holds also when the reader's does not.
func TestALegacyPayloadOverItsBoundIsNoBundle(t *testing.T) {
	_, layers := sigLayers(t, "kube-apiserver")
	trust := layers[apiserverTrust]
	if _, ok := legacyBundle(trust); !ok {
		t.Fatal("the promoter's layer makes no bundle")
	}
	big := LegacyLayer{Payload: append(bytes.Clone(trust.Payload), bytes.Repeat([]byte(" "), maxLegacyPayload)...), Annotations: trust.Annotations}
	if _, ok := legacyBundle(big); ok {
		t.Error("a payload over the bound was made into a bundle")
	}
}

// The kubelet's refusals, on real bundles: another image's digest, the
// image factory's signature of an installer (another Google service
// account; its bundles carry an RFC 3161 timestamp and no log promise, so
// it also shows that such a bundle verifies), this project's release
// signature (another issuer), an edited statement, no bundle.
func TestTheKubeletRefusals(t *testing.T) {
	c := kubeChecker(t)
	kubelet := read(t, kubeletBundle)
	for _, tc := range []struct {
		name, digest, want string
		bundle             []byte
	}{
		{"the kubelet's signature for another digest", apiserverDigest, OtherDigest, kubelet},
		{"the image factory's signature", installer1147Digest, SignerOther, read(t, installer1147Newer)},
		{"the release workflow's signature", manageDigest, SignerOther, read(t, manageBundle)},
		{"an edited subject", "sha256:" + strings.Repeat("0", 64), SignatureInvalid, editPayload(t, kubelet, func(st map[string]any) {
			st["subject"].([]any)[0].(map[string]any)["digest"] = map[string]any{"sha256": strings.Repeat("0", 64)}
		})},
		{"no bundle", kubeletDigest, SignatureMissing, nil},
		{"not JSON", kubeletDigest, SignatureInvalid, []byte("{")},
		{"over the size bound", kubeletDigest, SignatureInvalid, append(bytes.Clone(kubelet), bytes.Repeat([]byte(" "), MaxBundle)...)},
		{"a tag, not a digest", "v1.37.3", OtherDigest, kubelet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := c.CheckKubelet(tc.bundle, tc.digest); w != tc.want {
				t.Errorf("refused %q, want %q", w, tc.want)
			}
		})
	}
}

// The promoter's layers are not the kubelet's signature, and the
// kubelet's identity is not the promoter's: a checker whose identities
// were swapped refuses both real signatures as another signer's.
func TestTheIdentitiesAreNotInterchangeable(t *testing.T) {
	c := kubeChecker(t)
	c.promoter, c.kubelet = c.kubelet, c.promoter
	if w := c.CheckLegacy(allLayers(t, "kube-apiserver"), apiserverDigest, apiserverRepo); w != SignerOther {
		t.Errorf("kube-apiserver under the kubelet's identity: %q", w)
	}
	if w := c.CheckKubelet(read(t, kubeletBundle), kubeletDigest); w != SignerOther {
		t.Errorf("the kubelet under the promoter's identity: %q", w)
	}
}

// A root without the transparency log's keys, or the certificate
// authorities', refuses: an agent built before Sigstore adds a key fails
// closed on a signature made with it.
func TestTheKubernetesChecksNeedTheRootsKeys(t *testing.T) {
	for _, key := range []string{"tlogs", "certificateAuthorities", "ctlogs"} {
		t.Run(key, func(t *testing.T) {
			c, err := NewKubeWithRoot(rootWithout(t, key))
			if err != nil {
				return
			}
			if w := c.CheckLegacy(allLayers(t, "kube-apiserver"), apiserverDigest, apiserverRepo); w != SignatureInvalid {
				t.Errorf("kube-apiserver: refused %q, want %q", w, SignatureInvalid)
			}
			if w := c.CheckKubelet(read(t, kubeletBundle), kubeletDigest); w != SignatureInvalid {
				t.Errorf("kubelet: refused %q, want %q", w, SignatureInvalid)
			}
		})
	}
}

// The recorded fixtures are what their names say: the payload files are
// their layers' blobs.
func TestTheRecordedLayersAreTheirBlobs(t *testing.T) {
	for _, image := range []string{"kube-apiserver", "kube-proxy"} {
		order, ls := sigLayers(t, image)
		for _, h := range order {
			if got := sha256Hex(ls[h].Payload); got != h {
				t.Errorf("%s: the payload of layer %s hashes to %s", image, h, got)
			}
		}
	}
	if _, err := os.Stat(kubeletBundle); err != nil {
		t.Error(err)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
