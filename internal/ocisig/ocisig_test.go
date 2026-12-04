package ocisig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// The image factory's installer of Talos v1.14.7 for metal with the empty
// schematic, as factory.talos.dev served it on 2026-12-04: its index, its
// referrers (two signatures, a day apart), their manifests and bundles.
const (
	repoPath  = "/v2/metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	index     = "sha256:c2ea1eb57a282dc4b147a4fca59efa43dc493f463c3f25f893aae2b56cf7aa81"
	newerSig  = "sha256:405306946f7260d874b179ba4741415aa533c5960bd4ff5285ca67a17424c7f9"
	olderSig  = "sha256:f69d7f57f63e02077c5c4004ae2eef2f39c8284ebf39780491e4b5d68c699705"
	newerBlob = "sha256:6b144386de359b8031314854dc37d3360744b4b81669fb7e0468aa112b2d50cf"
	olderBlob = "sha256:5cb00e5bc9febe2365c45b3f212dcbc529bf90726c548bce2e19c4d61c32c095"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// factory serves the installer's files as the factory does, and writes
// down every path asked.
type factory struct {
	files map[string][]byte
	types map[string]string
	mu    sync.Mutex
	asked []string
}

func newFactory(t *testing.T) (*factory, string) {
	t.Helper()
	f := &factory{files: map[string][]byte{}, types: map[string]string{}}
	put := func(path, typ string, b []byte) { f.files[path], f.types[path] = b, typ }
	idx := read(t, "testdata/factory-metal-v1.14.7.index.json")
	put(repoPath+"/manifests/v1.14.7", "application/vnd.oci.image.index.v1+json", idx)
	put(repoPath+"/manifests/"+index, "application/vnd.oci.image.index.v1+json", idx)
	put(repoPath+"/referrers/"+index, "application/vnd.oci.image.index.v1+json", read(t, "testdata/factory-metal-v1.14.7.referrers.json"))
	put(repoPath+"/manifests/"+newerSig, "application/vnd.oci.image.manifest.v1+json", read(t, "testdata/factory-signature-newer.manifest.json"))
	put(repoPath+"/manifests/"+olderSig, "application/vnd.oci.image.manifest.v1+json", read(t, "testdata/factory-signature-older.manifest.json"))
	put(repoPath+"/blobs/"+newerBlob, "application/octet-stream", read(t, "../agent/signature/testdata/factory-metal-v1.14.7-newer.sigstore.json"))
	put(repoPath+"/blobs/"+olderBlob, "application/octet-stream", read(t, "../agent/signature/testdata/factory-metal-v1.14.7-older.sigstore.json"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.asked = append(f.asked, r.Method+" "+r.URL.Path)
		b, ok := f.files[r.URL.Path]
		typ := f.types[r.URL.Path]
		f.mu.Unlock()
		if r.URL.Path == "/v2/" {
			return
		}
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		sum := sha256.Sum256(b)
		w.Header().Set("Content-Type", typ)
		w.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return f, strings.TrimPrefix(srv.URL, "http://") + strings.TrimPrefix(repoPath, "/v2")
}

func opts(ctx context.Context) []remote.Option {
	return []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous)}
}

// The tag resolves to the index's digest; the signatures are read through
// the referrers API, newest first, as published, each at most n.
func TestTheFactorysSignaturesAreRead(t *testing.T) {
	f, repo := newFactory(t)
	tag, err := name.NewTag(repo+":v1.14.7", name.StrictValidation)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d, err := Resolve(ctx, tag, opts(ctx)...)
	if err != nil || d != index {
		t.Fatalf("resolved %q, %v", d, err)
	}
	ref, err := name.NewDigest(repo+"@"+d, name.StrictValidation)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := Bundles(ref, 4, 64<<10, opts(ctx)...)
	if err != nil || len(bs) != 2 {
		t.Fatalf("%d bundles, %v", len(bs), err)
	}
	if string(bs[0]) != string(f.files[repoPath+"/blobs/"+newerBlob]) || string(bs[1]) != string(f.files[repoPath+"/blobs/"+olderBlob]) {
		t.Error("the bundles are not the newest first, as published")
	}
	if bs, err := Bundles(ref, 1, 64<<10, opts(ctx)...); err != nil || len(bs) != 1 {
		t.Errorf("one asked: %d, %v", len(bs), err)
	}
	// A bound below the bundle's size refuses it, before its blob is read.
	f.mu.Lock()
	f.asked = nil
	f.mu.Unlock()
	if _, err := Bundles(ref, 1, 1000, opts(ctx)...); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a bundle over the bound: %v", err)
	}
	for _, p := range f.asked {
		if strings.Contains(p, "/blobs/") {
			t.Errorf("a blob over the bound was read: %s", p)
		}
	}
}

// A tag the registry does not have is an error, and so is an image
// without signatures.
func TestNoImageAndNoSignature(t *testing.T) {
	f, repo := newFactory(t)
	ctx := context.Background()
	tag, _ := name.NewTag(repo+":v1.14.8", name.StrictValidation)
	if _, err := Resolve(ctx, tag, opts(ctx)...); err == nil {
		t.Error("a tag the registry does not have resolved")
	}
	f.files[repoPath+"/referrers/"+index] = []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	ref, _ := name.NewDigest(repo+"@"+index, name.StrictValidation)
	if _, err := Bundles(ref, 4, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
		t.Errorf("no signature: %v", err)
	}
}
