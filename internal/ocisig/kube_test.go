package ocisig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// The signatures of registry.k8s.io/kube-apiserver v1.37.3 and
// ghcr.io/siderolabs/kubelet v1.37.3 as their registries served them on
// 2026-12-07: the image list, its ".sig" tag and the tag's two layers; the
// kubelet's index, its referrers tag (ghcr.io answers 404 on the referrers
// API) and the one signature manifest and bundle it lists.
const (
	apiList       = "sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773"
	kubeletIndex  = "sha256:d837231da0e02845b07752a2d12d9bba5086afb8dc4850926862015dcdef8eea"
	kubeletSigMan = "sha256:e9b7251b1ad63943233967b06f49b114d3f0a99b0b1ff355a217dab783f60a9b"
	kubeletBundle = "sha256:056e58807bfbf1261f7f43d019e57bf72678465be4f560f53b1f21e2d411c3f8"
)

// reg is a registry of whole files by path, which writes down every
// request; hang makes every answer wait for the request's end.
type reg struct {
	mu    sync.Mutex
	files map[string][]byte
	types map[string]string
	asked []string
	hang  bool
}

func (g *reg) put(path, typ string, b []byte) { g.files[path], g.types[path] = b, typ }

// putManifest serves a manifest under a tag and under its digest.
func (g *reg) putManifest(repo, tag, typ string, b []byte) string {
	d := digestOf(b)
	g.put("/v2/"+repo+"/manifests/"+d, typ, b)
	if tag != "" {
		g.put("/v2/"+repo+"/manifests/"+tag, typ, b)
	}
	return d
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (g *reg) count(part string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, a := range g.asked {
		if strings.Contains(a, part) {
			n++
		}
	}
	return n
}

func newReg(t *testing.T) (*reg, string) {
	t.Helper()
	g := &reg{files: map[string][]byte{}, types: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.asked = append(g.asked, r.Method+" "+r.URL.Path)
		b, ok := g.files[r.URL.Path]
		typ, hang := g.types[r.URL.Path], g.hang
		g.mu.Unlock()
		if hang {
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/v2/" {
			return
		}
		if !ok {
			http.Error(w, `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", typ)
		w.Header().Set("Docker-Content-Digest", digestOf(b))
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return g, strings.TrimPrefix(srv.URL, "http://")
}

const (
	ociManifest = "application/vnd.oci.image.manifest.v1+json"
	ociIndex    = "application/vnd.oci.image.index.v1+json"
	dockerList  = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// apiserver serves kube-apiserver v1.37.3 with its ".sig" tag and layers.
func apiserver(t *testing.T, g *reg) {
	t.Helper()
	g.putManifest("kube-apiserver", "v1.37.3", dockerList, read(t, "testdata/kube/kube-apiserver-v1.37.3.list.json"))
	sig := read(t, "testdata/kube/kube-apiserver.sig.json")
	g.putManifest("kube-apiserver", "sha256-"+apiList[7:]+".sig", ociManifest, sig)
	for _, h := range sigLayerDigests(t, sig) {
		g.put("/v2/kube-apiserver/blobs/sha256:"+h, "application/octet-stream", read(t, "testdata/kube/kube-apiserver."+h+".payload"))
	}
}

func sigLayerDigests(t *testing.T, sig []byte) []string {
	t.Helper()
	var m v1.Manifest
	if err := json.Unmarshal(sig, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range m.Layers {
		out = append(out, l.Digest.Hex)
	}
	return out
}

// kubelet serves the kubelet v1.37.3 with its referrers tag, as ghcr.io.
func kubelet(t *testing.T, g *reg) {
	t.Helper()
	g.putManifest("siderolabs/kubelet", "v1.37.3", ociIndex, read(t, "testdata/kube/kubelet-v1.37.3.index.json"))
	g.putManifest("siderolabs/kubelet", "sha256-"+kubeletIndex[7:], ociIndex, read(t, "testdata/kube/kubelet-v1.37.3.tag-index.json"))
	g.putManifest("siderolabs/kubelet", "", ociManifest, read(t, "testdata/kube/kubelet-v1.37.3.signature.manifest.json"))
	g.put("/v2/siderolabs/kubelet/blobs/"+kubeletBundle, "application/octet-stream", read(t, "testdata/kube/kubelet-v1.37.3.sigstore.json"))
}

func digestRef(t *testing.T, repo string) name.Digest {
	t.Helper()
	d, err := name.NewDigest(repo, name.StrictValidation)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The recorded files are what the registries served: each is its digest.
func TestTheRecordedKubernetesFilesAreTheirDigests(t *testing.T) {
	for file, want := range map[string]string{
		"testdata/kube/kube-apiserver-v1.37.3.list.json":        apiList,
		"testdata/kube/kubelet-v1.37.3.index.json":              kubeletIndex,
		"testdata/kube/kubelet-v1.37.3.signature.manifest.json": kubeletSigMan,
		"testdata/kube/kubelet-v1.37.3.sigstore.json":           kubeletBundle,
	} {
		if got := digestOf(read(t, file)); got != want {
			t.Errorf("%s is %s, not %s", file, got, want)
		}
	}
}

// The ".sig" tag of the list digest is read: both layers, in order, with
// their payloads and annotations; the image's referrers are never asked.
func TestTheLegacySignaturesAreRead(t *testing.T) {
	g, host := newReg(t)
	apiserver(t, g)
	ctx := context.Background()
	tag, _ := name.NewTag(host+"/kube-apiserver:v1.37.3", name.StrictValidation)
	d, err := Resolve(ctx, tag, opts(ctx)...)
	if err != nil || d != apiList {
		t.Fatalf("resolved %q, %v", d, err)
	}
	ref := digestRef(t, host+"/kube-apiserver@"+d)
	ls, err := LegacySignatures(ref, 8, 4<<10, opts(ctx)...)
	if err != nil || len(ls) != 2 {
		t.Fatalf("%d layers, %v", len(ls), err)
	}
	hs := sigLayerDigests(t, read(t, "testdata/kube/kube-apiserver.sig.json"))
	for i, l := range ls {
		if string(l.Payload) != string(read(t, "testdata/kube/kube-apiserver."+hs[i]+".payload")) {
			t.Errorf("layer %d: another payload", i)
		}
		if l.Annotations["dev.cosignproject.cosign/signature"] == "" || l.Annotations["dev.sigstore.cosign/bundle"] == "" {
			t.Errorf("layer %d: no signature or log entry", i)
		}
	}
	if ls, err := LegacySignatures(ref, 1, 4<<10, opts(ctx)...); err != nil || len(ls) != 1 {
		t.Errorf("one asked: %d, %v", len(ls), err)
	}
	if n := g.count("/referrers/"); n != 0 {
		t.Errorf("the referrers were asked %d times", n)
	}
}

// No ".sig" tag, a tag without a simple-signing layer, a manifest or a
// payload over its bound, a blob that is not its digest: each refuses, and
// nothing over a bound is read.
func TestTheLegacyRefusals(t *testing.T) {
	ctx := context.Background()
	sigTag := "/v2/kube-apiserver/manifests/sha256-" + apiList[7:] + ".sig"
	t.Run("no signature tag", func(t *testing.T) {
		g, host := newReg(t)
		apiserver(t, g)
		delete(g.files, sigTag)
		if _, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 4<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("no tag: %v", err)
		}
	})
	t.Run("no simple-signing layer", func(t *testing.T) {
		g, host := newReg(t)
		apiserver(t, g)
		sig := strings.ReplaceAll(string(g.files[sigTag]), LegacyLayerType, "application/vnd.example")
		g.putManifest("kube-apiserver", "sha256-"+apiList[7:]+".sig", ociManifest, []byte(sig))
		if _, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 4<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("no layer: %v", err)
		}
	})
	t.Run("a manifest over its bound", func(t *testing.T) {
		g, host := newReg(t)
		apiserver(t, g)
		var m map[string]any
		if err := json.Unmarshal(g.files[sigTag], &m); err != nil {
			t.Fatal(err)
		}
		m["annotations"] = map[string]any{"pad": strings.Repeat("x", maxLegacyManifest)}
		big, _ := json.Marshal(m)
		g.putManifest("kube-apiserver", "sha256-"+apiList[7:]+".sig", ociManifest, big)
		if _, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 4<<10, opts(ctx)...); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a large manifest: %v", err)
		}
		if n := g.count("GET /v2/kube-apiserver/manifests/"); n != 0 {
			t.Errorf("the large manifest was read %d times", n)
		}
	})
	t.Run("a payload over its bound", func(t *testing.T) {
		g, host := newReg(t)
		apiserver(t, g)
		if _, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 100, opts(ctx)...); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a large payload: %v", err)
		}
		if n := g.count("/blobs/"); n != 0 {
			t.Errorf("a payload over the bound was read %d times", n)
		}
	})
	t.Run("a payload that is not its digest", func(t *testing.T) {
		g, host := newReg(t)
		apiserver(t, g)
		h := sigLayerDigests(t, g.files[sigTag])[0]
		g.files["/v2/kube-apiserver/blobs/sha256:"+h] = []byte(strings.Repeat("y", 260))
		if _, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 4<<10, opts(ctx)...); err == nil || errors.Is(err, ErrNoSignature) {
			t.Errorf("a forged payload: %v", err)
		}
	})
}

// The kubelet's bundle is read through the referrers tag ghcr.io keeps,
// whose list carries no predicate type: the referrers' picker of the
// update path (Pick) passes it over, and ManifestBundles reads it from its
// own manifest.
func TestTheKubeletBundleIsRead(t *testing.T) {
	g, host := newReg(t)
	kubelet(t, g)
	ctx := context.Background()
	tag, _ := name.NewTag(host+"/siderolabs/kubelet:v1.37.3", name.StrictValidation)
	d, err := Resolve(ctx, tag, opts(ctx)...)
	if err != nil || d != kubeletIndex {
		t.Fatalf("resolved %q, %v", d, err)
	}
	var idx v1.IndexManifest
	if err := json.Unmarshal(read(t, "testdata/kube/kubelet-v1.37.3.tag-index.json"), &idx); err != nil {
		t.Fatal(err)
	}
	if len(Pick(idx.Manifests)) != 0 || len(idx.Manifests) != 1 {
		t.Fatalf("the tag's list: %d listed, %d picked", len(idx.Manifests), len(Pick(idx.Manifests)))
	}
	ref := digestRef(t, host+"/siderolabs/kubelet@"+d)
	bs, err := ManifestBundles(ref, 4, 64<<10, opts(ctx)...)
	if err != nil || len(bs) != 1 || string(bs[0]) != string(read(t, "testdata/kube/kubelet-v1.37.3.sigstore.json")) {
		t.Fatalf("%d bundles, %v", len(bs), err)
	}
	if n := g.count("/referrers/"); n != 1 {
		t.Errorf("the referrers API was asked %d times", n)
	}
}

// A referrer of another predicate, of another subject, without a bundle
// layer, or over its bound is passed over; none left is no signature.
func TestTheKubeletRefusals(t *testing.T) {
	ctx := context.Background()
	edit := func(t *testing.T, fn func(m map[string]any)) (*reg, name.Digest) {
		t.Helper()
		g, host := newReg(t)
		kubelet(t, g)
		var m map[string]any
		if err := json.Unmarshal(read(t, "testdata/kube/kubelet-v1.37.3.signature.manifest.json"), &m); err != nil {
			t.Fatal(err)
		}
		fn(m)
		b, _ := json.Marshal(m)
		d := g.putManifest("siderolabs/kubelet", "", ociManifest, b)
		var idx map[string]any
		_ = json.Unmarshal(read(t, "testdata/kube/kubelet-v1.37.3.tag-index.json"), &idx)
		desc := idx["manifests"].([]any)[0].(map[string]any)
		desc["digest"], desc["size"] = d, len(b)
		ib, _ := json.Marshal(idx)
		g.putManifest("siderolabs/kubelet", "sha256-"+kubeletIndex[7:], ociIndex, ib)
		return g, digestRef(t, host+"/siderolabs/kubelet@"+kubeletIndex)
	}
	for name, fn := range map[string]func(m map[string]any){
		"another predicate": func(m map[string]any) {
			m["annotations"].(map[string]any)[PredicateAnnotation] = "https://spdx.dev/Document"
		},
		"no predicate":    func(m map[string]any) { delete(m["annotations"].(map[string]any), PredicateAnnotation) },
		"another subject": func(m map[string]any) { m["subject"].(map[string]any)["digest"] = apiList },
		"no subject":      func(m map[string]any) { delete(m, "subject") },
		"another layer type": func(m map[string]any) {
			m["layers"].([]any)[0].(map[string]any)["mediaType"] = "application/vnd.example"
		},
	} {
		t.Run(name, func(t *testing.T) {
			g, ref := edit(t, fn)
			if _, err := ManifestBundles(ref, 4, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
				t.Errorf("%v", err)
			}
			if n := g.count("/blobs/"); n != 0 {
				t.Errorf("a blob was read %d times", n)
			}
		})
	}
	t.Run("no referrers tag", func(t *testing.T) {
		g, host := newReg(t)
		kubelet(t, g)
		delete(g.files, "/v2/siderolabs/kubelet/manifests/sha256-"+kubeletIndex[7:])
		if _, err := ManifestBundles(digestRef(t, host+"/siderolabs/kubelet@"+kubeletIndex), 4, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("%v", err)
		}
	})
	t.Run("a bundle over its bound", func(t *testing.T) {
		g, host := newReg(t)
		kubelet(t, g)
		if _, err := ManifestBundles(digestRef(t, host+"/siderolabs/kubelet@"+kubeletIndex), 4, 1000, opts(ctx)...); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%v", err)
		}
		if n := g.count("/blobs/"); n != 0 {
			t.Errorf("a bundle over the bound was read %d times", n)
		}
	})
}

// The referrers list is read within its bounds: a descriptor that says
// another predicate, or a size over the manifest bound, is passed over
// unread (though the manifest it names is the signature), and at most 2n
// manifests are read, so a signature listed after 2n others is not found.
func TestTheReferrersListIsBounded(t *testing.T) {
	ctx := context.Background()
	sigManifest := read(t, "testdata/kube/kubelet-v1.37.3.signature.manifest.json")
	serve := func(t *testing.T, descs []map[string]any) (*reg, name.Digest) {
		t.Helper()
		g, host := newReg(t)
		kubelet(t, g)
		ib, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": ociIndex, "manifests": descs})
		g.putManifest("siderolabs/kubelet", "sha256-"+kubeletIndex[7:], ociIndex, ib)
		return g, digestRef(t, host+"/siderolabs/kubelet@"+kubeletIndex)
	}
	desc := func(b []byte) map[string]any {
		return map[string]any{"mediaType": ociManifest, "size": len(b), "digest": digestOf(b)}
	}
	t.Run("a descriptor of another predicate", func(t *testing.T) {
		d := desc(sigManifest)
		d["annotations"] = map[string]any{PredicateAnnotation: "https://spdx.dev/Document"}
		g, ref := serve(t, []map[string]any{d})
		if _, err := ManifestBundles(ref, 4, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("%v", err)
		}
		if n := g.count("/manifests/" + digestOf(sigManifest)); n != 0 {
			t.Errorf("its manifest was read %d times", n)
		}
	})
	t.Run("a descriptor over the manifest bound", func(t *testing.T) {
		d := desc(sigManifest)
		d["size"] = maxManifest + 1
		g, ref := serve(t, []map[string]any{d})
		if _, err := ManifestBundles(ref, 4, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("%v", err)
		}
		if n := g.count("/manifests/" + digestOf(sigManifest)); n != 0 {
			t.Errorf("its manifest was read %d times", n)
		}
	})
	t.Run("a signature after 2n other referrers", func(t *testing.T) {
		var descs []map[string]any
		var others [][]byte
		for i := range 4 {
			var m map[string]any
			_ = json.Unmarshal(sigManifest, &m)
			m["annotations"].(map[string]any)[PredicateAnnotation] = "https://example.com/other/" + strconv.Itoa(i)
			b, _ := json.Marshal(m)
			others = append(others, b)
			descs = append(descs, desc(b))
		}
		descs = append(descs, desc(sigManifest))
		g, ref := serve(t, descs)
		for _, b := range others {
			g.putManifest("siderolabs/kubelet", "", ociManifest, b)
		}
		if _, err := ManifestBundles(ref, 2, 64<<10, opts(ctx)...); !errors.Is(err, ErrNoSignature) {
			t.Errorf("%v", err)
		}
		if n := g.count("/manifests/" + digestOf(sigManifest)); n != 0 {
			t.Errorf("the signature after 2n others was read %d times", n)
		}
		if _, err := ManifestBundles(ref, 3, 64<<10, opts(ctx)...); err != nil {
			t.Errorf("with room for it: %v", err)
		}
	})
}

// A registry that does not answer ends each read at its context's end.
func TestAHangingRegistryEndsWithTheContext(t *testing.T) {
	g, host := newReg(t)
	apiserver(t, g)
	kubelet(t, g)
	g.hang = true
	for name, read := range map[string]func(ctx context.Context) error{
		"legacy": func(ctx context.Context) error {
			_, err := LegacySignatures(digestRef(t, host+"/kube-apiserver@"+apiList), 8, 4<<10, opts(ctx)...)
			return err
		},
		"bundles": func(ctx context.Context) error {
			_, err := ManifestBundles(digestRef(t, host+"/siderolabs/kubelet@"+kubeletIndex), 4, 64<<10, opts(ctx)...)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			if err := read(ctx); err == nil || errors.Is(err, ErrNoSignature) {
				t.Errorf("%v", err)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("ended after %v", d)
			}
		})
	}
}
