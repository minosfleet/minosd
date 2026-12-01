package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The tests of this file hold the hub to the exact bytes of a request and of
// a certificate: they build by hand what the standard library's own builders
// will not write.

func p256(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := asn1.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// gnURI is a GeneralName that holds a URI, whatever its text.
func gnURI(s string) asn1.RawValue {
	return asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(s)}
}

// san builds a subject alternative name extension from raw GeneralNames.
func san(t *testing.T, names ...asn1.RawValue) pkix.Extension {
	t.Helper()
	return pkix.Extension{Id: oidSubjectAltName, Value: mustMarshal(t, names)}
}

// requestParts is a certificate request taken apart, so that a test can
// change one part and sign the result again.
type requestParts struct {
	Version int
	Subject asn1.RawValue
	SPKI    asn1.RawValue
	// Attrs is the whole [0] element; Attributes, when set, replaces its
	// content with these attributes, in this order.
	Attrs      asn1.RawValue
	attributes [][]byte
}

// goodRequestParts returns the parts of the request NewAgentCSR writes for
// the key.
func goodRequestParts(t *testing.T, key crypto.Signer, clusterID string) requestParts {
	t.Helper()
	der, err := NewAgentCSR(key, clusterID)
	if err != nil {
		t.Fatal(err)
	}
	var outer struct {
		TBS asn1.RawValue
		Alg asn1.RawValue
		Sig asn1.BitString
	}
	if rest, err := asn1.Unmarshal(der, &outer); err != nil || len(rest) != 0 {
		t.Fatal(err)
	}
	var parts struct {
		Version int
		Subject asn1.RawValue
		SPKI    asn1.RawValue
		Attrs   asn1.RawValue
	}
	if rest, err := asn1.Unmarshal(outer.TBS.FullBytes, &parts); err != nil || len(rest) != 0 {
		t.Fatal(err)
	}
	return requestParts{Version: parts.Version, Subject: parts.Subject, SPKI: parts.SPKI, Attrs: parts.Attrs}
}

// sign assembles the parts into a request signed by the key with ECDSA and
// SHA-256.
func (p requestParts) sign(t *testing.T, signer *ecdsa.PrivateKey) []byte {
	t.Helper()
	attrs := p.Attrs
	if p.attributes != nil {
		attrs = asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: bytes.Join(p.attributes, nil)}
	}
	tbs := mustMarshal(t, struct {
		Version int
		Subject asn1.RawValue
		SPKI    asn1.RawValue
		Attrs   asn1.RawValue
	}{p.Version, p.Subject, p.SPKI, attrs})
	digest := sha256.Sum256(tbs)
	sig, err := ecdsa.SignASN1(rand.Reader, signer, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return mustMarshal(t, struct {
		TBS asn1.RawValue
		Alg pkix.AlgorithmIdentifier
		Sig asn1.BitString
	}{asn1.RawValue{FullBytes: tbs}, pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}}, asn1.BitString{Bytes: sig, BitLength: len(sig) * 8}})
}

// extensionRequest is the attribute that asks for the extension lists, in
// the order given, each list one value of the attribute's set.
func extensionRequest(t *testing.T, lists ...[]pkix.Extension) []byte {
	t.Helper()
	var values []byte
	for _, list := range lists {
		values = append(values, mustMarshal(t, list)...)
	}
	return mustMarshal(t, struct {
		Type   asn1.ObjectIdentifier
		Values asn1.RawValue
	}{oidExtensionRequest, asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: values}})
}

// The signed part the hub expects is the signed part the agent's own
// function writes, for every shape of identifier. An identifier with an
// underscore gets its subject in another string type; the hub expects that
// too.
func TestExpectedRequestIsWhatAnAgentSends(t *testing.T) {
	ca := newTestCA(t)
	for _, id := range []string{testID.ClusterID, "a", "A.b-c", "cl_1", strings.Repeat("a", 64)} {
		key := p256(t)
		der, err := NewAgentCSR(key, id)
		if err != nil {
			t.Fatal(err)
		}
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil {
			t.Fatal(err)
		}
		want, err := requestInfoDER(id, &key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(csr.RawTBSCertificateRequest, want) {
			t.Errorf("%q: the expected bytes are not the bytes of NewAgentCSR", id)
		}
		if err := ca.CheckAgentRequest(der, id); err != nil {
			t.Errorf("%q: %v", id, err)
		}
		if len(der) > MaxCSRBytes/4 {
			t.Errorf("%q: a request of %d bytes; the limit of %d is not far above every real one", id, len(der), MaxCSRBytes)
		}
		// The same request taken apart and signed again is accepted: what
		// the cases of the next test change is the only thing wrong with
		// them.
		if err := ca.CheckAgentRequest(goodRequestParts(t, key, id).sign(t, key), id); err != nil {
			t.Errorf("%q, signed again: %v", id, err)
		}
	}
}

// A request may hold things the parser reads past: names of kinds it does
// not know, attributes it skips, a version it only reports, a second
// spelling of the same URI or subject. None of them is signed.
func TestRequestWithMoreThanTheParserShowsIsRefused(t *testing.T) {
	ca := newTestCA(t)
	id := testID.ClusterID
	cu := clusterURI(id)
	key := p256(t)

	// Built through the library, with a hand-written name extension.
	withSAN := func(names ...asn1.RawValue) *x509.CertificateRequest {
		return &x509.CertificateRequest{
			Subject: pkix.Name{CommonName: id}, SignatureAlgorithm: x509.ECDSAWithSHA256,
			ExtraExtensions: []pkix.Extension{san(t, names...)},
		}
	}
	if err := ca.CheckAgentRequest(rawCSR(t, key, withSAN(gnURI(cu))), id); err != nil {
		t.Fatalf("the hand-written name extension with the right URI alone is refused: %v", err)
	}

	otherName := mustMarshal(t, struct {
		OID asn1.ObjectIdentifier
		V   asn1.RawValue `asn1:"tag:0,explicit"`
	}{asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 20, 2, 3}, asn1.RawValue{Tag: asn1.TagUTF8String, Bytes: []byte("admin@corp.example")}})
	var otherNameGN asn1.RawValue
	if _, err := asn1.Unmarshal(otherName, &otherNameGN); err != nil {
		t.Fatal(err)
	}
	otherNameGN = asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: otherNameGN.Bytes}
	directoryName := mustMarshal(t, pkix.Name{CommonName: "hub.example", Organization: []string{"system:masters"}}.ToRDNSequence())

	cases := map[string][]byte{
		"the URI and an otherName":   rawCSR(t, key, withSAN(gnURI(cu), otherNameGN)),
		"the URI and a registeredID": rawCSR(t, key, withSAN(gnURI(cu), asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 8, Bytes: []byte{0x2a, 0x03}})),
		"the URI and a directoryName": rawCSR(t, key, withSAN(gnURI(cu),
			asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 4, IsCompound: true, Bytes: directoryName})),
		"the URI twice": rawCSR(t, key, withSAN(gnURI(cu), gnURI(cu))),
		"the name extension marked critical": rawCSR(t, key, func() *x509.CertificateRequest {
			r := withSAN(gnURI(cu))
			r.ExtraExtensions[0].Critical = true
			return r
		}()),
		"signed with SHA-384": rawCSR(t, key, func() *x509.CertificateRequest {
			r := withSAN(gnURI(cu))
			r.SignatureAlgorithm = x509.ECDSAWithSHA384
			return r
		}()),
	}
	// Other spellings of the URI. Several of them read back from the parser
	// as the very text the hub expects.
	for _, u := range []string{
		"MINOSD://cluster/" + id, cu + "#", cu + "?", cu + "/", "minosd://CLUSTER/" + id, "minosd://cluster./" + id,
		"minosd://@cluster/" + id, "minosd://u:p@cluster/" + id, "minosd://cluster:/" + id, "minosd://cluster:443/" + id,
		"minosd://cluster/" + strings.Replace(id, "-", "%2D", 1), "minosd://cluster/" + strings.Replace(id, "c", "%63", 1),
		"minosd://cluster//" + id, "minosd://cluster/./" + id, cu + "#frag", "minosd:///cluster/" + id, "minosd:cluster/" + id,
		cu + "%00", cu + " ", cu + "\n", cu + "\x00",
	} {
		cases["the URI written "+strings.NewReplacer("\x00", `\0`, "\n", `\n`).Replace(u)] = rawCSR(t, key, withSAN(gnURI(u)))
	}

	// Subjects that read as CN=<cluster> and are other bytes.
	cn, ou := asn1.ObjectIdentifier{2, 5, 4, 3}, asn1.ObjectIdentifier{2, 5, 4, 11}
	withSubject := func(der []byte) []byte {
		r := withSAN(gnURI(cu))
		r.Subject, r.RawSubject = pkix.Name{}, der
		return rawCSR(t, key, r)
	}
	type atv struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}
	cnAs := func(tag int, value []byte) []byte {
		return withSubject(mustMarshal(t, []any{mustSet(t, atv{cn, asn1.RawValue{Tag: tag, Bytes: value}})}))
	}
	var bmp []byte
	for _, c := range []byte(id) {
		bmp = append(bmp, 0, c)
	}
	cases["the common name as an IA5String"] = cnAs(asn1.TagIA5String, []byte(id))
	cases["the common name as a UTF8String"] = cnAs(asn1.TagUTF8String, []byte(id))
	cases["the common name as a T61String"] = cnAs(asn1.TagT61String, []byte(id))
	cases["the common name as a BMPString"] = cnAs(asn1.TagBMPString, bmp)
	cases["two common names, another first"] = withSubject(mustMarshal(t, pkix.RDNSequence{{{Type: cn, Value: "evil"}}, {{Type: cn, Value: id}}}))
	cases["a common name and a unit in one set"] = withSubject(mustMarshal(t, pkix.RDNSequence{{{Type: cn, Value: id}, {Type: ou, Value: "x"}}}))
	cases["an attribute of an unknown type before the common name"] = withSubject(mustMarshal(t,
		pkix.RDNSequence{{{Type: asn1.ObjectIdentifier{1, 2, 3, 4}, Value: "x"}}, {{Type: cn, Value: id}}}))

	// Taken apart and signed again with one part changed.
	challengePassword := mustMarshal(t, struct {
		Type   asn1.ObjectIdentifier
		Values []string `asn1:"set"`
	}{asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 7}, []string{"pw"}})
	nameOnly := []pkix.Extension{san(t, gnURI(cu))}
	basicConstraintsCA := mustMarshal(t, struct {
		IsCA bool `asn1:"optional"`
	}{true})
	askForCA := []pkix.Extension{{Id: oidBasicConstraints, Critical: true, Value: basicConstraintsCA}}
	change := func(signer *ecdsa.PrivateKey, mut func(*requestParts)) []byte {
		p := goodRequestParts(t, key, id)
		mut(&p)
		return p.sign(t, signer)
	}
	if err := ca.CheckAgentRequest(change(key, func(p *requestParts) { p.attributes = [][]byte{extensionRequest(t, nameOnly)} }), id); err != nil {
		t.Fatalf("the hand-written attribute with the name alone is refused: %v", err)
	}
	cases["version 2"] = change(key, func(p *requestParts) { p.Version = 2 })
	cases["version 1"] = change(key, func(p *requestParts) { p.Version = 1 })
	cases["a second attribute, a challenge password"] = change(key, func(p *requestParts) {
		p.attributes = [][]byte{extensionRequest(t, nameOnly), challengePassword}
	})
	cases["a challenge password before the extension request"] = change(key, func(p *requestParts) {
		p.attributes = [][]byte{challengePassword, extensionRequest(t, nameOnly)}
	})
	cases["the extension request twice"] = change(key, func(p *requestParts) {
		p.attributes = [][]byte{extensionRequest(t, nameOnly), extensionRequest(t, nameOnly)}
	})
	cases["a second value in the extension request that asks for a CA"] = change(key, func(p *requestParts) {
		p.attributes = [][]byte{extensionRequest(t, nameOnly, askForCA)}
	})
	cases["no attribute"] = change(key, func(p *requestParts) { p.attributes = [][]byte{} })
	cases["signed with another key"] = change(p256(t), func(*requestParts) {})
	caSPKI, err := x509.MarshalPKIXPublicKey(ca.key.Public())
	if err != nil {
		t.Fatal(err)
	}
	cases["the CA's public key under another key's signature"] = change(p256(t), func(p *requestParts) { p.SPKI = asn1.RawValue{FullBytes: caSPKI} })

	// The same request with the outer length written in more bytes than
	// DER allows.
	good := rawCSR(t, key, withSAN(gnURI(cu)))
	switch good[1] {
	case 0x81:
		cases["a length that is not minimal"] = append([]byte{0x30, 0x82, 0x00, good[2]}, good[3:]...)
	case 0x82:
		cases["a length that is not minimal"] = append([]byte{0x30, 0x83, 0x00, good[2], good[3]}, good[4:]...)
	default:
		t.Fatalf("the request's first length byte is %#x", good[1])
	}

	for name, csr := range cases {
		if _, err := ca.SignAgent(csr, testID); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: signed, or refused for another reason: %v", name, err)
		}
		if err := ca.CheckAgentRequest(csr, id); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: CheckAgentRequest: %v", name, err)
		}
	}
}

// mustSet wraps one value into a SET, as a relative distinguished name is.
func mustSet(t *testing.T, v any) asn1.RawValue {
	t.Helper()
	return asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSet, IsCompound: true, Bytes: mustMarshal(t, v)}
}

// An identifier that is not in the accepted form is refused as an identity,
// before anything is parsed, whatever the request says.
func TestCheckAgentRequestRefusesABadIdentifier(t *testing.T) {
	ca := newTestCA(t)
	key := p256(t)
	// A request that names "a/b" throughout, as a caller with that
	// identifier would hope to see accepted.
	csr := rawCSR(t, key, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "a/b"}, SignatureAlgorithm: x509.ECDSAWithSHA256,
		ExtraExtensions: []pkix.Extension{san(t, gnURI(clusterURI("a/b")))},
	})
	for _, id := range []string{"a/b", "", "-a", "a b", strings.Repeat("a", 65)} {
		if err := ca.CheckAgentRequest(csr, id); !errors.Is(err, ErrBadIdentity) {
			t.Errorf("identifier %q: %v", id, err)
		}
	}
}

// forge signs any template with the CA key: what a holder of the key, or a
// fault in issuing, could produce.
func forge(t *testing.T, ca *CA, tmpl *x509.Certificate, pub crypto.PublicKey) *x509.Certificate {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, withSerialAndDates(t, tmpl), ca.cert, pub, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return mustParse(t, der)
}

// withSerialAndDates fills what a template left open: a serial number, and
// dates around now.
func withSerialAndDates(t *testing.T, tmpl *x509.Certificate) *x509.Certificate {
	t.Helper()
	if tmpl.SerialNumber == nil {
		serial, err := newSerial()
		if err != nil {
			t.Fatal(err)
		}
		tmpl.SerialNumber = serial
	}
	if tmpl.NotBefore.IsZero() {
		tmpl.NotBefore, tmpl.NotAfter = time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	}
	return tmpl
}

// agentTemplate is the template of an agent certificate for testID, without
// its name.
func agentTemplate() *x509.Certificate {
	return &x509.Certificate{
		Subject: pkix.Name{CommonName: testID.ClusterID}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true,
	}
}

// What "an agent certificate" is, held from the verifying side: a
// certificate that the CA's key signed and that is not exactly in the issued
// form is refused. Only a holder of the CA key or a fault in issuing could
// make these.
func TestCertificateOutsideTheAgentFormIsRefused(t *testing.T) {
	ca := newTestCA(t)
	key := p256(t)
	good := testID.uri()
	named := func(mut func(*x509.Certificate)) *x509.Certificate {
		tmpl := agentTemplate()
		tmpl.URIs = []*url.URL{mustURL(t, good)}
		mut(tmpl)
		return tmpl
	}
	withSAN := func(names ...asn1.RawValue) *x509.Certificate {
		tmpl := agentTemplate()
		tmpl.ExtraExtensions = []pkix.Extension{san(t, names...)}
		return tmpl
	}
	// Both ways of building the right certificate are accepted.
	for name, tmpl := range map[string]*x509.Certificate{
		"through the library": named(func(*x509.Certificate) {}), "with a hand-written name": withSAN(gnURI(good)),
		"valid for exactly the longest time": named(func(c *x509.Certificate) {
			c.NotBefore = time.Now().Add(-backdate).Truncate(time.Second)
			c.NotAfter = c.NotBefore.Add(AgentCertificateLifetime + backdate)
		}),
	} {
		if id, err := ca.verifyAgent(forge(t, ca, tmpl, key.Public())); err != nil || id != testID {
			t.Fatalf("the right certificate, %s, is refused: %+v, %v", name, id, err)
		}
	}

	cases := map[string]*x509.Certificate{}
	binding := string(testID.Binding)
	for _, u := range []string{
		"MINOSD://cluster/" + testID.ClusterID + "/binding/" + binding, good + "#", good + "?", good + "/",
		strings.Replace(good, "cluster/", "CLUSTER/", 1), strings.Replace(good, "//cluster/", "//@cluster/", 1),
		strings.Replace(good, "//cluster/", "//cluster:/", 1), strings.Replace(good, "//cluster/", "//cluster./", 1),
		strings.Replace(good, "0123", "%30123", 1), good[:len(good)-32] + strings.ToUpper(binding),
		good + "%00", good[:len(good)-1], good + "0", strings.Replace(good, "/binding/", "//binding/", 1),
		strings.Replace(good, "/binding/", "/Binding/", 1), good + "#x", strings.Replace(good, "minosd://", "minosd:", 1),
	} {
		cases["the URI written "+u] = withSAN(gnURI(u))
	}
	cases["the URI twice"] = withSAN(gnURI(good), gnURI(good))
	cases["the URI and a registeredID"] = withSAN(gnURI(good), asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 8, Bytes: []byte{0x2a, 0x03}})
	cases["the name extension marked critical"] = func() *x509.Certificate {
		tmpl := withSAN(gnURI(good))
		tmpl.ExtraExtensions[0].Critical = true
		return tmpl
	}()
	cases["another subject"] = named(func(c *x509.Certificate) {
		c.Subject = pkix.Name{CommonName: "hub.example", Organization: []string{"system:masters"}}
	})
	cases["the subject of another cluster"] = named(func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "cl-other"} })
	cases["an organization beside the common name"] = named(func(c *x509.Certificate) { c.Subject.Organization = []string{"system:masters"} })
	cases["no subject"] = named(func(c *x509.Certificate) { c.Subject = pkix.Name{} })
	cases["any purpose"] = named(func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageAny} })
	cases["client authentication twice"] = named(func(c *x509.Certificate) {
		c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageClientAuth}
	})
	cases["no purpose"] = named(func(c *x509.Certificate) { c.ExtKeyUsage = nil })
	cases["no key usage"] = named(func(c *x509.Certificate) { c.KeyUsage = 0 })
	cases["a second key usage"] = named(func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageKeyEncipherment })
	cases["an unknown extension that is not critical"] = named(func(c *x509.Certificate) {
		c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 2, 3, 4}, Value: []byte{5, 0}}}
	})
	cases["a subject key identifier"] = named(func(c *x509.Certificate) { c.SubjectKeyId = []byte{1, 2, 3, 4} })
	cases["no basic constraints"] = named(func(c *x509.Certificate) { c.BasicConstraintsValid = false })
	cases["valid for five years"] = named(func(c *x509.Certificate) {
		c.NotBefore, c.NotAfter = time.Now().Add(-time.Minute), time.Now().Add(5*365*24*time.Hour)
	})
	cases["valid one second longer than the longest time"] = named(func(c *x509.Certificate) {
		c.NotBefore = time.Now().Add(-backdate).Truncate(time.Second)
		c.NotAfter = c.NotBefore.Add(AgentCertificateLifetime + backdate + time.Second)
	})
	for name, tmpl := range cases {
		der, err := x509.CreateCertificate(rand.Reader, withSerialAndDates(t, tmpl), ca.cert, key.Public(), ca.key)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			// The library does not read it at all: it never reaches the
			// hub's own checks.
			continue
		}
		if id, err := ca.verifyAgent(cert); !errors.Is(err, ErrCertificate) || id != (AgentIdentity{}) {
			t.Errorf("%s: accepted as %+v, %v", name, id, err)
		}
	}

	// Keys an agent does not have.
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, pub := range map[string]crypto.PublicKey{"an RSA key": rsaKey.Public(), "a P-384 key": p384.Public()} {
		if id, err := ca.verifyAgent(forge(t, ca, named(func(*x509.Certificate) {}), pub)); !errors.Is(err, ErrCertificate) {
			t.Errorf("%s: accepted as %+v, %v", name, id, err)
		}
	}

	// A certificate under an intermediate that the CA key signed, and one
	// under another authority that copies the CA's name, serial and key
	// identifier.
	interKey := p256(t)
	inter := forge(t, ca, &x509.Certificate{
		Subject: pkix.Name{CommonName: "inter"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, interKey.Public())
	lookKey := p256(t)
	lookTmpl := &x509.Certificate{
		SerialNumber: ca.cert.SerialNumber, Subject: ca.cert.Subject, NotBefore: ca.cert.NotBefore, NotAfter: ca.cert.NotAfter,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true, SubjectKeyId: ca.cert.SubjectKeyId,
	}
	lookDER, err := x509.CreateCertificate(rand.Reader, lookTmpl, lookTmpl, lookKey.Public(), lookKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, signer := range map[string]struct {
		cert *x509.Certificate
		key  *ecdsa.PrivateKey
	}{"an intermediate": {inter, interKey}, "a look-alike authority": {mustParse(t, lookDER), lookKey}} {
		tmpl := named(func(c *x509.Certificate) {
			c.SerialNumber = big.NewInt(7)
			c.NotBefore, c.NotAfter = time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
		})
		der, err := x509.CreateCertificate(rand.Reader, tmpl, signer.cert, key.Public(), signer.key)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := ca.verifyAgent(mustParse(t, der)); !errors.Is(err, ErrCertificate) {
			t.Errorf("a certificate under %s: accepted as %+v, %v", name, id, err)
		}
	}
}

// SignAgent reads back what it signed. A fault in issuing (here: the signing
// step is given another template, another key, or another signer) yields an
// error and no certificate.
func TestSignAgentHandsOutNothingButWhatItWasAskedFor(t *testing.T) {
	ca := newTestCA(t)
	_, csr := agentCSR(t, testID.ClusterID)
	otherKey := p256(t)
	other := newTestCA(t)
	type fault func(tmpl *x509.Certificate, pub *any, signer *any)
	run := func(f fault) ([]byte, error) {
		createCertificate = func(r io.Reader, tmpl, parent *x509.Certificate, pub, priv any) ([]byte, error) {
			f(tmpl, &pub, &priv)
			return x509.CreateCertificate(r, tmpl, parent, pub, priv)
		}
		defer func() { createCertificate = x509.CreateCertificate }()
		return ca.SignAgent(csr, testID)
	}
	if der, err := run(func(*x509.Certificate, *any, *any) {}); err != nil || len(der) == 0 {
		t.Fatalf("without a fault: %v", err)
	}
	for name, f := range map[string]fault{
		"valid a second longer": func(c *x509.Certificate, _, _ *any) { c.NotAfter = c.NotAfter.Add(time.Second) },
		"valid for a year":      func(c *x509.Certificate, _, _ *any) { c.NotAfter = c.NotAfter.Add(365 * 24 * time.Hour) },
		"a subject from the request's side": func(c *x509.Certificate, _, _ *any) {
			c.Subject = pkix.Name{CommonName: testID.ClusterID, Organization: []string{"system:masters"}}
		},
		"the subject of another cluster": func(c *x509.Certificate, _, _ *any) { c.Subject = pkix.Name{CommonName: "cl-other"} },
		"the name of another cluster": func(c *x509.Certificate, _, _ *any) {
			c.URIs = []*url.URL{mustURL(t, AgentIdentity{ClusterID: "cl-other", Binding: testID.Binding}.uri())}
		},
		"the name of another binding": func(c *x509.Certificate, _, _ *any) {
			c.URIs = []*url.URL{mustURL(t, AgentIdentity{ClusterID: testID.ClusterID, Binding: "ffffffffffffffffffffffffffffffff"}.uri())}
		},
		"a DNS name": func(c *x509.Certificate, _, _ *any) { c.DNSNames = []string{"hub.example"} },
		"server authentication": func(c *x509.Certificate, _, _ *any) {
			c.ExtKeyUsage = append(c.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
		},
		"a CA":           func(c *x509.Certificate, _, _ *any) { c.IsCA = true; c.KeyUsage |= x509.KeyUsageCertSign },
		"another key":    func(_ *x509.Certificate, pub, _ *any) { *pub = otherKey.Public() },
		"another signer": func(_ *x509.Certificate, _, signer *any) { *signer = other.key },
	} {
		if der, err := run(f); err == nil || der != nil {
			t.Errorf("%s: a certificate was handed out (%d bytes, %v)", name, len(der), err)
		}
	}
}

// The hub's one question about a presented certificate. The identity comes
// back only with a nil error, so a caller that drops the error holds nothing
// to compare.
func TestVerifyAgentAsksTheRecord(t *testing.T) {
	ca, other := newTestCA(t), newTestCA(t)
	cert := issue(t, ca, testID)
	record := func(b Binding, err error) (func(string) (Binding, error), *[]string) {
		var asked []string
		return func(clusterID string) (Binding, error) {
			asked = append(asked, clusterID)
			return b, err
		}, &asked
	}

	current, asked := record(testID.Binding, nil)
	if id, err := ca.VerifyAgent(cert, current); err != nil || id != testID {
		t.Fatalf("the current certificate: %+v, %v", id, err)
	}
	if len(*asked) != 1 || (*asked)[0] != testID.ClusterID {
		t.Errorf("the record was asked for %v", *asked)
	}

	// An attach that has ended: another binding, none, a damaged one.
	for _, b := range []Binding{NewBinding(), "", "0", Binding(strings.ToUpper(string(testID.Binding))), testID.Binding + "0"} {
		current, _ := record(b, nil)
		if id, err := ca.VerifyAgent(cert, current); !errors.Is(err, ErrNotCurrent) || id != (AgentIdentity{}) {
			t.Errorf("the record holds %q: %+v, %v", b, id, err)
		}
	}

	// The record could not be read: refused, and the cause is passed on.
	unreadable := errors.New("the store is away")
	current, _ = record(testID.Binding, unreadable)
	if id, err := ca.VerifyAgent(cert, current); !errors.Is(err, unreadable) || errors.Is(err, ErrNotCurrent) || id != (AgentIdentity{}) {
		t.Errorf("an unreadable record: %+v, %v", id, err)
	}

	// Not a certificate of this CA: refused before the record is asked.
	for name, c := range map[string]*x509.Certificate{"another CA's": issue(t, other, testID), "none": nil, "the CA's own": ca.cert} {
		current, asked := record(testID.Binding, nil)
		if id, err := ca.VerifyAgent(c, current); !errors.Is(err, ErrCertificate) || id != (AgentIdentity{}) {
			t.Errorf("%s: %+v, %v", name, id, err)
		}
		if len(*asked) != 0 {
			t.Errorf("%s: the record was asked for a certificate that is not valid", name)
		}
	}
	if id, err := ca.VerifyAgent(cert, nil); err == nil || id != (AgentIdentity{}) {
		t.Errorf("without a record: %+v, %v", id, err)
	}

	// Past its dates, with a current binding.
	ca.now = func() time.Time { return cert.NotAfter }
	current, _ = record(testID.Binding, nil)
	if id, err := ca.VerifyAgent(cert, current); !errors.Is(err, ErrCertificate) || id != (AgentIdentity{}) {
		t.Errorf("at the end of its dates: %+v, %v", id, err)
	}
}

// A CA that this package did not make refuses instead of failing the
// program.
func TestACAThatWasNotMadeRefuses(t *testing.T) {
	good := newTestCA(t)
	_, csr := agentCSR(t, testID.ClusterID)
	cert := issue(t, good, testID)
	current := func(string) (Binding, error) { return testID.Binding, nil }
	var none *CA
	for name, ca := range map[string]*CA{"nil": none, "zero": {}, "a certificate alone": {cert: good.cert}, "no clock": {cert: good.cert, key: good.key}} {
		if id, err := ca.VerifyAgent(cert, current); !errors.Is(err, ErrNoCA) || id != (AgentIdentity{}) {
			t.Errorf("%s: VerifyAgent: %+v, %v", name, id, err)
		}
		if id, err := ca.verifyAgent(cert); !errors.Is(err, ErrNoCA) || id != (AgentIdentity{}) {
			t.Errorf("%s: verifyAgent: %+v, %v", name, id, err)
		}
		if der, err := ca.SignAgent(csr, testID); !errors.Is(err, ErrNoCA) || der != nil {
			t.Errorf("%s: SignAgent: %v", name, err)
		}
		if err := ca.CheckAgentRequest(csr, testID.ClusterID); !errors.Is(err, ErrNoCA) {
			t.Errorf("%s: CheckAgentRequest: %v", name, err)
		}
		if chain, key, err := ca.IssueServer([]string{"hub.example"}, nil); !errors.Is(err, ErrNoCA) || chain != nil || key != nil {
			t.Errorf("%s: IssueServer: %v", name, err)
		}
		if pool := ca.Pool(); pool == nil || !pool.Equal(x509.NewCertPool()) {
			t.Errorf("%s: Pool is nil or not empty", name)
		}
		if got := ca.CertificatePEM(); got != nil {
			t.Errorf("%s: CertificatePEM returned %d bytes", name, len(got))
		}
		if got := ca.Fingerprint(); got != "" {
			t.Errorf("%s: Fingerprint %q", name, got)
		}
	}
	if pool := good.Pool(); pool.Equal(x509.NewCertPool()) {
		t.Error("the pool of a real CA is empty")
	}
}

// The hub's certificate names hosts and addresses, and nothing that matches
// more than one host or no host.
func TestIssueServerRefusesWhatIsNotAName(t *testing.T) {
	ca := newTestCA(t)
	for _, name := range []string{
		"", "*", "*.example", "hub.*.example", "a b", "minosd link CA", "hub.example.", ".hub.example", "hub..example",
		"-hub.example", "hub-.example", "a_b.example", "hub.example\n", "hub.example\x00", "hub.example/x", "hub.example:443",
		"10.0.0.1", "::1", "1.2.3", "01.2.3.4", "1.2.3.4.5", "256.1.1.1", "hub.example.7", "8443", "7.0x7f", "0x7f.0x1", "0x7f000001", "1.2.0x3", "1.2.3.0x4", "hub.0X7F", "hub.0x", "0x", "hüb.example", strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 127) + "a",
	} {
		if chain, key, err := ca.IssueServer([]string{name}, nil); err == nil || chain != nil || key != nil {
			t.Errorf("a certificate was issued for the name %q", name)
		}
		// One bad name refuses the call, also beside a good one.
		if _, _, err := ca.IssueServer([]string{"hub.example", name}, []net.IP{net.ParseIP("10.0.0.1")}); err == nil {
			t.Errorf("a certificate was issued for the name %q beside a good one", name)
		}
	}
	for _, ip := range []net.IP{nil, {}, {1, 2, 3}, {1, 2, 3, 4, 5}} {
		if chain, key, err := ca.IssueServer([]string{"hub.example"}, []net.IP{ip}); err == nil || chain != nil || key != nil {
			t.Errorf("a certificate was issued for the address %v", []byte(ip))
		}
	}
	names := []string{"hub.example", "localhost", "HUB.Example", "xn--hb-xka.example", "a", "1a.example", "1.example", "0x7f.example", "hub.x7f", "hub.0x7g", "hub.1-2", strings.Repeat("a", 63) + ".example"}
	ips := []net.IP{net.ParseIP("10.0.0.1"), net.ParseIP("::1"), net.ParseIP("10.0.0.2").To4()}
	chain, _, err := ca.IssueServer(names, ips)
	if err != nil {
		t.Fatalf("good names and addresses: %v", err)
	}
	cert := mustParse(t, chain[0])
	if strings.Join(cert.DNSNames, " ") != strings.Join(names, " ") || len(cert.IPAddresses) != len(ips) {
		t.Errorf("names %v, addresses %v", cert.DNSNames, cert.IPAddresses)
	}
}

// caFiles writes a CA certificate and its key the way CreateCA does and
// returns the two paths.
func caFiles(t *testing.T, certDER []byte, key *ecdsa.PrivateKey) (certPath, keyPath string) {
	t.Helper()
	dir := t.TempDir()
	certPath, keyPath = filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func caTemplate(notBefore, notAfter time.Time) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: caCommonName}, NotBefore: notBefore, NotAfter: notAfter,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}
}

// loadError loads the CA and returns the text of the refusal.
func loadError(t *testing.T, certPath, keyPath string) string {
	t.Helper()
	ca, err := LoadCA(certPath, keyPath)
	if err == nil || ca != nil {
		return ""
	}
	if errors.Unwrap(err) != nil {
		t.Errorf("the refusal wraps another error: %v", err)
	}
	return err.Error()
}

// What LoadCA says it refuses about the certificate, each with its own
// answer: a CA outside its dates, and a CA certificate that another key
// signed.
func TestLoadCARefusesACertificateItCannotStandOn(t *testing.T) {
	key := p256(t)
	now := time.Now()
	selfSigned := func(notBefore, notAfter time.Time) []byte {
		tmpl := caTemplate(notBefore, notAfter)
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	if _, err := LoadCA(caFiles(t, selfSigned(now.Add(-time.Hour), now.Add(time.Hour)), key)); err != nil {
		t.Fatalf("a CA inside its dates: %v", err)
	}
	const dates = "pki: the CA certificate is outside its dates"
	certPath, keyPath := caFiles(t, selfSigned(now.Add(-2*time.Hour), now.Add(-time.Hour)), key)
	if got := loadError(t, certPath, keyPath); got != dates {
		t.Errorf("a CA past its dates: %q", got)
	}
	certPath, keyPath = caFiles(t, selfSigned(now.Add(time.Hour), now.Add(2*time.Hour)), key)
	if got := loadError(t, certPath, keyPath); got != dates {
		t.Errorf("a CA before its dates: %q", got)
	}

	// A CA certificate for this key that another authority signed.
	other := newTestCA(t)
	crossSigned, err := x509.CreateCertificate(rand.Reader, caTemplate(now.Add(-time.Hour), now.Add(time.Hour)), other.cert, key.Public(), other.key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath = caFiles(t, crossSigned, key)
	if got := loadError(t, certPath, keyPath); got != "pki: the CA certificate is not self-signed" {
		t.Errorf("a CA certificate signed by another authority: %q", got)
	}
}

// What LoadCA refuses about the content of the key file. Each refusal is a
// fixed sentence that wraps nothing: a parser's error may quote what it
// read, and what it read here is the key.
func TestLoadCARefusesAKeyFileItCannotRead(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if _, err := CreateCA(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(keyPEM)
	write := func(content []byte) string {
		p := filepath.Join(dir, "case.key")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pkcs8 := func(key any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const (
		onePEM  = "pki: the CA key file must hold exactly one PKCS #8 private key in PEM"
		notKey  = "pki: the CA key file does not hold a PKCS #8 private key"
		notP256 = "pki: the CA key must be an ECDSA P-256 key"
		large   = "pki: the CA key file is too large to be a key"
	)
	// The key's own bytes with the end cut off: PEM that decodes and a
	// PKCS #8 structure that does not parse.
	cut := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: block.Bytes[:len(block.Bytes)-8]})
	for name, c := range map[string]struct {
		content []byte
		want    string
	}{
		"empty":              {nil, onePEM},
		"not PEM":            {block.Bytes, onePEM},
		"the key twice":      {append(append([]byte{}, keyPEM...), keyPEM...), onePEM},
		"text after the key": {append(append([]byte{}, keyPEM...), "x\n"...), onePEM},
		"another PEM type":   {pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: block.Bytes}), onePEM},
		"a cut key":          {cut, notKey},
		"a P-384 key":        {pkcs8(p384), notP256},
		"an RSA key":         {pkcs8(rsaKey), notP256},
		"the key and blank lines above the size limit": {append(append([]byte{}, keyPEM...), bytes.Repeat([]byte("\n"), maxKeyFileBytes)...), large},
	} {
		got := loadError(t, certPath, write(c.content))
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if strings.Contains(got, string(block.Bytes[:8])) || strings.Contains(got, strings.Split(string(keyPEM), "\n")[1][:16]) {
			t.Errorf("%s: the refusal quotes the key file", name)
		}
	}
	// Blank lines up to the limit are still a key file: the case above is
	// refused for its size and for nothing else.
	padded := append(append([]byte{}, keyPEM...), bytes.Repeat([]byte("\n"), maxKeyFileBytes-len(keyPEM))...)
	if _, err := LoadCA(certPath, write(padded)); err != nil {
		t.Errorf("a key file of exactly the size limit: %v", err)
	}
}

// The file that is read is the file that was looked at: when another file
// stands at the path by the time it is opened, the key is refused, even if
// that file would pass every check by itself.
func TestLoadCARefusesAKeyFileSwappedBeforeItIsOpened(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if _, err := CreateCA(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	twin := filepath.Join(dir, "twin.key")
	if err := os.WriteFile(twin, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCA(certPath, twin); err != nil {
		t.Fatalf("the twin is a good key file by itself: %v", err)
	}
	openKeyFile = func(string) (*os.File, error) { return os.Open(twin) }
	defer func() { openKeyFile = os.Open }()
	if _, err := LoadCA(certPath, keyPath); !errors.Is(err, ErrKeyFile) {
		t.Errorf("a file swapped between the look and the opening: %v", err)
	}
}

// One CA serves many calls at once (run with the race detector).
func TestOneCAUsedFromManyGoroutines(t *testing.T) {
	ca := newTestCA(t)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				id := AgentIdentity{ClusterID: testID.ClusterID, Binding: NewBinding()}
				key, err := NewAgentKey()
				if err != nil {
					t.Error(err)
					return
				}
				csr, err := NewAgentCSR(key, id.ClusterID)
				if err != nil {
					t.Error(err)
					return
				}
				der, err := ca.SignAgent(csr, id)
				if err != nil {
					t.Error(err)
					return
				}
				cert, err := x509.ParseCertificate(der)
				if err != nil {
					t.Error(err)
					return
				}
				got, err := ca.VerifyAgent(cert, func(string) (Binding, error) { return id.Binding, nil })
				if err != nil || got != id {
					t.Errorf("identity %+v, %v", got, err)
				}
				ca.Pool()
				ca.Fingerprint()
				ca.CertificatePEM()
				if i == 0 {
					if _, _, err := ca.IssueServer([]string{"hub.example"}, nil); err != nil {
						t.Error(err)
					}
				}
			}
		}()
	}
	wg.Wait()
}

// The algorithm identifier beside the signed part is not under the
// signature, and Go's parser ignores its parameters for ECDSA: a request
// could carry free bytes there. The hub takes only the one encoding.
func TestRequestWithAlgorithmParametersIsRefused(t *testing.T) {
	ca := newTestCA(t)
	id := testID.ClusterID
	key, err := NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	good, err := NewAgentCSR(key, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := ca.CheckAgentRequest(good, id); err != nil {
		t.Fatalf("an agent's own request is refused: %v", err)
	}
	var outer struct {
		Info      asn1.RawValue
		Algorithm asn1.RawValue
		Signature asn1.BitString
	}
	if rest, err := asn1.Unmarshal(good, &outer); err != nil || len(rest) != 0 {
		t.Fatalf("taking the request apart: %v", err)
	}
	oid := asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}
	for name, params := range map[string]asn1.RawValue{
		"NULL parameters":         asn1.NullRawValue,
		"an octet string of text": {Tag: asn1.TagOctetString, Bytes: []byte("hello, hub")},
	} {
		alg := mustMarshal(t, struct {
			OID    asn1.ObjectIdentifier
			Params asn1.RawValue
		}{oid, params})
		forged := mustMarshal(t, struct {
			Info      asn1.RawValue
			Algorithm asn1.RawValue
			Signature asn1.BitString
		}{outer.Info, asn1.RawValue{FullBytes: alg}, outer.Signature})
		parsed, err := x509.ParseCertificateRequest(forged)
		if err != nil || parsed.CheckSignature() != nil {
			t.Fatalf("%s: the forged request does not even parse or verify, so it proves nothing: %v", name, err)
		}
		if err := ca.CheckAgentRequest(forged, id); err == nil {
			t.Errorf("%s: a request with parameters in its algorithm identifier is accepted", name)
		}
		if _, err := ca.SignAgent(forged, testID); err == nil {
			t.Errorf("%s: a request with parameters in its algorithm identifier is signed", name)
		}
	}
}
