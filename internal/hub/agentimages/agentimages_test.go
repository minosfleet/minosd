package agentimages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/ocisig"
)

// The real signatures of the v0.2.0-alpha.4 release (the agent's test
// fixtures), and a real signature by another identity: the Image Factory's
// of a Talos installer.
const (
	alpha4        = "v0.2.0-alpha.4"
	manageDigest  = "sha256:2118311df9c6d50a445eb8d939632b1aca6256670d415485c2d193341da32e0f"
	observeDigest = "sha256:ad56a971a241a0d472df164aa0acf408209eebe3de2338fc0917483cef4c14fa"
	manageBundle  = "../../agent/signature/testdata/manage-v0.2.0-alpha.4.sigstore.json"
	observeBundle = "../../agent/signature/testdata/observe-v0.2.0-alpha.4.sigstore.json"
	factoryDigest = "sha256:c2ea1eb57a282dc4b147a4fca59efa43dc493f463c3f25f893aae2b56cf7aa81"
	factoryBundle = "../../agent/signature/testdata/factory-metal-v1.14.7-newer.sigstore.json"
	unsigned      = "sha256:" + "4444444444444444444444444444444444444444444444444444444444444444"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeReg is a registry in memory: tags name the digests given (the
// registry's word, which the hub holds to a signature), and the digests'
// signatures hang off them as OCI referrers. down makes it answer nothing.
type fakeReg struct {
	srv  *httptest.Server
	host string
	mu   sync.Mutex
	tags map[string]string // "repo:tag" -> digest
	down atomic.Bool
	asks atomic.Int64
}

func newFakeReg(t *testing.T) *fakeReg {
	t.Helper()
	h := registry.New(registry.WithReferrersSupport(true), registry.Logger(log.New(io.Discard, "", 0)))
	f := &fakeReg{tags: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		f.asks.Add(1)
		if f.down.Load() {
			// A registry that does not answer: the connection is cut.
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if repo, tag, ok := strings.Cut(strings.TrimPrefix(req.URL.Path, "/v2/"), "/manifests/"); ok && req.Method == http.MethodHead && !strings.HasPrefix(tag, "sha256:") {
			f.mu.Lock()
			d, found := f.tags[repo+":"+tag]
			f.mu.Unlock()
			if !found {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", string(types.OCIImageIndex))
			w.Header().Set("Content-Length", "1206")
			w.Header().Set("Docker-Content-Digest", d)
			w.WriteHeader(http.StatusOK)
			return
		}
		h.ServeHTTP(w, req)
	}))
	t.Cleanup(f.srv.Close)
	f.host = strings.TrimPrefix(f.srv.URL, "http://")
	return f
}

// tag makes repo:tag name digest.
func (f *fakeReg) tag(repo, tag, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tags["minosfleet/"+repo+":"+tag] = digest
}

// sign hangs bundle off digest in repo, as cosign 3 does.
func (f *fakeReg) sign(t *testing.T, repo, digest string, bundle []byte) {
	t.Helper()
	r, err := name.NewRepository(f.host + "/minosfleet/" + repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteLayer(r, static.NewLayer(bundle, types.MediaType(ocisig.BundleType))); err != nil {
		t.Fatal(err)
	}
	empty := []byte("{}")
	if err := remote.WriteLayer(r, static.NewLayer(empty, "application/vnd.oci.empty.v1+json")); err != nil {
		t.Fatal(err)
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(s[:]) }
	m := map[string]any{
		"schemaVersion": 2, "mediaType": string(types.OCIManifestSchema1), "artifactType": ocisig.BundleType,
		"config": map[string]any{"mediaType": "application/vnd.oci.empty.v1+json", "size": len(empty), "digest": sum(empty)},
		"layers": []any{map[string]any{"mediaType": ocisig.BundleType, "size": len(bundle), "digest": sum(bundle)}},
		"annotations": map[string]string{
			ocisig.PredicateAnnotation: ocisig.SignPredicate,
			ocisig.CreatedAnnotation:   "2026-12-02T21:15:23Z",
		},
		"subject": map[string]any{"mediaType": string(types.OCIImageIndex), "size": 1206, "digest": digest},
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Put(r.Digest(sum(b)), raw{b}); err != nil {
		t.Fatal(err)
	}
}

type raw struct{ b []byte }

func (r raw) RawManifest() ([]byte, error)        { return r.b, nil }
func (r raw) MediaType() (types.MediaType, error) { return types.OCIManifestSchema1, nil }

// release publishes the alpha.4 images and their signatures under the
// tag given.
func (f *fakeReg) release(t *testing.T, tag string) {
	t.Helper()
	f.tag(signature.ObserveImage, tag, observeDigest)
	f.tag(signature.ManageImage, tag, manageDigest)
	f.sign(t, signature.ObserveImage, observeDigest, read(t, observeBundle))
	f.sign(t, signature.ManageImage, manageDigest, read(t, manageBundle))
}

// logs keeps what the resolver says.
type logs struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func resolver(t *testing.T, f *fakeReg, cfg Config) (*Resolver, *logs) {
	t.Helper()
	l := &logs{}
	cfg.Log = slog.New(slog.NewTextHandler(l, nil))
	if cfg.Registry == "" && f != nil {
		cfg.Registry = f.host + "/minosfleet"
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r, l
}

// A hub of a release resolves the tag of its version and hands out
// repository:version@digest, and only once the signature holds: before
// that it has no image, and says that it is reading it.
func TestAHubOfAReleaseHandsOutItsOwnImagesOnlyAfterTheirSignatures(t *testing.T) {
	f := newFakeReg(t)
	f.release(t, alpha4)
	r, _ := resolver(t, f, Config{Version: alpha4})
	before := r.Current()
	if before.Observe != "" || before.Manage != "" || before.ManageBundle != nil || !before.ManagePending || before.ObserveWhy == "" || before.ManageWhy == "" {
		t.Fatalf("before the images were read: %+v", before)
	}
	if more := r.round(context.Background()); more {
		t.Fatalf("a job is left after a round that should have done all: %+v", r.Current())
	}
	got := r.Current()
	wantObserve := f.host + "/minosfleet/minosd-agent:" + alpha4 + "@" + observeDigest
	wantManage := f.host + "/minosfleet/minosd-agent-manage:" + alpha4 + "@" + manageDigest
	if got.Observe != wantObserve || got.Manage != wantManage || got.ObserveWhy != "" || got.ManageWhy != "" || got.ManagePending || len(got.OlderSettings) != 0 {
		t.Fatalf("the hub's own images: %+v", got)
	}
	b, err := got.ManageBundle.Bundle(context.Background())
	if err != nil || !bytes.Equal(b, read(t, manageBundle)) {
		t.Fatalf("the manage image's bundle relayed is not its signature: %v", err)
	}
}

// Each image whose signature does not hold is not handed out, the hub says
// why and tries again; the other image is not held back by it.
func TestAnImageWhoseSignatureDoesNotHoldIsNotHandedOut(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		publish       func(t *testing.T, f *fakeReg)
		word          string
	}{
		{"another identity's signature (the Image Factory's)", alpha4, func(t *testing.T, f *fakeReg) {
			f.tag(signature.ManageImage, alpha4, factoryDigest)
			f.sign(t, signature.ManageImage, factoryDigest, read(t, factoryBundle))
		}, "its signature is not this project's release signature of this version (" + signature.SignerNotRelease + ")"},
		{"a signature of another version than the hub's", "v0.2.0-alpha.5", func(t *testing.T, f *fakeReg) {
			f.tag(signature.ManageImage, "v0.2.0-alpha.5", manageDigest)
			f.sign(t, signature.ManageImage, manageDigest, read(t, manageBundle))
		}, "(" + signature.VersionNotSigned + ")"},
		{"an unsigned digest", alpha4, func(t *testing.T, f *fakeReg) {
			f.tag(signature.ManageImage, alpha4, unsigned)
		}, "the registry lists no signature of it"},
		{"the observe image under the manage name", alpha4, func(t *testing.T, f *fakeReg) {
			f.tag(signature.ManageImage, alpha4, observeDigest)
			f.sign(t, signature.ManageImage, observeDigest, read(t, observeBundle))
		}, "(" + signature.OtherAgentImage + ")"},
		{"a signature of another digest than the tag names", alpha4, func(t *testing.T, f *fakeReg) {
			f.tag(signature.ManageImage, alpha4, unsigned)
			f.sign(t, signature.ManageImage, unsigned, read(t, manageBundle))
		}, "(" + signature.OtherDigest + ")"},
		{"no image of the version", alpha4, func(t *testing.T, f *fakeReg) {}, "the registry has no image of that tag"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeReg(t)
			// The observe image of the same version is in order.
			f.tag(signature.ObserveImage, tc.version, observeDigest)
			f.sign(t, signature.ObserveImage, observeDigest, read(t, observeBundle))
			tc.publish(t, f)
			r, l := resolver(t, f, Config{Version: tc.version})
			if more := r.round(context.Background()); !more {
				t.Fatal("no job is left: the refused image is not tried again")
			}
			got := r.Current()
			if got.Manage != "" || got.ManageBundle != nil || !got.ManagePending {
				t.Fatalf("handed out: %+v", got)
			}
			if !strings.Contains(got.ManageWhy, tc.word) || !strings.Contains(got.ManageWhy, "tries again") {
				t.Errorf("the reason given: %q, want it to say %q and that it tries again", got.ManageWhy, tc.word)
			}
			if !strings.Contains(l.String(), "is tried again") {
				t.Errorf("the log does not say it: %s", l.String())
			}
			if tc.version == alpha4 && got.Observe != f.host+"/minosfleet/minosd-agent:"+alpha4+"@"+observeDigest {
				t.Errorf("the observe image was held back: %+v", got)
			}
		})
	}
}

// A registry that cannot be reached gives no image and a retry; once it
// answers, the next try hands the images out.
func TestARegistryThatCannotBeReachedGivesNoImageAndARetry(t *testing.T) {
	f := newFakeReg(t)
	f.release(t, alpha4)
	f.down.Store(true)
	r, l := resolver(t, f, Config{Version: alpha4})
	if more := r.round(context.Background()); !more {
		t.Fatal("nothing is left to try after the registry did not answer")
	}
	got := r.Current()
	if got.Observe != "" || got.Manage != "" || !got.ManagePending || !strings.Contains(got.ObserveWhy, "the registry could not be read") {
		t.Fatalf("with the registry away: %+v", got)
	}
	if !strings.Contains(l.String(), "is tried again") {
		t.Errorf("the log does not say it is tried again: %s", l.String())
	}
	f.down.Store(false)
	if more := r.round(context.Background()); more {
		t.Fatalf("a job is left with the registry back: %+v", r.Current())
	}
	if got := r.Current(); got.Observe == "" || got.Manage == "" {
		t.Fatalf("not handed out with the registry back: %+v", got)
	}
}

// Run tries again until it succeeds, waiting between tries.
func TestRunTriesAgainUntilTheImagesAreRead(t *testing.T) {
	f := newFakeReg(t)
	f.release(t, alpha4)
	f.down.Store(true)
	f.asks.Store(0)
	r, _ := resolver(t, f, Config{Version: alpha4, RetryMin: 1, RetryMax: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	for f.asks.Load() < 4 {
		select {
		case <-done:
			t.Fatal("Run ended with the registry away")
		default:
			runtime.Gosched()
		}
	}
	if got := r.Current(); got.Observe != "" || got.Manage != "" {
		t.Fatalf("handed out with the registry away: %+v", got)
	}
	f.down.Store(false)
	<-done
	if got := r.Current(); got.Observe == "" || got.Manage == "" {
		t.Fatalf("after Run: %+v", got)
	}
}

// An override is handed out as it is set. One of an older release than the
// hub is said, in the log and in OlderSettings; one of the hub's release is
// not; one whose release cannot be read is said in the log only.
func TestAnOverrideOlderThanTheHubIsUsedAndSaid(t *testing.T) {
	f := newFakeReg(t)
	f.sign(t, signature.ManageImage, manageDigest, read(t, manageBundle))
	f.sign(t, signature.ObserveImage, observeDigest, read(t, observeBundle))
	manage := f.host + "/minosfleet/minosd-agent-manage:" + alpha4 + "@" + manageDigest
	observe := f.host + "/minosfleet/minosd-agent:" + alpha4 + "@" + observeDigest

	r, l := resolver(t, f, Config{Version: "v0.2.0-alpha.5", Manage: manage, Observe: observe})
	if got := r.Current(); got.Manage != manage || got.Observe != observe || got.ManagePending || got.ManageBundle == nil {
		t.Fatalf("the overrides are not used at once: %+v", got)
	}
	r.round(context.Background())
	got := r.Current()
	if got.Manage != manage || got.Observe != observe || !slices.Equal(got.OlderSettings, []string{ObserveSetting, ManageSetting}) {
		t.Fatalf("older overrides: %+v", got)
	}
	if !strings.Contains(l.String(), "agent-manage-image names an image of v0.2.0-alpha.4, older than this hub (v0.2.0-alpha.5)") {
		t.Errorf("the log does not say it: %s", l.String())
	}

	same, _ := resolver(t, f, Config{Version: alpha4, Manage: manage, Observe: observe})
	same.round(context.Background())
	if got := same.Current(); len(got.OlderSettings) != 0 || got.Manage != manage || got.Observe != observe {
		t.Errorf("overrides of the hub's own release: %+v", got)
	}

	unknown := f.host + "/minosfleet/minosd-agent-manage:x@" + unsigned
	u, ul := resolver(t, f, Config{Version: "v0.2.0-alpha.5", Manage: unknown, Observe: observe})
	u.round(context.Background())
	if got := u.Current(); got.Manage != unknown || slices.Contains(got.OlderSettings, ManageSetting) {
		t.Errorf("an override whose release is unknown: %+v", got)
	}
	if !strings.Contains(ul.String(), "the release of agent-manage-image is not known") {
		t.Errorf("the log does not say the release is unknown: %s", ul.String())
	}
}

// An override that this project's release signed as the other agent image
// is not handed out: the observe image would otherwise be the manage
// agent's code.
func TestAnOverrideSignedAsTheOtherImageIsNotHandedOut(t *testing.T) {
	f := newFakeReg(t)
	f.sign(t, signature.ManageImage, manageDigest, read(t, manageBundle))
	manage := f.host + "/minosfleet/minosd-agent-manage:" + alpha4 + "@" + manageDigest
	r, _ := resolver(t, f, Config{Version: alpha4, Observe: manage, Manage: f.host + "/minosfleet/minosd-agent-manage:y@" + unsigned})
	r.round(context.Background())
	got := r.Current()
	if got.Observe != "" || !strings.Contains(got.ObserveWhy, "agent-image is signed by this project's release as minosd-agent-manage") {
		t.Fatalf("an observe override signed as the manage image: %+v", got)
	}
}

// A build of no release has no images of its own and asks no registry.
func TestADevelopmentBuildHasNoImagesOfItsOwn(t *testing.T) {
	for _, v := range []string{"", "(devel)", "dev", "v0.2.0-alpha.4+dirty", "v0.2.0-alpha.4-3-gabcdef0-dirty.01", "v0.2.0-alpha.7-12-g9798072", "v0.2.0-alpha.7-12-g9798072-dirty", "v0.2.0-alpha.7-dirty", "v0.2.0-3-gabcdef0", "v0.0.0-20261206120000-9798072abcde", "v0.0.0-test", "v1.0.0-rc.01"} {
		f := newFakeReg(t)
		f.release(t, alpha4)
		f.asks.Store(0)
		r, _ := resolver(t, f, Config{Version: v})
		if more := r.round(context.Background()); more {
			t.Errorf("%q: a job is left", v)
		}
		got := r.Current()
		if got.Observe != "" || got.Manage != "" || got.ManagePending || !strings.Contains(got.ObserveWhy, "build of no release") || !strings.Contains(got.ManageWhy, "give it agent-manage-image") {
			t.Errorf("%q: %+v", v, got)
		}
		if n := f.asks.Load(); n != 0 {
			t.Errorf("%q: the registry was asked %d times", v, n)
		}
	}
}

// The operator's bundle file is read at New and stands in for the
// registry's signature of the hub's own manage image.
func TestTheBundleFileStandsInForTheRegistrysSignature(t *testing.T) {
	f := newFakeReg(t)
	f.tag(signature.ManageImage, alpha4, manageDigest)
	f.release(t, alpha4)
	r, _ := resolver(t, f, Config{Version: alpha4, ManageBundleFile: factoryBundle})
	r.round(context.Background())
	if got := r.Current(); got.Manage != "" || !strings.Contains(got.ManageWhy, signature.SignerNotRelease) {
		t.Fatalf("the file's bundle was not the one checked: %+v", got)
	}
	if _, err := New(Config{Version: alpha4, ManageBundleFile: "testdata/none.json"}); err == nil {
		t.Error("a bundle file that cannot be read is taken")
	}
}

// The registry setting: a registry and a path, nothing else.
func TestTheRegistrySetting(t *testing.T) {
	for _, ok := range []string{"", "ghcr.io/minosfleet", "mirror.example:5000/a/b", "localhost:5000/x"} {
		if err := CheckRegistry(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://ghcr.io/minosfleet", "ghcr.io/minosfleet/", "GHCR.io/x", "ghcr.io/x:v1", "ghcr.io/x@sha256:" + strings.Repeat("0", 64), "a b"} {
		if err := CheckRegistry(bad); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}

// What the resolver says of a failure never quotes the registry.
func TestTheReasonQuotesNothingOfTheRegistry(t *testing.T) {
	err := errors.New("HEAD https://registry.example/v2/x: SECRETWORD")
	if got := plain(err); strings.Contains(got, "SECRETWORD") || strings.Contains(got, "registry.example") {
		t.Errorf("plain quotes the error: %q", got)
	}
}
