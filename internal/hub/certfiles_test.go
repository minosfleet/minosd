package hub

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pairPEM is a new certificate with its key; serial tells it from others.
func pairPEM(t *testing.T, serial int64) (cert, key []byte) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "hub.example.test"}, DNSNames: []string{"hub.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

func putFile(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestARenewedCertificateIsServed: files changed in place are served at the
// next look, with their pin; a pair that does not belong together, or is
// gone, leaves the one before and is said once.
func TestARenewedCertificateIsServed(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	c1, k1 := pairPEM(t, 1)
	putFile(t, certFile, c1)
	putFile(t, keyFile, k1)
	at := time.Now()
	logs := &lockedBuffer{}
	c, err := openCertFiles(certFile, keyFile, slog.New(slog.NewTextHandler(logs, nil)), func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	// written moves the files' time on: two writes within the file
	// system's time step would look the same.
	step := 0
	written := func(name string) {
		step++
		when := time.Now().Add(time.Duration(step) * time.Minute)
		if err := os.Chtimes(name, when, when); err != nil {
			t.Fatal(err)
		}
	}
	served := func(what string, want int64) {
		t.Helper()
		got, err := c.get(nil)
		if err != nil || got.Leaf.SerialNumber.Int64() != want {
			t.Errorf("%s: certificate %v is served (%v), want %d", what, got.Leaf.SerialNumber, err, want)
		}
	}
	served("at the start", 1)
	pin := c.pin()

	c2, k2 := pairPEM(t, 2)
	putFile(t, certFile, c2)
	written(certFile)
	served("before the next look", 1)
	at = at.Add(certCheckEvery)
	served("the certificate written, its key not yet", 1)
	at = at.Add(certCheckEvery)
	served("still not", 1)
	if n := strings.Count(logs.String(), "cannot be used"); n != 1 {
		t.Errorf("a pair that cannot be used was said %d times, want once", n)
	}
	putFile(t, keyFile, k2)
	written(keyFile)
	at = at.Add(certCheckEvery)
	served("both written", 2)
	if c.pin() == pin {
		t.Error("the pin is the one of the certificate before")
	}
	if err := os.Remove(certFile); err != nil {
		t.Fatal(err)
	}
	at = at.Add(certCheckEvery)
	served("the file gone", 2)
}

// TestTheLinkServesThroughTheDrain: from the end the hub was told to stop
// until --drain-delay is over, the agent link answers as the public
// listener does, with the hub's own certificate there.
func TestTheLinkServesThroughTheDrain(t *testing.T) {
	dir := t.TempDir()
	c1, k1 := pairPEM(t, 7)
	putFile(t, filepath.Join(dir, "tls.crt"), c1)
	putFile(t, filepath.Join(dir, "tls.key"), k1)
	listeners, addrs := bound(t)
	cfg, err := LoadConfig(append(addrs,
		"--store-path", filepath.Join(dir, "minosd.db"), "--tls-cert-file", filepath.Join(dir, "tls.crt"), "--tls-key-file", filepath.Join(dir, "tls.key"),
		"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443", "--link-ca-cert-file", filepath.Join(dir, "link-ca.crt"), "--link-ca-key-file", filepath.Join(dir, "link-ca.key"),
		"--drain-delay", "2s", "--shutdown-grace", "2s",
	), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listeners = listeners
	logs := &lockedBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- Run(ctx, cfg, "v0.0.0-test", logs) }()
	ready := func() int {
		resp, err := http.Get("http://" + listeners.Ops.Addr().String() + "/readyz")
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	until := func(what string, is func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("not seen: %s; log:\n%s", what, logs)
			}
		}
	}
	dial := func(addr string) (*x509.Certificate, error) {
		conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, ServerName: "hub.example.test"}) //nolint:gosec // the test reads whose certificate is shown
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return conn.ConnectionState().PeerCertificates[0], nil
	}
	until("ready", func() bool { return ready() == http.StatusOK })
	if leaf, err := dial(listeners.Public.Addr().String()); err != nil || leaf.SerialNumber.Int64() != 7 {
		t.Errorf("the public listener shows %v, %v", leaf, err)
	}
	stop()
	until("not ready", func() bool { return ready() == http.StatusServiceUnavailable })
	for range 10 {
		if _, err := dial(listeners.Link.Addr().String()); err != nil {
			t.Fatalf("the agent link during the drain: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the hub did not stop; log:\n%s", logs)
	}
}
