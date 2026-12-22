package hub

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
)

// TestFetchesAreLimitedPerAddress: an address gets its burst of fetches,
// then 429, while another address is still served; the limit is checked
// before anything else of the request.
func TestFetchesAreLimitedPerAddress(t *testing.T) {
	limits := newSourceLimits(3)
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	limits.now = func() time.Time { return at }
	// No store behind it: every request here is refused before the store
	// would be asked (a POST), or by the limit.
	h := withPrincipalSlot(&attachFetch{limits: limits}, nil)
	status := func(addr string) int {
		r := httptest.NewRequest(http.MethodPost, "/attach/minosd_attach_x", nil)
		r.RemoteAddr = addr + ":40000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := range 3 {
		if got := status("192.0.2.1"); got != http.StatusNotFound {
			t.Fatalf("fetch %d within the burst: %d", i+1, got)
		}
	}
	if got := status("192.0.2.1"); got != http.StatusTooManyRequests {
		t.Errorf("a fetch past the burst: %d, want 429", got)
	}
	if got := status("192.0.2.2"); got != http.StatusNotFound {
		t.Errorf("another address: %d", got)
	}
	at = at.Add(fetchEvery)
	if got := status("192.0.2.1"); got != http.StatusNotFound {
		t.Errorf("a fetch after the limit let one more in: %d", got)
	}
}

// TestFetchesBehindATrustedProxyAreLimitedPerClient: behind a listed proxy
// each client named by X-Forwarded-For has its own burst; the header of a
// peer that is not listed is not read, and what a client writes to the
// left of the proxy's entry changes nothing.
func TestFetchesBehindATrustedProxyAreLimitedPerClient(t *testing.T) {
	proxies, err := auth.ParseTrustedProxies("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	limits := newSourceLimits(1)
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	limits.now = func() time.Time { return at }
	h := withPrincipalSlot(&attachFetch{limits: limits}, proxies)
	status := func(peer, xff string) int {
		r := httptest.NewRequest(http.MethodPost, "/attach/minosd_attach_x", nil)
		r.RemoteAddr = peer + ":40000"
		r.Header.Set("X-Forwarded-For", xff)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if got := status("127.0.0.1", "198.51.100.1"); got != http.StatusNotFound {
		t.Fatalf("the first client's first fetch: %d", got)
	}
	if got := status("127.0.0.1", "198.51.100.2"); got != http.StatusNotFound {
		t.Errorf("another client behind the same proxy: %d", got)
	}
	if got := status("127.0.0.1", "203.0.113.50, 198.51.100.1"); got != http.StatusTooManyRequests {
		t.Errorf("the first client again, with an address of its own to the left: %d, want 429", got)
	}
	if got := status("192.0.2.9", "198.51.100.3"); got != http.StatusNotFound {
		t.Fatalf("an unlisted peer's first fetch: %d", got)
	}
	if got := status("192.0.2.9", "198.51.100.4"); got != http.StatusTooManyRequests {
		t.Errorf("an unlisted peer named another client: %d, want 429", got)
	}
}

// TestFetchLimitsHoldABoundedNumberOfSources: when every place is held, a
// new address is let in and the source seen least recently gives its place
// up; the table never holds more.
func TestFetchLimitsHoldABoundedNumberOfSources(t *testing.T) {
	limits := newSourceLimits(1)
	limits.max = 3
	at := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	limits.now = func() time.Time { return at }
	for _, a := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		if !limits.allow(a) {
			t.Fatalf("%s: refused at its first fetch", a)
		}
	}
	// .1 is seen again (and refused: its burst is spent), so .2 is now the
	// least recently seen.
	if limits.allow("192.0.2.1") {
		t.Error("a second fetch past a burst of one was let in")
	}
	if !limits.allow("192.0.2.4") {
		t.Error("a new address was refused while the table was full")
	}
	if len(limits.held) != 3 || limits.order.Len() != 3 {
		t.Errorf("%d sources held, %d in order, want 3", len(limits.held), limits.order.Len())
	}
	if _, ok := limits.held["192.0.2.2"]; ok {
		t.Error("the source seen least recently kept its place")
	}
	if limits.allow("192.0.2.1") {
		t.Error("a source seen lately lost its limit to the new one")
	}
}

// TestFetchLimitsTakeAnIPv6SlashSixtyFour: the addresses of one /64 share a
// limit; an IPv4 address in IPv6 form is its IPv4 address.
func TestFetchLimitsTakeAnIPv6SlashSixtyFour(t *testing.T) {
	for _, c := range []struct{ a, b string }{
		{"2001:db8:1:2::1", "2001:db8:1:2:ffff:ffff:ffff:fffe"},
		{"::ffff:192.0.2.7", "192.0.2.7"},
		{"fe80::1%eth0", "fe80::2"},
	} {
		if sourceKey(c.a) != sourceKey(c.b) {
			t.Errorf("%s and %s are limited apart: %s, %s", c.a, c.b, sourceKey(c.a), sourceKey(c.b))
		}
	}
	for _, c := range []struct{ a, b string }{
		{"2001:db8:1:2::1", "2001:db8:1:3::1"},
		{"192.0.2.7", "192.0.2.8"},
	} {
		if sourceKey(c.a) == sourceKey(c.b) {
			t.Errorf("%s and %s share a limit", c.a, c.b)
		}
	}
	limits := newSourceLimits(1)
	if !limits.allow("2001:db8:1:2::1") || limits.allow("2001:db8:1:2::99") {
		t.Error("a second address of the same /64 got a burst of its own")
	}
}

// TestAttachPaths: what the fetch answers, and what it leaves to the
// console and the API.
func TestAttachPaths(t *testing.T) {
	for path, want := range map[string]bool{
		"/attach/minosd_attach_x": true,
		"/attach/":                true,
		"//attach/x":              true,
		"/x/../attach/x":          true,
		"/attach/./x":             true,
		"/attach/x/":              true,
		"/attach":                 false,
		"/attachments":            false,
		"/clusters/x/attachment":  false,
		"/api/v1alpha1/clusters":  false,
		"/":                       false,
		"/assets/attach/index.js": false,
		"/api/../attach/x":        true,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.URL.Path = path
		if got := isAttachPath(r); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

// TestTLSPinIsCurlsForm: the pin is sha256// and the base64 of the SHA-256
// of the leaf's public key, as curl --pinnedpubkey takes it.
func TestTLSPinIsCurlsForm(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "hub.example.test"}, DNSNames: []string{"hub.example.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	own, err := openCertFiles(certFile, keyFile, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	got := own.pin()
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(spki)
	if want := "sha256//" + base64.StdEncoding.EncodeToString(sum[:]); got != want {
		t.Errorf("pin %s, want %s", got, want)
	}
	if !publicTLSPinRE.MatchString(got) {
		t.Errorf("the pin %s does not have the form the setting takes", got)
	}
	cfg := &Config{PublicURL: "https://hub.example.test/", TLSCertFile: certFile, TLSKeyFile: keyFile, LinkPublicAddress: "hub.example.test:8443"}
	links := attachLinksOf(cfg, []byte("ca"), own)
	if links.Pin != "" || links.OwnPin == nil || links.OwnPin() != got || links.PublicURL != "https://hub.example.test" || links.LinkURL != "https://hub.example.test:8443" {
		t.Errorf("attach links of the configuration: %+v", links)
	}
	// A pin given counts over the certificate's: an ingress that encrypts
	// again shows a certificate of its own.
	given := "sha256//" + strings.Repeat("B", 43) + "="
	cfg.PublicTLSPin = given
	if links := attachLinksOf(cfg, []byte("ca"), own); links.OwnPin != nil || links.Pin != given {
		t.Errorf("the pin given: %q", links.Pin)
	}
	// A process without the gateway gets its link CA from apiLinkCA
	// (linkcastore_test.go), not from here.
	cfg.PublicTLSPin = ""
	cfg.LinkCACertFile = keyFile
	if links := attachLinksOf(cfg, nil, own); links.LinkCAPEM != nil {
		t.Errorf("attach links without the gateway's certificate: %d bytes", len(links.LinkCAPEM))
	}
}
