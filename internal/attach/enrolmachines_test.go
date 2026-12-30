package attach

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"
)

func agentRequestFor(t *testing.T, clusterID string) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("minosd://cluster/" + clusterID)
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: clusterID}, URIs: []*url.URL{u}, SignatureAlgorithm: x509.ECDSAWithSHA256}, key)
	if err != nil {
		t.Fatal(err)
	}
	return der, key
}

// What minosctl takes from an agent's request file: one PEM block
// "CERTIFICATE REQUEST", the one request the hub signs for the cluster, and
// nothing else in the file; never a key, which it then sends nowhere and
// names nowhere.
func TestTheOwnerReadsOnlyARequestFromTheAgentsFile(t *testing.T) {
	der, key := agentRequestFor(t, "cl-1")
	file := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	got, err := ReadAgentRequest("cl-1", file)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := x509.ParseCertificateRequest(der)
	sum := sha256.Sum256(r.RawSubjectPublicKeyInfo)
	if !bytes.Equal(got.DER, der) || got.KeyFingerprint != hex.EncodeToString(sum[:]) {
		t.Errorf("read %x, %s", got.DER, got.KeyFingerprint)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	other, _ := agentRequestFor(t, "cl-2")
	cases := map[string][]byte{
		"a key before the request":  append(bytes.Clone(keyPEM), file...),
		"a key after the request":   append(bytes.Clone(file), keyPEM...),
		"a key alone":               keyPEM,
		"a broken block before it":  append([]byte("-----BEGIN PRIVATE KEY-----\nnot base64\n-----END PRIVATE KEY-----\n"), file...),
		"text before it":            append([]byte("note\n"), file...),
		"two requests":              append(bytes.Clone(file), file...),
		"a certificate":             pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"a header in the block":     pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: der}),
		"another cluster's request": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: other}),
		"nothing":                   nil,
		"too large":                 bytes.Repeat([]byte{'a'}, 9<<10),
	}
	for name, f := range cases {
		_, err := ReadAgentRequest("cl-1", f)
		if err == nil {
			t.Errorf("%s: read", name)
			continue
		}
		if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(err.Error(), "MIG") {
			t.Errorf("%s: the error quotes the file: %v", name, err)
		}
	}
}
