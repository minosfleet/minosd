package apply

import (
	"errors"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/stdpatches"
	"github.com/siderolabs/talos/pkg/machinery/config/types/k8s"
)

// The image fields of a machine configuration a Kubernetes upgrade moves,
// by the names the upgrade engine gives them.
const (
	ImageAPIServer         = "apiServer"
	ImageControllerManager = "controllerManager"
	ImageScheduler         = "scheduler"
	ImageProxy             = "kubeProxy"
	ImageKubelet           = "kubelet"
)

// imageField is where a component's image is written: the 1.14 document
// of its kind when the configuration holds one, else the v1alpha1 field,
// as the machinery's own standard patches decide it (stdpatches.Guess*).
type imageField struct {
	doc    string   // the document's kind
	legacy []string // the v1alpha1 path
	guess  func(config.Container) *config.VersionContract
	patch  func(*config.VersionContract, string) ([]byte, error)
}

var imageFields = map[string]imageField{
	ImageAPIServer: {k8s.KubeAPIServerConfig, []string{"cluster", "apiServer", "image"},
		stdpatches.GuessVersionContractKubeAPIServer, stdpatches.WithKubeAPIServerImage},
	ImageControllerManager: {k8s.KubeControllerManagerConfig, []string{"cluster", "controllerManager", "image"},
		stdpatches.GuessVersionContractKubeControllerManager, stdpatches.WithKubeControllerManagerImage},
	ImageScheduler: {k8s.KubeSchedulerConfig, []string{"cluster", "scheduler", "image"},
		stdpatches.GuessVersionContractKubeScheduler, stdpatches.WithKubeSchedulerImage},
	ImageProxy: {k8s.KubeProxyConfig, []string{"cluster", "proxy", "image"},
		stdpatches.GuessVersionContractKubeProxy, stdpatches.WithKubeProxyImage},
	ImageKubelet: {k8s.KubeletConfig, []string{"machine", "kubelet", "image"},
		stdpatches.GuessVersionContractKubelet, stdpatches.WithKubeletImage},
}

// Errors of ImageOf and BuildImage: classes, never the machinery's text,
// which may quote the configuration.
var (
	ErrImageUnreadable = errors.New("apply: the configuration cannot be read for its images")
	ErrImageNotBuilt   = errors.New("apply: the image change cannot be built from the configuration")
)

// key is the flattened key of the field in a configuration: the document
// the machinery's guess names, and the field's path there.
func (f imageField) key(cfg config.Provider) string {
	if f.guess(cfg).MultidocKubernetesConfigSupported() {
		return f.doc + "\x01\x01image"
	}
	return legacy + "\x01\x01" + strings.Join(f.legacy, "\x00")
}

// ImageOf is the image a machine's configuration names for component, in
// the field the machine holds (the 1.14 document of its kind, or the
// v1alpha1 field): "" when the field is not set, which Talos then fills
// with its own default, never read here. Nothing else of the configuration
// is kept.
func ImageOf(raw []byte, component string) (image string, err error) {
	defer func() {
		if recover() != nil {
			image, err = "", ErrImageUnreadable
		}
	}()
	f, ok := imageFields[component]
	if !ok {
		return "", ErrImageUnreadable
	}
	cfg, err := loadQuiet(raw)
	if err != nil {
		return "", ErrImageUnreadable
	}
	flat, err := flatten(cfg)
	if err != nil {
		return "", ErrImageUnreadable
	}
	e, ok := flat[f.key(cfg)]
	switch {
	case !ok:
		return "", nil
	case !e.str:
		return "", ErrImageUnreadable
	}
	return e.text, nil
}

// ProxyOn says whether a machine's configuration runs kube-proxy: true
// unless the configuration disables it (v1alpha1's cluster.proxy.disabled,
// or the kube-proxy document of a newer Talos). Nothing of the
// configuration is kept.
func ProxyOn(raw []byte) (on bool, err error) {
	defer func() {
		if recover() != nil {
			on, err = false, ErrImageUnreadable
		}
	}()
	cfg, err := loadQuiet(raw)
	if err != nil {
		return false, ErrImageUnreadable
	}
	// The quiet loader's container answers nil for every accessor that
	// reads the v1alpha1 document; a container made by container.New from
	// the same documents (no validation either) answers as Talos does: the
	// kube-proxy document of a newer Talos first, else v1alpha1's field.
	c, err := container.New(cfg.Documents()...)
	if err != nil {
		return false, ErrImageUnreadable
	}
	p := c.K8sProxyConfig()
	if p == nil {
		// Neither a kube-proxy document nor a v1alpha1 document: not a
		// machine's configuration, so nothing is decided.
		return false, ErrImageUnreadable
	}
	return p.Enabled(), nil
}

// BuildImage is the machine's configuration (raw, secrets included, as the
// machine returned it) with component's image set to image, made with the
// machinery's standard patch for that field and Talos's own patcher, in
// memory, as talosctl upgrade-k8s patches it. It refuses, with
// ErrImageNotBuilt and nothing else, a configuration that holds the
// redaction marker or does not load, a patch that fails, and a result that
// changes anything but that one field to that one value: no other leaf, no
// secret, no document added or removed.
func BuildImage(raw []byte, component, image string) (out []byte, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, ErrImageNotBuilt
		}
	}()
	f, ok := imageFields[component]
	if !ok || image == "" || holdsMarker(raw) {
		return nil, ErrImageNotBuilt
	}
	before, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil || leafHoldsMarker(before) {
		return nil, ErrImageNotBuilt
	}
	key := f.key(before)
	patch, err := stdpatches.PreparePatch(f.patch(f.guess(before), image))
	if err != nil {
		return nil, ErrImageNotBuilt
	}
	o, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{patch})
	if err != nil {
		return nil, ErrImageNotBuilt
	}
	if out, err = o.Bytes(); err != nil || holdsMarker(out) {
		return nil, ErrImageNotBuilt
	}
	after, err := configloader.NewFromBytes(out, configloader.WithNoValidation())
	if err != nil || leafHoldsMarker(after) {
		return nil, ErrImageNotBuilt
	}
	fb, err := flatten(before)
	if err != nil {
		return nil, ErrImageNotBuilt
	}
	fa, err := flatten(after)
	if err != nil {
		return nil, ErrImageNotBuilt
	}
	if !onlyTheField(changes(fb, fa), key, fa, image) {
		return nil, ErrImageNotBuilt
	}
	if len(before.Documents()) != len(after.Documents()) {
		return nil, ErrImageNotBuilt
	}
	if same, err := sameSecrets(before, after, fb, fa); err != nil || !same {
		return nil, ErrImageNotBuilt
	}
	return out, nil
}

// onlyTheField says whether the leaves that changed are exactly the field
// of key, now the string image.
func onlyTheField(changed []string, key string, after map[string]entry, image string) bool {
	return len(changed) == 1 && changed[0] == key && after[key].str && after[key].text == image
}

// SameConfig says whether two machine configurations hold the same leaves,
// as the apply engine compares what runs with what it sent.
func SameConfig(a, b []byte) bool { return sameConfig(a, b) }
