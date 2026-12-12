package apiserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/pki"
)

// linkCAFor answers GetLinkCA for a hub that holds caPEM as its link CA
// certificate, as the response is written to a client.
func linkCAFor(t *testing.T, caPEM []byte) (int, []byte) {
	t.Helper()
	s := &Server{attach: AttachLinks{LinkCAPEM: caPEM}}
	resp, err := s.GetLinkCA(context.Background(), server.GetLinkCARequestObject{})
	if err != nil {
		// The hub answers an error with a 500 whose detail says nothing of
		// the server; what is checked here is that the error itself names
		// nothing of the bytes.
		return 500, []byte(err.Error())
	}
	w := httptest.NewRecorder()
	if err := resp.VisitGetLinkCAResponse(w); err != nil {
		t.Fatal(err)
	}
	return w.Code, w.Body.Bytes()
}

// linkKeyMarks returns what of a key must never appear in an answer: its
// PEM block, the base64 of its DER and the hex and base64 of its private
// scalar.
func linkKeyMarks(t *testing.T, key *ecdsa.PrivateKey) (keyPEM []byte, marks []string) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	body := strings.Join(strings.Split(strings.TrimSpace(string(keyPEM)), "\n")[1:2], "")
	d := key.D.FillBytes(make([]byte, 32))
	return keyPEM, []string{"PRIVATE KEY", body, hex.EncodeToString(d)}
}

func newTestCA(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "test link CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestTheLinkCAReadIsTheCertificateAndItsFingerprint(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	code, body := linkCAFor(t, ca.CertificatePEM())
	if code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	var got server.LinkCA
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Authority != string(ca.CertificatePEM()) {
		t.Errorf("certificate %q, want the CA's", got.Authority)
	}
	// The same form as the hub's log line at start.
	if got.Fingerprint != ca.Fingerprint() {
		t.Errorf("fingerprint %s, want %s", got.Fingerprint, ca.Fingerprint())
	}
}

func TestTheLinkCAReadNeverHoldsAKey(t *testing.T) {
	key, certPEM := newTestCA(t)
	keyPEM, marks := linkKeyMarks(t, key)
	block, _ := pem.Decode(certPEM)
	sum := sha256.Sum256(block.Bytes)
	for _, tc := range []struct {
		name string
		pem  []byte
	}{
		{"the key after the certificate", append(append([]byte{}, certPEM...), keyPEM...)},
		{"the key before the certificate", append(append([]byte{}, keyPEM...), certPEM...)},
		{"the key alone", keyPEM},
		{"the key as text before the certificate", append([]byte(hex.EncodeToString(key.D.FillBytes(make([]byte, 32)))+"\n"), certPEM...)},
		{"the key as text after the certificate", append(append([]byte{}, certPEM...), []byte(marks[1]+"\n")...)},
		{"the key in a header of the block", bytes.Replace(certPEM, []byte("-----\n"), []byte("-----\nProc-Type: "+marks[2]+"\n\n"), 1)},
		{"the key as the certificate's block", bytes.ReplaceAll(keyPEM, []byte("PRIVATE KEY"), []byte("CERTIFICATE"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, body := linkCAFor(t, tc.pem)
			// The marks are a throwaway key's, and still never printed.
			for i, m := range marks {
				if bytes.Contains(body, []byte(m)) {
					t.Errorf("the answer (status %d, %d bytes) holds key material (mark %d)", code, len(body), i)
				}
			}
			if code == 200 {
				var got server.LinkCA
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatal(err)
				}
				if got.Fingerprint != hex.EncodeToString(sum[:]) || got.Authority != string(certPEM) {
					t.Errorf("a 200 that is not exactly the certificate (%d bytes)", len(body))
				}
				t.Errorf("served a certificate given together with a key: it must be refused")
			}
		})
	}
}

func TestTheLinkCAReadRefusesWhatIsNotOneCACertificate(t *testing.T) {
	_, certPEM := newTestCA(t)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(8), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)},
		&x509.Certificate{SerialNumber: big.NewInt(8), Subject: pkix.Name{CommonName: "leaf"}}, leafKey.Public(), leafKey)
	if err != nil {
		t.Fatal(err)
	}
	leafPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
	for _, tc := range []struct {
		name string
		pem  []byte
		want int
	}{
		{"nothing", nil, 404},
		{"two certificates", append(append([]byte{}, certPEM...), certPEM...), 500},
		{"not a CA", leafPEM, 500},
		{"not PEM", []byte("not a certificate"), 500},
		{"bytes that do not parse", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte{1, 2, 3}}), 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := linkCAFor(t, tc.pem); code != tc.want {
				t.Errorf("status %d, want %d: %s", code, tc.want, body)
			}
		})
	}
}

// A process without the agent link reads the certificate through
// LoadLinkCA: from the store, where the gateway may record it after this
// process started. Until then the read is a 404 and creating a link a 422;
// a failed read is an error, never a certificate.
func TestTheLinkCAReadOfAProcessWithoutTheLinkTakesItFromTheLoader(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	var recorded []byte
	var fail error
	s := &Server{attach: AttachLinks{LoadLinkCA: func(context.Context) ([]byte, error) { return recorded, fail }}}
	answer := func() (int, []byte) {
		resp, err := s.GetLinkCA(context.Background(), server.GetLinkCARequestObject{})
		if err != nil {
			return 500, []byte(err.Error())
		}
		w := httptest.NewRecorder()
		if err := resp.VisitGetLinkCAResponse(w); err != nil {
			t.Fatal(err)
		}
		return w.Code, w.Body.Bytes()
	}
	if why := s.attach.MissingSettings(); why == noLinkCA {
		t.Errorf("a hub with a loader is said to have no link CA at all")
	}
	if code, body := answer(); code != 404 || !strings.Contains(string(body), "reads it from the store") {
		t.Errorf("nothing recorded yet: status %d: %s", code, body)
	}
	fail = errors.New("the store is away")
	if code, _ := answer(); code != 500 {
		t.Errorf("a failed read: status %d, want 500", code)
	}
	fail, recorded = nil, ca.CertificatePEM()
	code, body := answer()
	if code != 200 {
		t.Fatalf("recorded: status %d: %s", code, body)
	}
	var got server.LinkCA
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Authority != string(ca.CertificatePEM()) || got.Fingerprint != ca.Fingerprint() {
		t.Errorf("the read of a recorded certificate: %+v", got)
	}
}

// The read gives the address agents dial, the hub's link-public-address,
// so that an attach by join token needs nothing more from the hub; a hub
// not given it leaves the field out.
func TestTheLinkCAReadGivesTheAddressAgentsDial(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"https://hub.example.test:8443", ""} {
		s := &Server{attach: AttachLinks{LinkCAPEM: ca.CertificatePEM(), LinkURL: url}}
		resp, err := s.GetLinkCA(context.Background(), server.GetLinkCARequestObject{})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if err := resp.VisitGetLinkCAResponse(w); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		a, ok := got["address"]
		switch {
		case url != "" && a != url:
			t.Errorf("address %v, want %s", a, url)
		case url == "" && ok:
			t.Errorf("address %v given by a hub that has none", a)
		}
	}
}
