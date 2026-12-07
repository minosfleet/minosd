package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/ocisig"
)

// the five images a patch step of one control plane and one worker sets.
var setImages = []string{
	"registry.k8s.io/kube-apiserver:" + k8sTo,
	"registry.k8s.io/kube-controller-manager:" + k8sTo,
	"registry.k8s.io/kube-scheduler:" + k8sTo,
	"registry.k8s.io/kube-proxy:" + k8sTo,
	"ghcr.io/siderolabs/kubelet:" + k8sTo,
}

// writesAtCheck wraps the fake checker and records how many writes the
// cluster had seen at each check.
type writesAtCheck struct {
	fki
	at *[]int
}

func (w writesAtCheck) Check(ctx context.Context, image string) (string, Reason) {
	w.c.mu.Lock()
	*w.at = append(*w.at, len(w.c.writes))
	w.c.mu.Unlock()
	return w.fki.Check(ctx, image)
}

// Every image a request sets is checked once, before any machine changes:
// the control plane's four, and the kubelet both machines share; each
// check is bounded by FetchTimeout.
func TestEveryImageIsCheckedBeforeAnyMachine(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	var at []int
	rep := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.KubeImages = writesAtCheck{fki{c}, &at}
		cfg.FetchTimeout = 7 * time.Second
	}).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	eq(t, "images checked", c.images, setImages)
	for i, n := range at {
		if n != 0 {
			t.Errorf("check %d came after %d writes", i, n)
		}
	}
	for i, b := range c.imageBounds {
		if b <= 0 || b > 7*time.Second {
			t.Errorf("check %d was bounded by %v", i, b)
		}
	}
}

// An image the machine already names is not checked: the request sets
// only what changes.
func TestAnImageThatDoesNotChangeIsNotChecked(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setField(c, "10.0.0.10", "kubeProxy", "registry.k8s.io/kube-proxy:"+k8sTo)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if slices.Contains(c.images, "registry.k8s.io/kube-proxy:"+k8sTo) || len(c.images) != 4 {
		t.Errorf("checked %v", c.images)
	}
}

// Each word of the check refuses the whole request before any machine
// changes, with its end, named on the first machine whose change sets the
// image; the manifests are neither checked nor synced, no image pulled.
func TestAnImageRefusedRefusesTheRequest(t *testing.T) {
	for _, tc := range []struct {
		image   string
		word    Reason
		end     End
		machine string
	}{
		{setImages[0], ReasonImageSigMissing, EndSignatureRefused, "10.0.0.10"},
		{setImages[1], ReasonImageSigInvalid, EndSignatureRefused, "10.0.0.10"},
		{setImages[2], ReasonImageSigner, EndSignatureRefused, "10.0.0.10"},
		{setImages[3], ReasonImageOtherDigest, EndSignatureRefused, "10.0.0.10"},
		{setImages[4], ReasonImageNotFound, EndRefused, "10.0.0.10"},
		{setImages[4], ReasonImageRepository, EndRefused, "10.0.0.10"},
	} {
		t.Run(string(tc.word), func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			c.imageWords = map[string]Reason{tc.image: tc.word}
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != tc.end || rep.Refused != tc.word {
				t.Fatalf("end %q (%q), want %q (%q)", rep.End, rep.Refused, tc.end, tc.word)
			}
			if len(c.writes) != 0 || len(c.syncs) != 0 {
				t.Errorf("wrote %v, synced %v", c.writes, c.syncs)
			}
			if got := states(rep)[tc.machine]; got != "skipped/"+string(tc.word) {
				t.Errorf("%s: %s", tc.machine, got)
			}
			if i := slices.Index(c.images, tc.image); i != len(c.images)-1 {
				t.Errorf("checked %v: the refused image is not the last", c.images)
			}
		})
	}
}

// A kubelet image only a worker sets is refused on the worker.
func TestARefusalNamesTheMachineThatSetsTheImage(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setField(c, "10.0.1.10", "kubelet", "ghcr.io/siderolabs/kubelet:"+k8sFrom+"-fat")
	fat := "ghcr.io/siderolabs/kubelet:" + k8sTo + "-fat"
	c.imageWords = map[string]Reason{fat: ReasonImageSigMissing}
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndSignatureRefused || rep.Refused != ReasonImageSigMissing || len(c.writes) != 0 {
		t.Fatalf("end %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
	}
	if got := states(rep)["10.0.1.10"]; got != "skipped/imageSignatureMissing" {
		t.Errorf("the worker: %s", got)
	}
}

// An image of another repository than its field's is refused before any
// check is asked: the kube-proxy image in the API server's field, the
// promoter's legacy registry, a registry of the same name as a path.
func TestAFieldTakesOnlyItsRepository(t *testing.T) {
	for _, image := range []string{
		"registry.k8s.io/kube-proxy:" + k8sFrom,
		"k8s.gcr.io/kube-apiserver:" + k8sFrom,
		"mirror.example/registry.k8s.io/kube-apiserver:" + k8sFrom,
		"registry.k8s.io/kube-apiserver-amd64:" + k8sFrom,
	} {
		t.Run(image, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setField(c, "10.0.0.10", "apiServer", image)
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != EndRefused || rep.Refused != ReasonImageRepository || len(c.writes) != 0 {
				t.Fatalf("end %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
			}
			if len(c.images) != 0 {
				t.Errorf("checked %v", c.images)
			}
		})
	}
}

// A registry that does not answer is asked again every Poll, within
// ReadRetry: a registry back within it passes; one that stays away
// refuses the request before any machine changes.
func TestARegistryThatDoesNotAnswerIsAskedAgain(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.imageDown = 3
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q)", rep.End, rep.Refused)
	}
	if n := len(c.images); n != len(setImages)+3 {
		t.Errorf("%d checks: %v", n, c.images)
	}

	c = newKubeCluster(1, 1, k8sFrom)
	c.imageDown = 1000
	start := c.now()
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonImageRegistry || len(c.writes) != 0 {
		t.Fatalf("end %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
	}
	// Asked at 0, 5, ... 55 s: twelve times within the minute of ReadRetry.
	if n := len(c.images); n != int(DefaultReadRetry/DefaultPoll) {
		t.Errorf("%d checks", n)
	}
	if d := c.now().Sub(start); d > DefaultReadRetry+DefaultReadRetry/2 {
		t.Errorf("the plan took %v", d)
	}
	for _, image := range c.images {
		if image != setImages[0] {
			t.Errorf("checked %s after the first image's registry stayed away", image)
		}
	}
}

// Without a checker a Kubernetes request is refused: no image is ever set
// unchecked.
func TestNoCheckerNoKubernetesUpgrade(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	rep := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) { cfg.KubeImages = nil }).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonBadRequest || len(c.writes) != 0 {
		t.Fatalf("end %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
	}
}

// fkr is a fake kubeRegistry: digests by image, layers and bundles by
// digest, an error per call kind.
type fkr struct {
	digests map[string]string
	layers  map[string][]signature.LegacyLayer
	bundles map[string][][]byte
	err     map[string]error
	asked   []string
}

func (f *fkr) Resolve(_ context.Context, repo, tag string) (string, error) {
	f.asked = append(f.asked, "resolve "+repo+":"+tag)
	if err := f.err["resolve"]; err != nil {
		return "", err
	}
	d, ok := f.digests[repo+":"+tag]
	if !ok {
		return "", ErrNotFound
	}
	return d, nil
}

func (f *fkr) Legacy(_ context.Context, repo, digest string) ([]signature.LegacyLayer, error) {
	f.asked = append(f.asked, "legacy "+repo+"@"+digest)
	if err := f.err["legacy"]; err != nil {
		return nil, err
	}
	return f.layers[digest], nil
}

func (f *fkr) TagBundles(_ context.Context, repo, digest string, n int) ([][]byte, error) {
	f.asked = append(f.asked, "bundles "+repo+"@"+digest)
	if err := f.err["bundles"]; err != nil {
		return nil, err
	}
	return f.bundles[digest], nil
}

const (
	realAPI     = "sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773"
	realProxy   = "sha256:0585504d29fee419791fdbc36c88a9d39773376a565d6f0c688673243df139fc"
	realKubelet = "sha256:d837231da0e02845b07752a2d12d9bba5086afb8dc4850926862015dcdef8eea"
)

// recordedLayers are the recorded layers of a ".sig" tag.
func recordedLayers(t *testing.T, image string) []signature.LegacyLayer {
	t.Helper()
	dir := "../signature/testdata/kube/"
	b, err := os.ReadFile(dir + image + ".sig.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Layers []struct {
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	var out []signature.LegacyLayer
	for _, l := range m.Layers {
		p, err := os.ReadFile(dir + image + "." + strings.TrimPrefix(l.Digest, "sha256:") + ".payload")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, signature.LegacyLayer{Payload: p, Annotations: l.Annotations})
	}
	return out
}

func realRegistry(t *testing.T) *fkr {
	t.Helper()
	kubelet, err := os.ReadFile("../signature/testdata/kube/kubelet-v1.37.3.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	return &fkr{
		digests: map[string]string{
			"registry.k8s.io/kube-apiserver:v1.37.3": realAPI,
			"registry.k8s.io/kube-proxy:v1.36.0":     realProxy,
			"ghcr.io/siderolabs/kubelet:v1.37.3":     realKubelet,
		},
		layers:  map[string][]signature.LegacyLayer{realAPI: recordedLayers(t, "kube-apiserver"), realProxy: recordedLayers(t, "kube-proxy")},
		bundles: map[string][][]byte{realKubelet: {kubelet}},
		err:     map[string]error{},
	}
}

// The agent's checker on recorded registry answers and the real verifier:
// the three real images pass; each way the registry or a signature can
// fail gets its word; an image outside the checked repositories is never
// read.
func TestTheRealImageChecker(t *testing.T) {
	v, err := signature.NewKube()
	if err != nil {
		t.Fatal(err)
	}
	check := func(reg *fkr, image string) (string, Reason) {
		return (&kubeImages{reg: reg, v: v, maxBundles: DefaultMaxBundles}).Check(context.Background(), image)
	}
	for image, digest := range map[string]string{
		"registry.k8s.io/kube-apiserver:v1.37.3": realAPI,
		"registry.k8s.io/kube-proxy:v1.36.0":     realProxy,
		"ghcr.io/siderolabs/kubelet:v1.37.3":     realKubelet,
	} {
		if d, why := check(realRegistry(t), image); why != "" || d != digest {
			t.Errorf("%s: %q, %q", image, d, why)
		}
	}
	for _, tc := range []struct {
		name  string
		image string
		edit  func(*fkr)
		want  Reason
	}{
		{"the tag names another image's digest", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) {
			f.digests["registry.k8s.io/kube-apiserver:v1.37.3"] = realProxy
			f.layers[realProxy] = recordedLayers(t, "kube-apiserver")
		}, ReasonImageOtherDigest},
		{"kube-proxy's signature under the API server's name", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) {
			f.digests["registry.k8s.io/kube-apiserver:v1.37.3"] = realProxy
		}, ReasonImageOtherDigest},
		{"the staging layer alone", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) {
			f.layers[realAPI] = f.layers[realAPI][:1]
		}, ReasonImageSigner},
		{"no .sig tag", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) { f.err["legacy"] = ErrNoSignature }, ReasonImageSigMissing},
		{"a .sig tag of another form", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) { f.err["legacy"] = ErrSignatureForm }, ReasonImageSigInvalid},
		{"the signature registry away", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) { f.err["legacy"] = ErrRegistryUnreachable }, ReasonImageRegistry},
		{"the image registry away", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) { f.err["resolve"] = ErrRegistryUnreachable }, ReasonImageRegistry},
		{"no such tag", "registry.k8s.io/kube-apiserver:v1.37.9", func(*fkr) {}, ReasonImageNotFound},
		{"a digest of another form", "registry.k8s.io/kube-apiserver:v1.37.3", func(f *fkr) {
			f.digests["registry.k8s.io/kube-apiserver:v1.37.3"] = "sha512:" + realAPI[7:]
		}, ReasonImageRegistry},
		{"the kubelet's bundle for another digest", "ghcr.io/siderolabs/kubelet:v1.37.3", func(f *fkr) {
			f.digests["ghcr.io/siderolabs/kubelet:v1.37.3"] = realAPI
			f.bundles[realAPI] = f.bundles[realKubelet]
		}, ReasonImageOtherDigest},
		{"no kubelet bundle", "ghcr.io/siderolabs/kubelet:v1.37.3", func(f *fkr) { f.err["bundles"] = ErrNoSignature }, ReasonImageSigMissing},
		{"an empty list of kubelet bundles", "ghcr.io/siderolabs/kubelet:v1.37.3", func(f *fkr) { f.bundles[realKubelet] = nil }, ReasonImageSigMissing},
		{"the promoter's layers for the kubelet", "ghcr.io/siderolabs/kubelet:v1.37.3", func(f *fkr) {
			f.bundles[realKubelet] = [][]byte{[]byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)}
		}, ReasonImageSigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := realRegistry(t)
			tc.edit(reg)
			if _, why := check(reg, tc.image); why != tc.want {
				t.Errorf("%q, want %q", why, tc.want)
			}
		})
	}
	for _, image := range []string{
		"docker.io/library/kube-apiserver:v1.37.3",
		"registry.k8s.io/kube-apiserver:v1.37.3-fat",
		"registry.k8s.io/pause:v1.37.3",
		"ghcr.io/siderolabs/kubelet@" + realKubelet,
		"ghcr.io/siderolabs/installer:v1.37.3",
	} {
		reg := realRegistry(t)
		if _, why := check(reg, image); why != ReasonImageRepository || len(reg.asked) != 0 {
			t.Errorf("%s: %q, asked %v", image, why, reg.asked)
		}
	}
}

// The real registry's errors are the classes the checker reads.
func TestTheSignatureReadErrors(t *testing.T) {
	for err, want := range map[error]Reason{
		ErrNoSignature:         ReasonImageSigMissing,
		ErrSignatureForm:       ReasonImageSigInvalid,
		ErrRegistryUnreachable: ReasonImageRegistry,
		errors.New("other"):    ReasonImageRegistry,
		nil:                    "",
	} {
		if got := readReason(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
	for err, want := range map[error]error{
		ocisig.ErrNoSignature:                       ErrNoSignature,
		ocisig.ErrTooLarge:                          ErrSignatureForm,
		fmt.Errorf("read: %w", ocisig.ErrNotBundle): ErrSignatureForm,
		errors.New("connection reset"):              ErrRegistryUnreachable,
	} {
		if got := signatureReadError(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}
