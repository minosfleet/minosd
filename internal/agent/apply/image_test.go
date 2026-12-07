package apply

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
)

// The upgrade engine names the fields by these words.
func TestTheImageFieldsAreNamed(t *testing.T) {
	for _, n := range []string{"apiServer", "controllerManager", "scheduler", "kubeProxy", "kubelet"} {
		if _, ok := imageFields[n]; !ok {
			t.Errorf("no field %s", n)
		}
	}
	if len(imageFields) != 5 {
		t.Errorf("%d fields", len(imageFields))
	}
}

// Each field is read where the machine holds it and moved there alone:
// the v1alpha1 field of a generated 1.13 configuration, the document of
// its kind in a generated 1.14 one.
func TestBuildImageMovesOneField(t *testing.T) {
	v := constants.DefaultKubernetesVersion
	for _, tc := range []struct {
		name string
		raw  []byte
		doc  bool
	}{
		{"1.13", node(t, "1.13", machine.TypeControlPlane, ""), false},
		{"1.14", node(t, "1.14", machine.TypeControlPlane, ""), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range []string{ImageAPIServer, ImageControllerManager, ImageScheduler, ImageProxy, ImageKubelet} {
				from, err := ImageOf(tc.raw, f)
				if err != nil || !strings.HasSuffix(from, ":v"+v) {
					t.Fatalf("%s: %q %v", f, from, err)
				}
				want := strings.TrimSuffix(from, v) + "99.0.1"
				out, err := BuildImage(tc.raw, f, want)
				if err != nil {
					t.Fatalf("%s: %v", f, err)
				}
				if got, _ := ImageOf(out, f); got != want {
					t.Errorf("%s: moved to %q", f, got)
				}
				cfg, err := loadQuiet(out)
				if err != nil {
					t.Fatal(err)
				}
				flat, err := flatten(cfg)
				if err != nil {
					t.Fatal(err)
				}
				key := legacy + "\x01\x01" + strings.Join(imageFields[f].legacy, "\x00")
				if tc.doc {
					key = imageFields[f].doc + "\x01\x01image"
				}
				if e := flat[key]; e.text != want {
					t.Errorf("%s: the field the machine holds says %q", f, e.text)
				}
				for _, other := range []string{ImageAPIServer, ImageControllerManager, ImageScheduler, ImageProxy, ImageKubelet} {
					if other == f {
						continue
					}
					a, _ := ImageOf(tc.raw, other)
					b, _ := ImageOf(out, other)
					if a != b {
						t.Errorf("%s moved %s too", f, other)
					}
				}
				if _, err := configloader.NewFromBytes(out); err != nil {
					t.Errorf("%s: the result does not load: %v", f, err)
				}
			}
		})
	}
}

// What BuildImage refuses: a configuration that holds the redaction
// marker or does not load, an unknown field, an empty image, and a result
// that moves anything but the one field.
func TestBuildImageRefuses(t *testing.T) {
	raw := node(t, "1.14", machine.TypeControlPlane, "")
	if _, err := BuildImage([]byte(strings.Replace(string(raw), "token: ", "token: "+marker+" #", 1)), ImageKubelet, "x:v1.0.0"); err == nil {
		t.Error("the redaction marker")
	}
	if _, err := BuildImage([]byte("not: [a configuration"), ImageKubelet, "x:v1.0.0"); err == nil {
		t.Error("not a configuration")
	}
	if _, err := BuildImage(raw, "etcd", "x:v1.0.0"); err == nil {
		t.Error("an unknown field")
	}
	if _, err := BuildImage(raw, ImageKubelet, ""); err == nil {
		t.Error("an empty image")
	}
	// The same image: nothing moves, which is not one field.
	from, _ := ImageOf(raw, ImageKubelet)
	if _, err := BuildImage(raw, ImageKubelet, from); err == nil {
		t.Error("no change")
	}
}

// A patch that changed any other leaf as well, or the field to another
// value or form, is refused: the patcher's output is not trusted to touch
// only what it was asked to.
func TestOnlyTheFieldChanges(t *testing.T) {
	const key, image = "a", "x:v1.0.0"
	after := map[string]entry{key: {str: true, text: image}, "b": {str: true, text: "y"}}
	if !onlyTheField([]string{key}, key, after, image) {
		t.Error("the one field is refused")
	}
	for name, changed := range map[string][]string{"another leaf too": {key, "b"}, "another leaf first": {"b", key}, "another leaf only": {"b"}, "nothing": nil} {
		if onlyTheField(changed, key, after, image) {
			t.Errorf("%s: taken", name)
		}
	}
	if onlyTheField([]string{key}, key, after, "x:v1.0.1") {
		t.Error("another value: taken")
	}
	if onlyTheField([]string{key}, key, map[string]entry{key: {text: image}}, image) {
		t.Error("not a string: taken")
	}
}

// A field that is not set is said as such, never Talos's default.
func TestImageOfAFieldNotSet(t *testing.T) {
	gen := string(node(t, "1.13", machine.TypeWorker, ""))
	line := "        image: ghcr.io/siderolabs/kubelet:v" + constants.DefaultKubernetesVersion + "\n"
	if !strings.Contains(gen, line) {
		t.Fatal("the generated configuration names no kubelet image")
	}
	raw := []byte(strings.Replace(gen, line, "", 1))
	got, err := ImageOf(raw, ImageKubelet)
	if err != nil || got != "" {
		t.Errorf("%q %v", got, err)
	}
}

// ProxyOn reads kube-proxy as Talos runs it: on unless the configuration
// disables it, in the v1alpha1 field (1.13) or the KubeProxyConfig
// document (1.14).
func TestProxyOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want bool
	}{
		{"1.13", node(t, "1.13", machine.TypeControlPlane, ""), true},
		{"1.14", node(t, "1.14", machine.TypeControlPlane, ""), true},
		{"1.13 disabled", node(t, "1.13", machine.TypeControlPlane, "cluster:\n  proxy:\n    disabled: true\n"), false},
		{"1.14 disabled", node(t, "1.14", machine.TypeControlPlane, "apiVersion: v1alpha1\nkind: KubeProxyConfig\nenabled: false\n"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			on, err := ProxyOn(tc.raw)
			if err != nil || on != tc.want {
				t.Errorf("%v %v, want %v", on, err, tc.want)
			}
		})
	}
	if _, err := ProxyOn([]byte("not: [a configuration")); err == nil {
		t.Error("an unreadable configuration was read")
	}
	if _, err := ProxyOn([]byte("apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: a\n")); err == nil {
		t.Error("a configuration with no v1alpha1 and no kube-proxy document was read")
	}
}

// A kube-proxy field that is not set is set by BuildImage, as the upgrade
// engine sets it, on the configuration Talos generates for each line with
// that field taken out: the v1alpha1 field (1.13) or the KubeProxyConfig
// document's (1.14). The result loads and says the image.
func TestBuildImageSetsAnUnsetKubeProxy(t *testing.T) {
	line := "kube-proxy:v" + constants.DefaultKubernetesVersion
	want := "registry.k8s.io/kube-proxy:v99.0.1"
	for _, v := range []string{"1.13", "1.14"} {
		t.Run(v, func(t *testing.T) {
			gen := string(node(t, v, machine.TypeControlPlane, ""))
			var kept []string
			cut := 0
			for _, l := range strings.SplitAfter(gen, "\n") {
				if strings.Contains(l, "image:") && strings.Contains(l, line) {
					cut++
					continue
				}
				kept = append(kept, l)
			}
			if cut != 1 {
				t.Fatalf("%d kube-proxy image lines in the generated configuration", cut)
			}
			raw := []byte(strings.Join(kept, ""))
			if got, err := ImageOf(raw, ImageProxy); err != nil || got != "" {
				t.Fatalf("the field taken out reads %q %v", got, err)
			}
			if on, err := ProxyOn(raw); err != nil || !on {
				t.Fatalf("kube-proxy on: %v %v", on, err)
			}
			out, err := BuildImage(raw, ImageProxy, want)
			if err != nil {
				t.Fatalf("an unset kube-proxy was not set: %v", err)
			}
			if got, _ := ImageOf(out, ImageProxy); got != want {
				t.Errorf("set to %q", got)
			}
			for _, other := range []string{ImageAPIServer, ImageControllerManager, ImageScheduler, ImageKubelet} {
				a, _ := ImageOf(raw, other)
				b, _ := ImageOf(out, other)
				if a != b {
					t.Errorf("%s moved too", other)
				}
			}
			if _, err := configloader.NewFromBytes(out); err != nil {
				t.Errorf("the result does not load: %v", err)
			}
		})
	}
}
