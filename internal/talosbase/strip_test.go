package talosbase

import (
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"
)

// imageFields are the image fields upgrades own, as the agent names them
// (the intent package's list, written out here so that this package's
// tests do not depend on it).
func imageFields(kind string) [][]string {
	switch kind {
	case "":
		return [][]string{
			{"cluster", "apiServer", "image"}, {"cluster", "controllerManager", "image"},
			{"cluster", "scheduler", "image"}, {"cluster", "proxy", "image"},
			{"machine", "kubelet", "image"}, {"machine", "install", "image"},
		}
	case "KubeAPIServerConfig", "KubeControllerManagerConfig", "KubeSchedulerConfig", "KubeProxyConfig", "KubeletConfig":
		return [][]string{{"image"}}
	case "UnattendedInstallConfig":
		return [][]string{{"installer", "image"}}
	}
	return nil
}

// TestStrip: the clusters' installer is not the base's, so their
// difference holds the install image; stripped alike, base and live give a
// difference that holds no image field, and that still renders the
// stripped live (Difference checks it). The inference takes the same
// fields away.
func TestStrip(t *testing.T) {
	for _, made := range created {
		for _, patched := range []bool{false, true} {
			cp, w := cluster(t, made, patched)
			bundle, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			for role, live := range map[machine.Type]config.Provider{machine.TypeControlPlane: cp, machine.TypeWorker: w} {
				in, err := InputsOf(live, made)
				if err != nil {
					t.Fatal(err)
				}
				base, err := Base(in, bundle, role)
				if err != nil {
					t.Fatal(err)
				}
				whole, err := Difference(base, live)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(whole.Sets), "installer:v1.14.5") {
					t.Fatalf("created on %s, %s: the unstripped difference lacks the installer; the test proves nothing", made, role)
				}
				sb, err := Strip(base, imageFields)
				if err != nil {
					t.Fatal(err)
				}
				sl, err := Strip(live, imageFields)
				if err != nil {
					t.Fatal(err)
				}
				d, err := Difference(sb, sl)
				if err != nil {
					t.Fatalf("created on %s (patched %v), %s: %v", made, patched, role, err)
				}
				for _, text := range [][]byte{d.Sets, d.Deletions} {
					if f := ownedIn(t, text); f != "" {
						t.Errorf("created on %s (patched %v), %s: the stripped difference holds %s", made, patched, role, f)
					}
				}
				ch, err := InferContract(live, bundle, role, imageFields)
				if err != nil {
					t.Fatal(err)
				}
				if ch.Lines[made.String()] != d.Lines() {
					t.Errorf("created on %s, %s: inferred %d lines for its contract, stripped difference %d", made, role, ch.Lines[made.String()], d.Lines())
				}
			}
		}
	}
}

// ownedIn names an image field a patch text holds, or "".
func ownedIn(t *testing.T, text []byte) string {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(string(text)))
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			return ""
		}
		kind, _ := m["kind"].(string)
		for _, f := range imageFields(kind) {
			if holds(m, f) {
				return kind + " " + strings.Join(f, ".")
			}
		}
	}
}
