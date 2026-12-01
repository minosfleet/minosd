package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/pki"
)

func TestLinkCA(t *testing.T) {
	url, ca := testHub(t)
	good := tokenFile(t, goodToken, 0o600)

	t.Run("saves the certificate and prints its fingerprint", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "link-ca.pem")
		code, stdout, stderr := minosctl("link-ca", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good, "--out", out)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		block, rest := pem.Decode(b)
		if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
			t.Fatalf("the file is not one certificate: %q", b)
		}
		sum := sha256.Sum256(block.Bytes)
		if want := "SHA-256 fingerprint: " + hex.EncodeToString(sum[:]); !strings.Contains(stdout, want) {
			t.Errorf("stdout %q lacks %q", stdout, want)
		}
		noToken(t, "link-ca", stdout+stderr)

		// Nothing is overwritten.
		code, _, stderr = minosctl("link-ca", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good, "--out", out)
		if code != 1 || !strings.Contains(stderr, "exists") {
			t.Errorf("a second save to the same file: exit %d, %s", code, stderr)
		}
	})

	t.Run("refuses without --out", func(t *testing.T) {
		if code, _, stderr := minosctl("link-ca", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good); code != 2 {
			t.Errorf("exit %d: %s", code, stderr)
		}
	})

	t.Run("a refused token saves nothing", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "link-ca.pem")
		code, _, stderr := minosctl("link-ca", "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, refusedToken, 0o600), "--out", out)
		if code != 1 || !strings.Contains(stderr, "401") {
			t.Errorf("exit %d: %s", code, stderr)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("a file was written: %v", err)
		}
	})
}

// TestLinkCADistrustsTheAnswer: minosctl saves only one CA certificate whose
// fingerprint is what the hub said, and never a key that came with it.
func TestLinkCADistrustsTheAnswer(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	certPEM := ca.CertificatePEM()
	block, _ := pem.Decode(certPEM)
	sum := sha256.Sum256(block.Bytes)
	fp := hex.EncodeToString(sum[:])
	keyBlock := "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"
	for _, c := range []struct {
		name, cert, fingerprint string
	}{
		{"another fingerprint", string(certPEM), strings.Repeat("0", 64)},
		{"a key after the certificate", string(certPEM) + keyBlock, fp},
		{"two certificates", string(certPEM) + string(certPEM), fp},
		{"no certificate", "", fp},
	} {
		t.Run(c.name, func(t *testing.T) {
			url, ca := fakeHub(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"authority": c.cert, "fingerprint": c.fingerprint})
			})
			out := filepath.Join(t.TempDir(), "link-ca.pem")
			code, stdout, stderr := minosctl("link-ca", "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600), "--out", out)
			if code != 1 {
				t.Errorf("exit %d: %s%s", code, stdout, stderr)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("a file was written: %v", err)
			}
			if strings.Contains(stdout+stderr, "PRIVATE KEY") {
				t.Errorf("the output names the key block")
			}
		})
	}
}
