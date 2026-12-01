package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testID = AgentIdentity{ClusterID: "cl-000000000001", Binding: "0123456789abcdef0123456789abcdef"}

func newTestCA(t *testing.T) *CA {
	t.Helper()
	ca, err := NewCA()
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func agentCSR(t *testing.T, clusterID string) (crypto.Signer, []byte) {
	t.Helper()
	key, err := NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewAgentCSR(key, clusterID)
	if err != nil {
		t.Fatal(err)
	}
	return key, csr
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSignAgentHappyPath(t *testing.T) {
	ca := newTestCA(t)
	key, csr := agentCSR(t, testID.ClusterID)
	der, err := ca.SignAgent(csr, testID)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := agentIdentity(cert); err != nil || got != testID {
		t.Errorf("identity %+v, %v", got, err)
	}
	if !cert.PublicKey.(*ecdsa.PublicKey).Equal(key.Public()) {
		t.Error("the certificate is not for the key of the request")
	}
	if life := cert.NotAfter.Sub(cert.NotBefore); life != AgentCertificateLifetime+backdate {
		t.Errorf("lifetime %s", life)
	}
	if got, err := ca.verifyAgent(cert); err != nil || got != testID {
		t.Errorf("verifyAgent: %+v, %v", got, err)
	}
	if cert.IsCA || cert.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("CA %v, key usage %v", cert.IsCA, cert.KeyUsage)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("does not verify as a client certificate: %v", err)
	}
	// The same certificate must not pass as a server.
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Error("an agent certificate verifies for server authentication")
	}
}

// The CVE-2026-4740 lesson: a request written for one cluster is never
// signed under another identity.
func TestCSRForAnotherClusterRefused(t *testing.T) {
	ca := newTestCA(t)
	_, csr := agentCSR(t, "cl-other")
	if _, err := ca.SignAgent(csr, testID); !errors.Is(err, ErrBadRequest) {
		t.Errorf("a request for cl-other signed as %s: %v", testID.ClusterID, err)
	}
	if err := ca.CheckAgentRequest(csr, testID.ClusterID); !errors.Is(err, ErrBadRequest) {
		t.Errorf("CheckAgentRequest: %v", err)
	}
}

// rawCSR builds a request from a template with any key, so that the tests
// can ask for what an agent may not.
func rawCSR(t *testing.T, key crypto.Signer, tmpl *x509.CertificateRequest) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestCSRThatAsksForMoreIsRefused(t *testing.T) {
	ca := newTestCA(t)
	id := testID.ClusterID
	good := func() *x509.CertificateRequest {
		return &x509.CertificateRequest{Subject: pkix.Name{CommonName: id}, URIs: []*url.URL{mustURL(t, clusterURI(id))}}
	}
	p256 := func() crypto.Signer { k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader); return k }

	// The template itself is accepted, so each case below fails for its own
	// reason.
	if err := ca.CheckAgentRequest(rawCSR(t, p256(), good()), id); err != nil {
		t.Fatalf("the base request is refused: %v", err)
	}

	basicConstraintsCA, _ := asn1.Marshal(struct {
		IsCA bool `asn1:"optional"`
	}{true})
	// keyCertSign is bit 5 of the key usage; serverAuth is 1.3.6.1.5.5.7.3.1.
	keyUsageCertSign, _ := asn1.Marshal(asn1.BitString{Bytes: []byte{0x04}, BitLength: 6})
	ekuServerAuth, _ := asn1.Marshal([]asn1.ObjectIdentifier{{1, 3, 6, 1, 5, 5, 7, 3, 1}})
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)

	cases := map[string][]byte{
		"empty":      nil,
		"not DER":    []byte("-----BEGIN CERTIFICATE REQUEST-----"),
		"a DNS name": rawCSR(t, p256(), func() *x509.CertificateRequest { r := good(); r.DNSNames = []string{"hub.example"}; return r }()),
		"an IP address": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.IPAddresses = []net.IP{net.ParseIP("10.0.0.1")}
			return r
		}()),
		"an e-mail address": rawCSR(t, p256(), func() *x509.CertificateRequest { r := good(); r.EmailAddresses = []string{"a@b.example"}; return r }()),
		"two URIs": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.URIs = append(r.URIs, mustURL(t, clusterURI("cl-other")))
			return r
		}()),
		"no URI": rawCSR(t, p256(), &x509.CertificateRequest{Subject: pkix.Name{CommonName: id}}),
		"a URI with a binding": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.URIs = []*url.URL{mustURL(t, testID.uri())}
			return r
		}()),
		"a URI with a query": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.URIs = []*url.URL{mustURL(t, clusterURI(id)+"?x=1")}
			return r
		}()),
		"the URI of another cluster": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.URIs = []*url.URL{mustURL(t, clusterURI("cl-other"))}
			return r
		}()),
		"another common name": rawCSR(t, p256(), func() *x509.CertificateRequest { r := good(); r.Subject.CommonName = "cl-other"; return r }()),
		"an organization": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.Subject.Organization = []string{"system:masters"}
			return r
		}()),
		"a key usage extension": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 15}, Critical: true, Value: keyUsageCertSign}}
			return r
		}()),
		"an extended key usage extension": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 37}, Value: ekuServerAuth}}
			return r
		}()),
		"a CA extension": rawCSR(t, p256(), func() *x509.CertificateRequest {
			r := good()
			r.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 19}, Critical: true, Value: basicConstraintsCA}}
			return r
		}()),
		"a P-384 key":    rawCSR(t, p384, good()),
		"an RSA key":     rawCSR(t, rsaKey, good()),
		"an Ed25519 key": rawCSR(t, edKey, good()),
		"trailing bytes": append(rawCSR(t, p256(), good()), 0),
		"too large":      bytes.Repeat([]byte{0x30}, MaxCSRBytes+1),
	}
	// A request whose signature does not match its content.
	tampered := rawCSR(t, p256(), good())
	tampered[len(tampered)-1] ^= 1
	cases["a broken signature"] = tampered

	for name, csr := range cases {
		if _, err := ca.SignAgent(csr, testID); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: signed, or refused for another reason: %v", name, err)
		}
		if err := ca.CheckAgentRequest(csr, id); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: CheckAgentRequest: %v", name, err)
		}
	}
}

// The certificate is the hub's own text: the subject, the one name and the
// set of extensions are what the hub writes for the identity, to the byte,
// and the request gives the public key alone. (A request cannot ask for
// anything else to begin with: TestRequestWithMoreThanTheParserShowsIsRefused.
// That a certificate which differs is not handed out is
// TestSignAgentHandsOutNothingButWhatItWasAskedFor.)
func TestIssuedCertificateIsExactlyTheAgentForm(t *testing.T) {
	ca := newTestCA(t)
	key, csr := agentCSR(t, testID.ClusterID)
	der, err := ca.SignAgent(csr, testID)
	if err != nil {
		t.Fatal(err)
	}
	cert := mustParse(t, der)
	wantSubject, _ := subjectDER(testID.ClusterID)
	if !bytes.Equal(cert.RawSubject, wantSubject) || cert.Subject.String() != "CN="+testID.ClusterID {
		t.Errorf("subject %s", cert.Subject)
	}
	wantSAN, _ := sanValueDER(testID.uri())
	var got []string
	for _, ext := range cert.Extensions {
		got = append(got, ext.Id.String())
		if ext.Id.Equal(oidSubjectAltName) && (ext.Critical || !bytes.Equal(ext.Value, wantSAN)) {
			t.Errorf("the name is not the bytes of %s", testID.uri())
		}
	}
	// Key usage, extended key usage, basic constraints, authority key
	// identifier, subject alternative name: the order the library writes.
	if want := "2.5.29.15 2.5.29.37 2.5.29.19 2.5.29.35 2.5.29.17"; strings.Join(got, " ") != want {
		t.Errorf("extensions %v, want %s", got, want)
	}
	if len(cert.URIs) != 1 || cert.URIs[0].String() != testID.uri() {
		t.Errorf("URIs %v", cert.URIs)
	}
	if len(cert.DNSNames)+len(cert.IPAddresses)+len(cert.EmailAddresses) != 0 {
		t.Error("the certificate has a name that is not its identity")
	}
	if len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Errorf("extended key usage %v", cert.ExtKeyUsage)
	}
	if !cert.BasicConstraintsValid || cert.IsCA {
		t.Errorf("basic constraints present %v, CA %v", cert.BasicConstraintsValid, cert.IsCA)
	}
	if !cert.PublicKey.(*ecdsa.PublicKey).Equal(key.Public()) {
		t.Error("the certificate is not for the key of the request")
	}
}

func TestSignAgentRefusesBadIdentity(t *testing.T) {
	ca := newTestCA(t)
	_, csr := agentCSR(t, testID.ClusterID)
	b := testID.Binding
	for _, id := range []AgentIdentity{
		{}, {ClusterID: testID.ClusterID}, {Binding: b},
		{ClusterID: "a/b", Binding: b}, {ClusterID: "-a", Binding: b},
		{ClusterID: strings.Repeat("a", 65), Binding: b},
		{ClusterID: "a b", Binding: b}, {ClusterID: "a\n", Binding: b},
		{ClusterID: testID.ClusterID, Binding: b[:31]},
		{ClusterID: testID.ClusterID, Binding: b + "0"},
		{ClusterID: testID.ClusterID, Binding: Binding(strings.ToUpper(string(b)))},
		{ClusterID: testID.ClusterID, Binding: "0123456789abcdef0123456789abcde?"},
		{ClusterID: testID.ClusterID, Binding: b + "\n"},
	} {
		if _, err := ca.SignAgent(csr, id); !errors.Is(err, ErrBadIdentity) {
			t.Errorf("identity %+v: %v", id, err)
		}
	}
}

// agentIdentity accepts only what SignAgent issues. A certificate of the same
// CA that is anything else carries no identity. These are the cases the
// parser's fields show; those it does not show are in
// TestCertificateOutsideTheAgentFormIsRefused.
func TestAgentIdentityRefusesWhatIsNotAnAgentCertificate(t *testing.T) {
	ca := newTestCA(t)
	sign := func(mut func(*x509.Certificate)) *x509.Certificate {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		serial, _ := newSerial()
		tmpl := &x509.Certificate{
			SerialNumber: serial, Subject: pkix.Name{CommonName: testID.ClusterID},
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
			BasicConstraintsValid: true, URIs: []*url.URL{mustURL(t, testID.uri())},
		}
		mut(tmpl)
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	if _, err := agentIdentity(sign(func(*x509.Certificate) {})); err != nil {
		t.Fatalf("the base certificate is refused: %v", err)
	}
	cases := map[string]func(*x509.Certificate){
		"a DNS name":    func(c *x509.Certificate) { c.DNSNames = []string{"hub.example"} },
		"an IP address": func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.ParseIP("10.0.0.1")} },
		"server authentication too": func(c *x509.Certificate) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}
		},
		"server authentication only": func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth} },
		"no extended key usage":      func(c *x509.Certificate) { c.ExtKeyUsage = nil },
		"a CA":                       func(c *x509.Certificate) { c.IsCA = true },
		"another key usage":          func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageKeyEncipherment },
		"no URI":                     func(c *x509.Certificate) { c.URIs = nil },
		"two URIs": func(c *x509.Certificate) {
			c.URIs = append(c.URIs, mustURL(t, AgentIdentity{ClusterID: "cl-other", Binding: testID.Binding}.uri()))
		},
		"a URI without a binding": func(c *x509.Certificate) { c.URIs = []*url.URL{mustURL(t, clusterURI(testID.ClusterID))} },
		"a URI with more path":    func(c *x509.Certificate) { c.URIs = []*url.URL{mustURL(t, testID.uri()+"/x")} },
		"a URI with a query":      func(c *x509.Certificate) { c.URIs = []*url.URL{mustURL(t, testID.uri()+"?cluster=cl-other")} },
		"a URI with a fragment":   func(c *x509.Certificate) { c.URIs = []*url.URL{mustURL(t, testID.uri()+"#x")} },
		"a URI with a user": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, "minosd://u@cluster/a/binding/"+string(testID.Binding))}
		},
		"a URI with a port": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, "minosd://cluster:1/a/binding/"+string(testID.Binding))}
		},
		"another scheme": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, "https://cluster/a/binding/"+string(testID.Binding))}
		},
		"a short binding": func(c *x509.Certificate) { c.URIs = []*url.URL{mustURL(t, testID.uri()[:len(testID.uri())-1])} },
		"a binding in upper case": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, clusterURI(testID.ClusterID)+"/binding/"+strings.ToUpper(string(testID.Binding)))}
		},
		"the old form of the name": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, clusterURI(testID.ClusterID)+"/enrollment/"+string(testID.Binding))}
		},
		"an escaped slash": func(c *x509.Certificate) {
			c.URIs = []*url.URL{mustURL(t, "minosd://cluster/a%2Fb/binding/"+string(testID.Binding))}
		},
	}
	for name, mut := range cases {
		if id, err := agentIdentity(sign(mut)); !errors.Is(err, ErrBadIdentity) || id != (AgentIdentity{}) {
			t.Errorf("%s: identity %+v, %v", name, id, err)
		}
	}
	if _, err := agentIdentity(nil); !errors.Is(err, ErrBadIdentity) {
		t.Error("nil certificate")
	}
}

func TestIssueServer(t *testing.T) {
	ca := newTestCA(t)
	chain, key, err := ca.IssueServer([]string{"hub.example"}, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(chain[0])
	if err != nil {
		t.Fatal(err)
	}
	if !cert.PublicKey.(*ecdsa.PublicKey).Equal(key.Public()) {
		t.Error("key and certificate do not belong together")
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), DNSName: "hub.example", KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Errorf("does not verify as the hub: %v", err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: ca.Pool(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err == nil {
		t.Error("the hub's certificate verifies as a client")
	}
	if _, err := agentIdentity(cert); !errors.Is(err, ErrBadIdentity) {
		t.Error("the hub's certificate carries an agent identity")
	}
	if _, err := ca.verifyAgent(cert); !errors.Is(err, ErrCertificate) {
		t.Errorf("the hub's certificate passes as an agent's: %v", err)
	}
	if cert.IsCA {
		t.Error("the hub's certificate is a CA")
	}
	if life := cert.NotAfter.Sub(cert.NotBefore); life != ServerCertificateLifetime+backdate {
		t.Errorf("lifetime %s", life)
	}
	if _, _, err := ca.IssueServer(nil, nil); err == nil {
		t.Error("a server certificate without a name was issued")
	}
}

// The CA signs leaves only: a certificate it issued cannot sign another.
func TestCAHasNoIntermediates(t *testing.T) {
	ca := newTestCA(t)
	if !ca.cert.MaxPathLenZero || ca.cert.MaxPathLen != 0 {
		t.Errorf("path length %d, zero %v", ca.cert.MaxPathLen, ca.cert.MaxPathLenZero)
	}
	if ca.cert.KeyUsage != x509.KeyUsageCertSign {
		t.Errorf("key usage %v", ca.cert.KeyUsage)
	}
}

func TestCreateAndLoadCA(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	created, err := CreateCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(keyPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v, %v", fi.Mode().Perm(), err)
	}
	if _, err := CreateCA(certPath, keyPath); err == nil {
		t.Error("CreateCA overwrote an existing CA")
	}
	loaded, err := LoadCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Fingerprint() != created.Fingerprint() || len(created.Fingerprint()) != 64 {
		t.Error("the loaded CA is not the created one")
	}
	_, csr := agentCSR(t, testID.ClusterID)
	if _, err := loaded.SignAgent(csr, testID); err != nil {
		t.Errorf("the loaded CA does not sign: %v", err)
	}

	t.Run("a key file others can read is refused", func(t *testing.T) {
		for _, mode := range []os.FileMode{0o640, 0o604, 0o644, 0o660, 0o610, 0o601, 0o620, 0o602, 0o440, 0o404} {
			if err := os.Chmod(keyPath, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadCA(certPath, keyPath); !errors.Is(err, ErrKeyFile) {
				t.Errorf("mode %o: %v", mode, err)
			}
		}
		// Stricter than 0600 is accepted: a key the hub may only read.
		for _, mode := range []os.FileMode{0o400, 0o600} {
			if err := os.Chmod(keyPath, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadCA(certPath, keyPath); err != nil {
				t.Errorf("mode %o: %v", mode, err)
			}
		}
	})
	t.Run("a key that is not a regular file is refused", func(t *testing.T) {
		if _, err := LoadCA(certPath, dir); !errors.Is(err, ErrKeyFile) {
			t.Errorf("a directory: %v", err)
		}
	})
	t.Run("a symbolic link to the key is refused", func(t *testing.T) {
		linkPath := filepath.Join(dir, "link.key")
		if err := os.Symlink(keyPath, linkPath); err != nil {
			t.Skip(err)
		}
		if _, err := LoadCA(certPath, linkPath); !errors.Is(err, ErrKeyFile) {
			t.Errorf("%v", err)
		}
	})
	t.Run("a key of another CA is refused", func(t *testing.T) {
		otherDir := t.TempDir()
		if _, err := CreateCA(filepath.Join(otherDir, "ca.crt"), filepath.Join(otherDir, "ca.key")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCA(certPath, filepath.Join(otherDir, "ca.key")); err == nil {
			t.Error("loaded a certificate with the key of another CA")
		}
	})
	t.Run("a leaf certificate is refused as a CA", func(t *testing.T) {
		chain, _, err := created.IssueServer([]string{"hub.example"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		leafPath := filepath.Join(dir, "leaf.crt")
		if err := os.WriteFile(leafPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: chain[0]}), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCA(leafPath, keyPath); err == nil {
			t.Error("loaded a leaf certificate as a CA")
		}
	})
	t.Run("no error of loading holds the key", func(t *testing.T) {
		keyPEM, err := os.ReadFile(keyPath)
		if err != nil {
			t.Fatal(err)
		}
		// The key's own text, cut so that it no longer parses: the error
		// must not quote it.
		body := strings.Split(string(keyPEM), "\n")[1]
		broken := filepath.Join(dir, "broken.key")
		if err := os.WriteFile(broken, []byte("-----BEGIN PRIVATE KEY-----\n"+body+"\n-----END PRIVATE KEY-----\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = LoadCA(certPath, broken)
		if err == nil {
			t.Fatal("a cut key was loaded")
		}
		if strings.Contains(err.Error(), body[:16]) {
			t.Errorf("the error quotes the key file: %v", err)
		}
	})
}

func mustParse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// A certificate is never issued to outlive the CA.
func TestSignAgentStopsBeforeTheCAExpires(t *testing.T) {
	ca := newTestCA(t)
	ca.now = func() time.Time { return ca.cert.NotAfter.Add(-AgentCertificateLifetime) }
	_, csr := agentCSR(t, testID.ClusterID)
	if _, err := ca.SignAgent(csr, testID); err == nil {
		t.Error("issued a certificate that outlives the CA")
	}
	chain, _, err := ca.IssueServer([]string{"hub.example"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustParse(t, chain[0]).NotAfter; got.After(ca.cert.NotAfter) {
		t.Errorf("the hub's certificate ends %s, after the CA", got)
	}
	ca.now = func() time.Time { return ca.cert.NotAfter }
	if _, _, err := ca.IssueServer([]string{"hub.example"}, nil); err == nil {
		t.Error("a CA past its dates issued a certificate for the hub")
	}
}

func TestSerialsDiffer(t *testing.T) {
	ca := newTestCA(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		_, csr := agentCSR(t, testID.ClusterID)
		der, err := ca.SignAgent(csr, testID)
		if err != nil {
			t.Fatal(err)
		}
		s := mustParse(t, der).SerialNumber.String()
		if seen[s] {
			t.Fatal("a serial number was used twice")
		}
		seen[s] = true
	}
}

// A CA whose certificate could not be written leaves no key file behind:
// the next attempt is not refused for a file nobody can use.
func TestCreateCALeavesNoKeyWithoutCertificate(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if err := os.WriteFile(certPath, []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateCA(certPath, keyPath); err == nil {
		t.Fatal("CreateCA overwrote a file")
	}
	if _, err := os.Stat(keyPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the key file was left behind: %v", err)
	}
	if err := os.Remove(certPath); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateCA(certPath, keyPath); err != nil {
		t.Errorf("a second attempt: %v", err)
	}
}

// issue returns an agent certificate of the CA for the identity.
func issue(t *testing.T, ca *CA, id AgentIdentity) *x509.Certificate {
	t.Helper()
	_, csr := agentCSR(t, id.ClusterID)
	der, err := ca.SignAgent(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	return mustParse(t, der)
}

// There is no revocation, so the dates are all that ends a certificate by
// itself: they are checked against the hub's clock on every verification.
func TestVerifyAgentHoldsTheDates(t *testing.T) {
	ca := newTestCA(t)
	// A certificate holds whole seconds.
	issued := time.Now().Truncate(time.Second)
	ca.now = func() time.Time { return issued }
	cert := issue(t, ca, testID)

	for name, c := range map[string]struct {
		at   time.Time
		want bool
	}{
		"at issue":                {issued, true},
		"a second before the end": {cert.NotAfter.Add(-time.Second), true},
		"at the end":              {cert.NotAfter, false},
		"a second after the end":  {cert.NotAfter.Add(time.Second), false},
		"a year later":            {issued.Add(365 * 24 * time.Hour), false},
		"before it begins":        {cert.NotBefore.Add(-time.Second), false},
	} {
		ca.now = func() time.Time { return c.at }
		id, err := ca.verifyAgent(cert)
		if c.want && (err != nil || id != testID) {
			t.Errorf("%s: refused: %+v, %v", name, id, err)
		}
		if !c.want && (!errors.Is(err, ErrCertificate) || id != (AgentIdentity{})) {
			t.Errorf("%s: a certificate outside its dates was accepted: %+v, %v", name, id, err)
		}
	}
	if cert.NotAfter.Sub(issued) != AgentCertificateLifetime {
		t.Errorf("the certificate lives %s", cert.NotAfter.Sub(issued))
	}
}

func TestVerifyAgentRefusesWhatThisCADidNotSign(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	if _, err := ca.verifyAgent(issue(t, other, testID)); !errors.Is(err, ErrCertificate) {
		t.Errorf("a certificate of another CA: %v", err)
	}
	if _, err := ca.verifyAgent(nil); !errors.Is(err, ErrCertificate) {
		t.Errorf("no certificate: %v", err)
	}
	if _, err := ca.verifyAgent(ca.cert); !errors.Is(err, ErrCertificate) {
		t.Errorf("the CA certificate itself: %v", err)
	}
	// A certificate whose content was changed after signing.
	good := issue(t, ca, testID)
	raw := bytes.Replace(good.Raw, []byte(testID.Binding), []byte("ffffffffffffffffffffffffffffffff"), 1)
	if forged, err := x509.ParseCertificate(raw); err == nil {
		if id, err := ca.verifyAgent(forged); !errors.Is(err, ErrCertificate) {
			t.Errorf("a certificate with a rewritten binding: %+v, %v", id, err)
		}
	}
}

// A certificate of one attach is not one of another: the binding in it is
// the one it was issued under, and only the binding in the hub's record
// makes it current.
func TestACertificateOfOneBindingIsNotCurrentForAnother(t *testing.T) {
	ca := newTestCA(t)
	first := AgentIdentity{ClusterID: testID.ClusterID, Binding: NewBinding()}
	second := AgentIdentity{ClusterID: testID.ClusterID, Binding: NewBinding()}
	if first.Binding == second.Binding {
		t.Fatal("two bindings are equal")
	}
	old, err := ca.verifyAgent(issue(t, ca, first))
	if err != nil {
		t.Fatal(err)
	}
	if old != first {
		t.Fatalf("the certificate carries %+v, issued for %+v", old, first)
	}
	if !old.Current(first.Binding) {
		t.Error("a certificate is not current under its own binding")
	}
	// The cluster was attached again: the record names the second binding.
	if old.Current(second.Binding) {
		t.Error("a certificate of the first binding is current under the second")
	}
	// A record without a binding, or with a damaged one, matches nothing.
	for _, active := range []Binding{"", "0", Binding(strings.ToUpper(string(first.Binding))), first.Binding + "0"} {
		if old.Current(active) {
			t.Errorf("current under the record %q", active)
		}
	}
	if (AgentIdentity{}).Current("") {
		t.Error("an empty identity is current under an empty record")
	}
}

func TestNewBinding(t *testing.T) {
	seen := map[Binding]bool{}
	for i := 0; i < 100; i++ {
		b := NewBinding()
		if !b.Valid() || len(b) != 2*bindingBytes || bindingBytes != 16 {
			t.Fatalf("binding %q", b)
		}
		if seen[b] {
			t.Fatal("a binding was made twice")
		}
		seen[b] = true
	}
}

// A write that fails after the file was created leaves no file behind, for
// the key and for the certificate: a partial file would make every later
// CreateCA refuse to overwrite it.
func TestAFailedFirstWriteLeavesNoFile(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		dir := t.TempDir()
		certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
		calls := 0
		syncFile = func(f *os.File) error {
			calls++
			if calls == failAt {
				return errors.New("no space left on device")
			}
			return f.Sync()
		}
		_, err := CreateCA(certPath, keyPath)
		syncFile = (*os.File).Sync
		if err == nil {
			t.Fatalf("write %d failed and CreateCA returned no error", failAt)
		}
		for _, p := range []string{certPath, keyPath} {
			if _, statErr := os.Lstat(p); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("write %d failed and %s is still there (%v)", failAt, filepath.Base(p), statErr)
			}
		}
		if _, err := CreateCA(certPath, keyPath); err != nil {
			t.Errorf("after write %d failed, the next CreateCA: %v", failAt, err)
		}
	}
}

// Identify is the certificate's own half of VerifyAgent: it names the
// identity of a valid agent certificate whatever the record says, and of
// nothing else.
func TestIdentify(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	cert := issue(t, ca, testID)
	if id, err := ca.Identify(cert); err != nil || id != testID {
		t.Errorf("an agent certificate: %+v, %v", id, err)
	}
	// The record names another binding: not current, and still identified.
	if _, err := ca.VerifyAgent(cert, func(string) (Binding, error) { return NewBinding(), nil }); !errors.Is(err, ErrNotCurrent) {
		t.Fatalf("a certificate of an ended binding: %v", err)
	}
	if id, err := ca.Identify(cert); err != nil || id != testID {
		t.Errorf("a certificate of an ended binding is not identified: %+v, %v", id, err)
	}
	server, _, err := ca.IssueServer([]string{"hub.example.test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*x509.Certificate{
		"no certificate":               nil,
		"a certificate of another CA":  issue(t, other, testID),
		"the CA certificate":           ca.cert,
		"the hub's server certificate": mustParse(t, server[0]),
	} {
		if id, err := ca.Identify(c); !errors.Is(err, ErrCertificate) || id != (AgentIdentity{}) {
			t.Errorf("%s: %+v, %v", name, id, err)
		}
	}
	ca.now = func() time.Time { return cert.NotAfter }
	if id, err := ca.Identify(cert); !errors.Is(err, ErrCertificate) || id != (AgentIdentity{}) {
		t.Errorf("a certificate at its end: %+v, %v", id, err)
	}
	var none *CA
	if _, err := none.Identify(cert); !errors.Is(err, ErrNoCA) {
		t.Errorf("no CA: %v", err)
	}
}

// CreateCA syncs the directory of its two files after both are there, and a
// sync that fails is an error that leaves a complete CA.
func TestCreateCASyncsTheDirectory(t *testing.T) {
	defer func(orig func(string) error) { syncDir = orig }(syncDir)
	dir, other := t.TempDir(), t.TempDir()
	var synced []string
	syncDir = func(d string) error {
		for _, name := range []string{filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")} {
			if _, err := os.Stat(name); err != nil && d == dir {
				t.Errorf("the directory was synced before %s was written", name)
			}
		}
		synced = append(synced, d)
		return nil
	}
	if _, err := CreateCA(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != dir {
		t.Errorf("synced %v, want the one directory once", synced)
	}
	synced = nil
	if _, err := CreateCA(filepath.Join(other, "ca.crt"), filepath.Join(t.TempDir(), "ca.key")); err != nil || len(synced) != 2 {
		t.Errorf("two directories: synced %v, %v", synced, err)
	}
	// The real one works on a real directory.
	syncDir = syncDirForTest
	if err := syncDir(dir); err != nil {
		t.Errorf("syncing a directory: %v", err)
	}
	failed := t.TempDir()
	syncDir = func(string) error { return errors.New("the disk is gone") }
	cert, key := filepath.Join(failed, "ca.crt"), filepath.Join(failed, "ca.key")
	if ca, err := CreateCA(cert, key); err == nil || ca != nil || !strings.Contains(err.Error(), "could not be synced") {
		t.Fatalf("a failed sync: %v", err)
	}
	if _, err := LoadCA(cert, key); err != nil {
		t.Errorf("the CA a failed sync left does not load: %v", err)
	}
}

var syncDirForTest = syncDir
