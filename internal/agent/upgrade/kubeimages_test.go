package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// An image a machine already names at the target is checked too, once:
// at a takeover it may run under a try this session would keep, and a
// kube-proxy field at the target is what the manifests sync rolls out.
func TestAnImageAtItsTargetIsCheckedToo(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setField(c, "10.0.0.10", "kubeProxy", "registry.k8s.io/kube-proxy:"+k8sTo)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if !slices.Contains(c.images, "registry.k8s.io/kube-proxy:"+k8sTo) || len(c.images) != 5 {
		t.Errorf("checked %v", c.images)
	}
	c = newKubeCluster(1, 1, k8sFrom)
	setField(c, "10.0.0.10", "kubeProxy", "registry.k8s.io/kube-proxy:"+k8sTo)
	c.imageWords = map[string]Reason{"registry.k8s.io/kube-proxy:" + k8sTo: ReasonImageSigner}
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndSignatureRefused || rep.Refused != ReasonImageSigner || len(c.tries()) != 0 {
		t.Errorf("a kube-proxy at its target refused: end %q (%q), tries %v", rep.End, rep.Refused, c.tries())
	}
}

// At a takeover a worker runs the target's kubelet under a try the
// session taken over sent: the image is checked like any, and one the
// check refuses, or of a repository it does not check, is neither kept nor
// tried again.
func TestATakeoverKeepsNoImageUnchecked(t *testing.T) {
	for _, tc := range []struct {
		name, image string
		words       map[string]Reason
		end         End
		refused     Reason
	}{
		{"a signature refused", "ghcr.io/siderolabs/kubelet:" + k8sTo, map[string]Reason{"ghcr.io/siderolabs/kubelet:" + k8sTo: ReasonImageSigInvalid}, EndSignatureRefused, ReasonImageSigInvalid},
		{"a mirror", "mirror.example:5000/siderolabs/kubelet:" + k8sTo, nil, EndRefused, ReasonImageRepository},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setK8s(c, "10.0.0.10", k8sTo)
			w := c.m("10.0.1.10")
			w.kc.prev = maps.Clone(w.kc.active)
			w.kc.active["kubelet"] = tc.image
			w.kc.rollbackAt = c.clock.Add(DefaultWorkerWindow)
			w.kc.version++
			w.kc.run(w, c.clock)
			c.imageWords = tc.words
			r := kreq(k8sTo)
			r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: AlreadyAt}, {Machine: "10.0.1.10", State: Pending}}
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != tc.end || rep.Refused != tc.refused {
				t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if got := w.kc.stored["kubelet"]; imageVersion(got) != k8sFrom || len(c.tries()) != 0 || len(c.written("keep")) != 0 {
				t.Errorf("the worker keeps %q; tries %v, keeps %v", got, c.tries(), c.written("keep"))
			}
		})
	}
}

// change applies no image the run did not check, whatever the plan
// said: the machine fails with nothing tried; a checked image is tried.
func TestAChangeTakesOnlyACheckedImage(t *testing.T) {
	for _, checked := range []bool{false, true} {
		c := newKubeCluster(1, 1, k8sFrom)
		setK8s(c, "10.0.0.10", k8sTo)
		e := kubeEngine(t, c, "10.0.1.10")
		r := &run{e: e, req: kreq(k8sTo), toEnd: context.Background()}
		r.entries, _ = e.members(context.Background(), ft{c}, nil)
		var en *entry
		for _, x := range r.entries {
			if x.addr == "10.0.1.10" {
				en = x
			}
		}
		want := "ghcr.io/siderolabs/kubelet:" + k8sTo
		en.kube = []kubeChange{{c: compKubelet, from: "ghcr.io/siderolabs/kubelet:" + k8sFrom, want: want}}
		r.checked = map[string]bool{want: checked}
		ok := r.change(context.Background(), en, en.kube[0])
		tried := c.triedTimes("10.0.1.10", "kubelet")
		switch {
		case !checked && (ok || en.step.State != Failed || en.step.Reason != ReasonImageRepository || tried != 0):
			t.Errorf("unchecked: ok %v, %s/%s, tried %d", ok, en.step.State, en.step.Reason, tried)
		case checked && tried != 1:
			t.Errorf("checked: ok %v, %s/%s, tried %d", ok, en.step.State, en.step.Reason, tried)
		}
	}
}

// A call-off while a registry does not answer ends the check canceled,
// not imageRegistryUnreachable.
func TestACallOffDuringTheCheckIsCanceled(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.KubeImages = checkFunc(func(_ context.Context, image string) (string, Reason) {
			c.mu.Lock()
			c.images = append(c.images, image)
			c.mu.Unlock()
			cancel()
			return "", ReasonImageRegistry
		})
	})
	rep := e.Run(ctx, kreq(k8sTo), Control{})
	if rep.End != EndCanceled || rep.Refused != "" || len(c.images) != 1 {
		t.Fatalf("end %q (%q), checked %d", rep.End, rep.Refused, len(c.images))
	}
	if p := ProgressOf("ur-1", rep); p.Reason != string(EndCanceled) || p.Refused != "" {
		t.Errorf("the link is told %q (%q)", p.Reason, p.Refused)
	}
	if len(c.tries()) != 0 {
		t.Errorf("tries %v", c.tries())
	}
}

type checkFunc func(context.Context, string) (string, Reason)

func (f checkFunc) Check(ctx context.Context, image string) (string, Reason) { return f(ctx, image) }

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

// The manifests sync reads kube-proxy's image from a control plane on the
// target, also one the request leaves out: its image is checked before any
// machine changes, and one of a repository the agent does not check
// refuses the request with nothing tried and nothing synced.
func TestALeftOutControlPlanesKubeProxyIsChecked(t *testing.T) {
	for _, tc := range []struct {
		name, image string
		end         End
		refused     Reason
	}{
		{"a mirror", "mirror.example:5000/evil/kube-proxy:" + k8sTo, EndRefused, ReasonImageRepository},
		{"the release's", "registry.k8s.io/kube-proxy:" + k8sTo, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setK8s(c, "10.0.0.10", k8sTo)
			setField(c, "10.0.0.10", "kubeProxy", tc.image)
			r := kreq(k8sTo)
			r.Machines = []string{"10.0.1.10"}
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != tc.end || rep.Refused != tc.refused {
				t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if tc.end != "" {
				if len(c.tries()) != 0 || len(c.syncs) != 0 {
					t.Errorf("tries %v, syncs %v", c.tries(), c.syncs)
				}
				return
			}
			if !slices.Contains(c.images, tc.image) {
				t.Errorf("checked %v", c.images)
			}
			if len(c.syncProxies) != 1 || !slices.Equal(c.syncProxies[0], []string{tc.image}) {
				t.Errorf("the sync was given %v", c.syncProxies)
			}
		})
	}
}

// At a takeover a control plane done by the earlier session is read by the
// sync like any other: its kube-proxy image is checked again, and a refusal
// ends the request before anything else changes: machineFailed, as a
// takeover has changed machines already, the word on no machine of the
// report and not told to the hub (the done control plane's is in the
// agent's log).
func TestADoneControlPlanesKubeProxyIsCheckedAtATakeover(t *testing.T) {
	image := "registry.k8s.io/kube-proxy:" + k8sTo
	for _, words := range []map[string]Reason{nil, {image: ReasonImageSigner}} {
		c := newKubeCluster(1, 1, k8sFrom)
		setK8s(c, "10.0.0.10", k8sTo)
		c.imageWords = words
		r := kreq(k8sTo)
		r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done}, {Machine: "10.0.1.10", State: Pending}}
		rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
		if !slices.Contains(c.images, image) {
			t.Errorf("checked %v", c.images)
		}
		if words == nil {
			if rep.End != "" {
				t.Errorf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			continue
		}
		if rep.End != EndMachineFailed || rep.Refused != ReasonImageSigner || len(c.tries()) != 0 || len(c.syncs) != 0 {
			t.Errorf("refused: end %q (%q), tries %v, syncs %v", rep.End, rep.Refused, c.tries(), c.syncs)
		}
		if st := states(rep); st["10.0.0.10"] != "done/" || st["10.0.1.10"] != "skipped/"+string(ReasonHalted) {
			t.Errorf("states %v", st)
		}
		if p := ProgressOf("ur-1", rep); p.Refused != "" {
			t.Errorf("the hub is told %q", p.Refused)
		}
	}
}

// A control plane done before a takeover with no kube-proxy image set (set
// back by hand) renders Talos's default: the default at the target is what
// is checked and given to the sync.
func TestAnUnsetKubeProxyIsCheckedAtItsDefault(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setK8s(c, "10.0.0.10", k8sTo)
	setField(c, "10.0.0.10", "kubeProxy", "")
	r := kreq(k8sTo)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done}, {Machine: "10.0.1.10", State: Pending}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	want := DefaultProxyRepository + ":" + k8sTo
	if !slices.Contains(c.images, want) || len(c.syncProxies) != 1 || !slices.Equal(c.syncProxies[0], []string{want}) {
		t.Errorf("end %q (%q), checked %v, the sync was given %v", rep.End, rep.Refused, c.images, c.syncProxies)
	}
}
