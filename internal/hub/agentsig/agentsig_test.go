package agentsig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/minosfleet/minosd/internal/agentimage"
)

// The real referrers of the v0.2.0-alpha.4 manage image as ghcr.io serves
// them under its sha256-<hex> tag: the signature and two SBOM
// attestations; the signature's manifest; its bundle (the agent's test
// fixture).
const (
	manageDigest = "sha256:2118311df9c6d50a445eb8d939632b1aca6256670d415485c2d193341da32e0f"
	fallbackFile = "testdata/manage-v0.2.0-alpha.4.referrers.json"
	sigManifest  = "testdata/manage-v0.2.0-alpha.4.signature-manifest.json"
	sigDigest    = "sha256:1050f7675dab819a01eaa4d577d3c76369883dabe1ad43b99098ff96bb4fdbef"
	bundleFile   = "../../agent/signature/testdata/manage-v0.2.0-alpha.4.sigstore.json"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type raw struct {
	b  []byte
	mt types.MediaType
}

func (r raw) RawManifest() ([]byte, error)        { return r.b, nil }
func (r raw) MediaType() (types.MediaType, error) { return r.mt, nil }

// reg is a registry in memory that writes down the paths asked of it.
type reg struct {
	srv  *httptest.Server
	mu   sync.Mutex
	asks []string
}

func (r *reg) asked() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.asks...)
}

// newReg serves the manage image's signature, by the referrers API when
// referrers is set, by the fallback tag otherwise.
func newReg(t *testing.T, referrers bool, bundle []byte) (*reg, string) {
	t.Helper()
	h := registry.New(registry.WithReferrersSupport(referrers), registry.Logger(log.New(io.Discard, "", 0)))
	r := &reg{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			r.mu.Lock()
			r.asks = append(r.asks, req.URL.Path)
			r.mu.Unlock()
		}
		h.ServeHTTP(w, req)
	}))
	t.Cleanup(r.srv.Close)
	host := strings.TrimPrefix(r.srv.URL, "http://")
	repo, err := name.NewRepository(host + "/minosfleet/minosd-agent-manage")
	if err != nil {
		t.Fatal(err)
	}
	if bundle != nil {
		if err := remote.WriteLayer(repo, static.NewLayer(bundle, types.MediaType(BundleType))); err != nil {
			t.Fatal(err)
		}
	}
	if err := remote.Put(repo.Digest(sigDigest), raw{read(t, sigManifest), types.OCIManifestSchema1}); err != nil {
		t.Fatal(err)
	}
	// The SBOM attestations' manifests, whose blobs are not there: a fetch
	// of one would fail the test.
	for d, f := range map[string]string{
		"sha256:34b9b1dcec377cf8ffaa8c955a75222b3b9f47a15a2dc6a1bef418745fbe9141": "testdata/manage-v0.2.0-alpha.4.sbom-manifest-1.json",
		"sha256:9c3570847ab45cc15a1b74bac6bd294872fd84f44b810866fc0ba1f7c204274a": "testdata/manage-v0.2.0-alpha.4.sbom-manifest-2.json",
	} {
		if err := remote.Put(repo.Digest(d), raw{read(t, f), types.OCIManifestSchema1}); err != nil {
			t.Fatal(err)
		}
	}
	if !referrers {
		tag := repo.Tag(strings.Replace(manageDigest, ":", "-", 1))
		if err := remote.Put(tag, raw{read(t, fallbackFile), types.OCIImageIndex}); err != nil {
			t.Fatal(err)
		}
	}
	return r, host + "/minosfleet/minosd-agent-manage:v0.2.0-alpha.4@" + manageDigest
}

// The bundle is read through the fallback tag (ghcr.io has no referrers
// API) and through the referrers API, exactly as published, and the SBOM
// attestations are never fetched.
func TestTheSignatureIsReadFromTheRegistry(t *testing.T) {
	want := read(t, bundleFile)
	for _, referrers := range []bool{false, true} {
		r, image := newReg(t, referrers, want)
		src := NewRegistry(image, nil)
		got, err := src.Bundle(context.Background())
		if err != nil {
			t.Fatalf("referrers API %v: %v", referrers, err)
		}
		if string(got) != string(want) {
			t.Fatalf("referrers API %v: the bundle read is not the one published", referrers)
		}
		for _, p := range r.asked() {
			if strings.Contains(p, "34b9b1dc") || strings.Contains(p, "9c357084") {
				t.Errorf("an SBOM attestation was fetched: %s", p)
			}
		}
		// Kept: the registry is not asked again.
		n := len(r.asked())
		if _, err := src.Bundle(context.Background()); err != nil || len(r.asked()) != n {
			t.Errorf("a second read asked the registry again (%v)", err)
		}
	}
}

// A registry without the signature, or with a bundle the hub does not
// relay, gives none; the failure is kept for a while.
func TestARegistryWithoutTheSignature(t *testing.T) {
	// The referrers API with no referrer of the digest.
	h := registry.New(registry.WithReferrersSupport(true), registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	repo, err := name.NewRepository(host + "/minosfleet/minosd-agent-manage")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteLayer(repo, static.NewLayer([]byte("x"), types.MediaType(BundleType))); err != nil {
		t.Fatal(err)
	}
	src := NewRegistry(host+"/minosfleet/minosd-agent-manage@"+manageDigest, nil)
	now := time.Unix(1700000000, 0)
	src.now = func() time.Time { return now }
	if _, err := src.Bundle(context.Background()); !errors.Is(err, ErrNoSignature) {
		t.Fatalf("no referrer: %v", err)
	}
	// A bundle that is not one, under the real manifest's digest: the
	// blob's digest does not match, or its form is not a bundle.
	_, image := newReg(t, false, nil)
	if _, err := NewRegistry(image, nil).Bundle(context.Background()); err == nil {
		t.Error("a missing blob gave a bundle")
	}
	// A referrer that says it is a signature and holds no bundle, or one
	// larger than the hub relays.
	for what, layer := range map[string]string{
		"another layer type": `{"mediaType":"application/octet-stream","size":10943,"digest":"sha256:510ebbdd9e466beea3f7179c9d8add9797a9728174e8134af72d36a5282c3415"}`,
		"a large bundle":     `{"mediaType":"` + BundleType + `","size":1187931,"digest":"sha256:510ebbdd9e466beea3f7179c9d8add9797a9728174e8134af72d36a5282c3415"}`,
	} {
		h := registry.New(registry.WithReferrersSupport(true), registry.Logger(log.New(io.Discard, "", 0)))
		srv := httptest.NewServer(h)
		host := strings.TrimPrefix(srv.URL, "http://")
		repo, err := name.NewRepository(host + "/minosfleet/minosd-agent-manage")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.WriteLayer(repo, static.NewLayer(read(t, bundleFile), types.MediaType(BundleType))); err != nil {
			t.Fatal(err)
		}
		if err := remote.WriteLayer(repo, static.NewLayer([]byte("{}"), "application/vnd.oci.empty.v1+json")); err != nil {
			t.Fatal(err)
		}
		m := `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.empty.v1+json","size":2,"digest":"sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},"layers":[` + layer + `],"annotations":{"dev.sigstore.bundle.predicateType":"https://sigstore.dev/cosign/sign/v1"},"subject":{"mediaType":"application/vnd.oci.image.index.v1+json","size":1206,"digest":"` + manageDigest + `"}}`
		sum := sha256.Sum256([]byte(m))
		if err := remote.Put(repo.Digest("sha256:"+hex.EncodeToString(sum[:])), raw{[]byte(m), types.OCIManifestSchema1}); err != nil {
			t.Fatal(err)
		}
		_, err = NewRegistry(host+"/minosfleet/minosd-agent-manage@"+manageDigest, nil).Bundle(context.Background())
		if want := map[string]error{"another layer type": ErrNotBundle, "a large bundle": ErrTooLarge}[what]; !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", what, err, want)
		}
		srv.Close()
	}
	// Nobody answers: the failure is kept for a minute, then asked again.
	srv.Close()
	src = NewRegistry(host+"/minosfleet/minosd-agent-manage@"+manageDigest, nil)
	src.now = func() time.Time { return now }
	_, first := src.Bundle(context.Background())
	if first == nil {
		t.Fatal("a closed registry gave a bundle")
	}
	if _, err := src.Bundle(context.Background()); err != first {
		t.Errorf("the failure was not kept: %v", err)
	}
	now = now.Add(retryAfter)
	if _, err := src.Bundle(context.Background()); err == first {
		t.Error("the failure was kept past its minute")
	}
}

// Of the referrers, only cosign's image signature is taken; of several,
// the newest, then the lowest digest; one larger than a bundle is not.
func TestThePick(t *testing.T) {
	var idx v1.IndexManifest
	if err := json.Unmarshal(read(t, fallbackFile), &idx); err != nil {
		t.Fatal(err)
	}
	got, ok := pick(idx.Manifests)
	if !ok || got.Digest.String() != sigDigest {
		t.Fatalf("the real referrers: %v %v", got.Digest, ok)
	}
	desc := func(hexDigit, predicate, created string, size int64) v1.Descriptor {
		h, err := v1.NewHash("sha256:" + strings.Repeat(hexDigit, 64))
		if err != nil {
			t.Fatal(err)
		}
		return v1.Descriptor{Digest: h, Size: size, ArtifactType: BundleType,
			Annotations: map[string]string{predicateAnnotation: predicate, createdAnnotation: created}}
	}
	sbom := "https://spdx.dev/Document"
	for _, tc := range []struct {
		name string
		ds   []v1.Descriptor
		want string
	}{
		{"SBOMs only", []v1.Descriptor{desc("a", sbom, "2026", 1000)}, ""},
		{"too large a manifest", []v1.Descriptor{desc("a", SignPredicate, "2026", 1<<20)}, ""},
		{"the newest", []v1.Descriptor{desc("a", SignPredicate, "2026-01", 1000), desc("b", SignPredicate, "2026-02", 1000), desc("c", sbom, "2026-03", 1000)}, "b"},
		{"the lowest digest of two", []v1.Descriptor{desc("d", SignPredicate, "2026", 1000), desc("c", SignPredicate, "2026", 1000)}, "c"},
	} {
		got, ok := pick(tc.ds)
		switch {
		case tc.want == "" && ok:
			t.Errorf("%s: picked %v", tc.name, got.Digest)
		case tc.want != "" && (!ok || got.Digest.Hex != strings.Repeat(tc.want, 64)):
			t.Errorf("%s: picked %v %v", tc.name, got.Digest, ok)
		}
	}
}

// An operator's file is read once, held to the form, and given as it is.
func TestTheOperatorsFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := read(t, bundleFile)
	image := "ghcr.io/minosfleet/minosd-agent-manage:v0.2.0-alpha.4@" + manageDigest
	src, err := New(image, write("good.json", good), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := src.Bundle(context.Background()); err != nil || string(got) != string(good) {
		t.Fatalf("the file's bundle: %v", err)
	}
	for name, b := range map[string][]byte{
		"not JSON":             []byte("{"),
		"another media type":   []byte(`{"mediaType":"application/json"}`),
		"too large":            []byte(`{"mediaType":"` + BundleType + `","x":"` + strings.Repeat("a", agentimage.MaxBundle) + `"}`),
		"an SBOM is too large": append([]byte(`{"mediaType":"`+BundleType+`"}`), make([]byte, agentimage.MaxBundle)...),
	} {
		if _, err := New(image, write(hex.EncodeToString(sha256.New().Sum([]byte(name)))[:8]+".json", b), nil); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := New(image, filepath.Join(dir, "missing.json"), nil); err == nil {
		t.Error("a missing file was taken")
	}
	if _, err := New("", write("x.json", good), nil); err == nil {
		t.Error("a file without a manage image was taken")
	}
	// The signature is of one image: a tag alone may name another later.
	for _, file := range []string{"", write("tag.json", good)} {
		if src, err := New("ghcr.io/minosfleet/minosd-agent-manage:v0.2.0-alpha.4", file, nil); src != nil || !errors.Is(err, agentimage.ErrNotPinned) {
			t.Errorf("an image without its digest, the file %q: %v, %v; want ErrNotPinned", file, src, err)
		}
	}
	if src, err := New("", "", nil); src != nil || err != nil {
		t.Errorf("no manage image: %v %v", src, err)
	}
	if src, err := New(image, "", nil); err != nil {
		t.Errorf("the registry source: %v", err)
	} else if _, ok := src.(*Registry); !ok {
		t.Errorf("the source without a file: %T", src)
	}
}

// Peek never waits: it says nothing is known and fetches in the
// background, then gives what was fetched.
func TestPeekDoesNotWait(t *testing.T) {
	_, image := newReg(t, false, read(t, bundleFile))
	src := NewRegistry(image, nil)
	if b, err, known := src.Peek(); known || b != nil || err != nil {
		t.Fatalf("the first peek: %v %v %v", b != nil, err, known)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err, known := src.Peek()
		if known {
			if err != nil || string(b) != string(read(t, bundleFile)) {
				t.Fatalf("the peek after the fetch: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background fetch did not end")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f, err := New(image, writeTemp(t, read(t, bundleFile)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, err, known := f.Peek(); !known || err != nil || len(b) == 0 {
		t.Errorf("a file's peek: %v %v", err, known)
	}
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// hang is a registry that takes the connection and never answers until
// released: a dropped route, a slow registry.
type hang struct{ release chan struct{} }

func (h hang) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-h.release:
	case <-r.Context().Done():
	}
	return nil, r.Context().Err()
}

// Peek is what a store transaction asks: it never waits on a fetch that is
// going, nor does a Bundle whose caller has gone away; and that caller's
// end is not kept as the registry's failure.
func TestNothingWaitsOnAFetchThatHangs(t *testing.T) {
	image := "registry.example/minosd/minosd-agent-manage:v1@sha256:" + strings.Repeat("ab", 32)
	h := hang{release: make(chan struct{})}
	defer close(h.release)
	src := NewRegistry(image, h)
	if _, _, known := src.Peek(); known {
		t.Fatal("the first Peek says something is known before any fetch")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := src.Bundle(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a Bundle whose caller went away: %v, want its context's end", err)
	}
	done := make(chan bool, 1)
	go func() { _, _, known := src.Peek(); done <- known }()
	select {
	case known := <-done:
		if known {
			t.Error("a caller's end was kept as the registry's failure")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Peek waited behind a fetch that hangs")
	}
}
