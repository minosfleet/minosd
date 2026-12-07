package signature

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"

	intoto "github.com/in-toto/attestation/go/v1"
	protobundle "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	protocommon "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protorekor "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// The signatures of the images a Kubernetes upgrade moves a cluster to.
// Like the identities above, they are not a setting: the hub cannot change
// them, and an image of any other repository is not checked here at all
// (the caller refuses it).
//
// The Kubernetes project signs its control-plane images on registry.k8s.io
// keyless, in cosign's older form: a "sha256-<digest>.sig" tag whose layers
// are each one signature of a simple-signing payload, the certificate and
// the transparency log's signed entry in the layer's annotations. Two
// layers hang off each image list, one by the staging identity and one by
// the promoter's (krel-trust); only the promoter's names the image under
// registry.k8s.io, and it is the one taken. Sidero Labs signs its kubelet
// images on ghcr.io as a Sigstore bundle under the referrers tag
// "sha256-<digest>", by its release service account.
const (
	// KubeIssuer is the OIDC issuer of both identities.
	KubeIssuer = "https://accounts.google.com"
	// KubeSigner is the Kubernetes promoter's identity (the certificate's
	// e-mail SAN), exactly.
	KubeSigner = "krel-trust@k8s-releng-prod.iam.gserviceaccount.com"
	// KubeletSigner is Sidero Labs' release identity, exactly.
	KubeletSigner = "releasemgr-svc@talos-production.iam.gserviceaccount.com"
)

// The annotations of a layer of a cosign ".sig" tag.
const (
	LegacySignatureAnnotation   = "dev.cosignproject.cosign/signature"
	LegacyCertificateAnnotation = "dev.sigstore.cosign/certificate"
	LegacyBundleAnnotation      = "dev.sigstore.cosign/bundle"
	// simpleSigningType is the critical type of a cosign image signature's
	// payload.
	simpleSigningType = "cosign container image signature"
	// maxLegacyPayload bounds a simple-signing payload: the promoter's are
	// about 300 bytes.
	maxLegacyPayload = 4 << 10
	// maxLegacyAnnotation bounds each annotation read: a certificate is
	// about 1 kB, the transparency log's entry about 4 kB.
	maxLegacyAnnotation = 16 << 10
	// MaxLegacyLayers is how many layers of one ".sig" tag are judged.
	MaxLegacyLayers = 8
)

// SignerOther: the signature verifies, and was not made by the identity
// the image's repository is signed by.
const SignerOther = "signerOther"

// KubeRefusals are the words the Kubernetes image checks refuse with.
var KubeRefusals = []string{SignatureMissing, SignatureInvalid, SignerOther, OtherDigest, NotSignature}

// LegacyLayer is one layer of a cosign ".sig" tag: the payload that was
// signed, as the registry served the layer's blob (its digest checked by
// the reader), and the layer's annotations.
type LegacyLayer struct {
	Payload     []byte
	Annotations map[string]string
}

// KubeChecker checks the signatures of the Kubernetes images: the
// promoter's on registry.k8s.io and Sidero Labs' on the kubelet. Each needs
// a signed certificate timestamp and a transparency log entry, and the
// certificate is checked at a time a party of the root vouches for: the
// promoter's older form carries only the log's integrated time (its signed
// entry timestamp), which is required; a kubelet bundle may carry that or
// an RFC 3161 timestamp of a timestamping authority of the root (as
// bundles logged in Rekor's later version do), and one of them is
// required.
type KubeChecker struct {
	legacy   *verify.Verifier
	verifier *verify.Verifier
	promoter verify.CertificateIdentity
	kubelet  verify.CertificateIdentity
}

// NewKube returns the checker of the built-in root.
func NewKube() (*KubeChecker, error) { return NewKubeWithRoot(trustedRootJSON) }

// NewKubeWithRoot returns the checker of the trusted root given; tests give
// another root.
func NewKubeWithRoot(trustedRoot []byte) (*KubeChecker, error) {
	tr, err := root.NewTrustedRootFromJSON(trustedRoot)
	if err != nil {
		return nil, errors.New("signature: the trusted root does not read")
	}
	legacy, err := verify.NewVerifier(tr,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithIntegratedTimestamps(1))
	if err != nil {
		return nil, errors.New("signature: no verifier can be made of the trusted root")
	}
	v, err := verify.NewVerifier(tr,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1))
	if err != nil {
		return nil, errors.New("signature: no verifier can be made of the trusted root")
	}
	promoter, err := verify.NewShortCertificateIdentity(KubeIssuer, "", KubeSigner, "")
	if err != nil {
		return nil, errors.New("signature: the promoter's identity does not compile")
	}
	kubelet, err := verify.NewShortCertificateIdentity(KubeIssuer, "", KubeletSigner, "")
	if err != nil {
		return nil, errors.New("signature: the kubelet's identity does not compile")
	}
	return &KubeChecker{legacy: legacy, verifier: v, promoter: promoter, kubelet: kubelet}, nil
}

// CheckLegacy says whether one of layers, the layers of the ".sig" tag of
// the image of digest ("sha256:<64 hex>") in repository (as
// "registry.k8s.io/kube-apiserver"), is the promoter's signature of
// exactly that image: "" when one is, or one word of KubeRefusals. At most
// MaxLegacyLayers layers are judged. When none passes the word is the one
// that came closest: a promoter's signature of another image (OtherDigest)
// before a signature by another identity (SignerOther) before one that
// does not verify. Nothing of a layer is put in a word.
func (c *KubeChecker) CheckLegacy(layers []LegacyLayer, digest, repository string) string {
	if _, ok := digestBytes(digest); !ok {
		return OtherDigest
	}
	if len(layers) == 0 {
		return SignatureMissing
	}
	best := SignatureInvalid
	rank := map[string]int{SignatureInvalid: 0, NotSignature: 1, SignerOther: 2, OtherDigest: 3}
	for i, l := range layers {
		if i == MaxLegacyLayers {
			break
		}
		word := c.legacyLayer(l, digest, repository)
		if word == "" {
			return ""
		}
		if rank[word] > rank[best] {
			best = word
		}
	}
	return best
}

// legacyLayer judges one layer: its signature verified against the root
// over its payload, by the promoter, and the payload a cosign image
// signature of digest named as repository.
func (c *KubeChecker) legacyLayer(l LegacyLayer, digest, repository string) string {
	b, ok := legacyBundle(l)
	if !ok {
		return SignatureInvalid
	}
	_, err := c.legacy.Verify(b, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(l.Payload)), verify.WithCertificateIdentity(c.promoter)))
	if err != nil {
		if _, err := c.legacy.Verify(b, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(l.Payload)), verify.WithoutIdentitiesUnsafe())); err != nil {
			return SignatureInvalid
		}
		return SignerOther
	}
	return judgePayload(l.Payload, digest, repository)
}

// judgePayload holds a verified simple-signing payload to what the image
// is: a cosign image signature, of exactly digest, naming repository.
func judgePayload(payload []byte, digest, repository string) string {
	var p struct {
		Critical struct {
			Identity struct {
				DockerReference string `json:"docker-reference"`
			} `json:"identity"`
			Image struct {
				DockerManifestDigest string `json:"docker-manifest-digest"`
			} `json:"image"`
			Type string `json:"type"`
		} `json:"critical"`
	}
	if err := json.Unmarshal(payload, &p); err != nil || p.Critical.Type != simpleSigningType {
		return NotSignature
	}
	if p.Critical.Image.DockerManifestDigest != digest || p.Critical.Identity.DockerReference != repository {
		return OtherDigest
	}
	return ""
}

// legacyBundle is a layer as the Sigstore bundle of version 0.1 it is the
// material of: a message signature over the payload's SHA-256, the signing
// certificate, and the transparency log's entry with its signed entry
// timestamp. The intermediate certificates come from the trusted root; a
// chain the layer may carry is not read.
func legacyBundle(l LegacyLayer) (*bundle.Bundle, bool) {
	if len(l.Payload) == 0 || len(l.Payload) > maxLegacyPayload {
		return nil, false
	}
	for _, k := range []string{LegacySignatureAnnotation, LegacyCertificateAnnotation, LegacyBundleAnnotation} {
		if v := l.Annotations[k]; v == "" || len(v) > maxLegacyAnnotation {
			return nil, false
		}
	}
	sig, err := base64.StdEncoding.DecodeString(l.Annotations[LegacySignatureAnnotation])
	if err != nil || len(sig) == 0 {
		return nil, false
	}
	block, rest := pem.Decode([]byte(l.Annotations[LegacyCertificateAnnotation]))
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, false
	}
	entry, ok := legacyEntry(l.Annotations[LegacyBundleAnnotation])
	if !ok {
		return nil, false
	}
	sum := sha256.Sum256(l.Payload)
	pb := &protobundle.Bundle{
		MediaType: "application/vnd.dev.sigstore.bundle+json;version=0.1",
		VerificationMaterial: &protobundle.VerificationMaterial{
			Content: &protobundle.VerificationMaterial_X509CertificateChain{
				X509CertificateChain: &protocommon.X509CertificateChain{
					Certificates: []*protocommon.X509Certificate{{RawBytes: block.Bytes}},
				},
			},
			TlogEntries: []*protorekor.TransparencyLogEntry{entry},
		},
		Content: &protobundle.Bundle_MessageSignature{
			MessageSignature: &protocommon.MessageSignature{
				MessageDigest: &protocommon.HashOutput{Algorithm: protocommon.HashAlgorithm_SHA2_256, Digest: sum[:]},
				Signature:     sig,
			},
		},
	}
	b, err := bundle.NewBundle(pb)
	if err != nil {
		return nil, false
	}
	return b, true
}

// legacyEntry is the transparency log entry of a layer's
// "dev.sigstore.cosign/bundle" annotation: Rekor's signed entry timestamp
// over the entry's body, integrated time, index and log id. The entry's
// kind and version are read from its body, which the signed timestamp
// covers.
func legacyEntry(annotation string) (*protorekor.TransparencyLogEntry, bool) {
	var rb struct {
		SignedEntryTimestamp []byte `json:"SignedEntryTimestamp"`
		Payload              struct {
			Body           string `json:"body"`
			IntegratedTime int64  `json:"integratedTime"`
			LogIndex       int64  `json:"logIndex"`
			LogID          string `json:"logID"`
		} `json:"Payload"`
	}
	if err := json.Unmarshal([]byte(annotation), &rb); err != nil || len(rb.SignedEntryTimestamp) == 0 {
		return nil, false
	}
	body, err := base64.StdEncoding.DecodeString(rb.Payload.Body)
	if err != nil || len(body) == 0 {
		return nil, false
	}
	logID, err := hex.DecodeString(rb.Payload.LogID)
	if err != nil || len(logID) != sha256.Size || rb.Payload.IntegratedTime <= 0 || rb.Payload.LogIndex < 0 {
		return nil, false
	}
	var kind struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
	}
	if err := json.Unmarshal(body, &kind); err != nil || kind.Kind == "" || kind.APIVersion == "" {
		return nil, false
	}
	return &protorekor.TransparencyLogEntry{
		LogIndex:          rb.Payload.LogIndex,
		LogId:             &protocommon.LogId{KeyId: logID},
		KindVersion:       &protorekor.KindVersion{Kind: kind.Kind, Version: kind.APIVersion},
		IntegratedTime:    rb.Payload.IntegratedTime,
		InclusionPromise:  &protorekor.InclusionPromise{SignedEntryTimestamp: rb.SignedEntryTimestamp},
		CanonicalizedBody: body,
	}, true
}

// CheckKubelet says whether bundleJSON is Sidero Labs' release signature of
// the kubelet image of digest ("sha256:<64 hex>"): "" when it is, or one
// word of KubeRefusals. The statement names no repository: the signature
// binds the digest, and the caller holds the repository to the kubelet's.
func (c *KubeChecker) CheckKubelet(bundleJSON []byte, digest string) string {
	want, ok := digestBytes(digest)
	if !ok {
		return OtherDigest
	}
	if len(bundleJSON) == 0 {
		return SignatureMissing
	}
	if len(bundleJSON) > MaxBundle {
		return SignatureInvalid
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return SignatureInvalid
	}
	res, err := c.verifier.Verify(&b, verify.NewPolicy(verify.WithArtifactDigest("sha256", want), verify.WithCertificateIdentity(c.kubelet)))
	if err != nil {
		if _, err := c.verifier.Verify(&b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithoutIdentitiesUnsafe())); err != nil {
			return SignatureInvalid
		}
		if _, err := c.verifier.Verify(&b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithCertificateIdentity(c.kubelet))); err != nil {
			return SignerOther
		}
		return OtherDigest
	}
	if word := judgeStatement(res.Statement, digest); word != "" {
		return word
	}
	if res.Signature == nil || res.Signature.Certificate == nil ||
		res.Signature.Certificate.SubjectAlternativeName != KubeletSigner || res.Signature.Certificate.Issuer != KubeIssuer {
		return SignerOther
	}
	return ""
}

// judgeStatement holds a verified in-toto statement to what the kubelet's
// signature is: an image signature whose one subject is exactly digest,
// by its SHA-256 alone. sigstore-go already ties some subject to the
// digest; one subject and one predicate are this check's own.
func judgeStatement(st *intoto.Statement, digest string) string {
	if st == nil || st.GetType() != statementType || st.GetPredicateType() != SignPredicate {
		return NotSignature
	}
	subjects := st.GetSubject()
	if len(subjects) != 1 || len(subjects[0].GetDigest()) != 1 || subjects[0].GetDigest()["sha256"] != strings.TrimPrefix(digest, "sha256:") {
		return OtherDigest
	}
	return ""
}

// digestBytes is a digest of the form "sha256:<64 lowercase hex>" as bytes.
func digestBytes(digest string) ([]byte, bool) {
	h, ok := strings.CutPrefix(digest, "sha256:")
	b, err := hex.DecodeString(h)
	if !ok || err != nil || len(b) != sha256.Size || strings.ToLower(h) != h {
		return nil, false
	}
	return b, true
}
