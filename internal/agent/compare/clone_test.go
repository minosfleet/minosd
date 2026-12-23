package compare

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The machinery's copy of a configuration shares some fields with its
// source (its generated DeepCopy does not list them), so a patch tried on
// the copy changed the machine's own value as well, and every value of such
// a field was said to be met. Each patch has a copy of its own: another
// value differs, the machine's own matches, whatever was tried before it.
func TestAPatchTriedOnAMachineLeavesWhatTheNextIsHeldTo(t *testing.T) {
	const machineOwn = `machine:
  install:
    disk: /dev/sda
    grubUseUKICmdline: true
  nodeAnnotations:
    example/a: one
  network:
    searchDomains:
      - a.example
  features:
    imageCache:
      localEnabled: true
  registries:
    mirrors:
      docker.io:
        endpoints:
          - https://mirror.example
        skipFallback: true
  baseRuntimeSpecOverrides:
    process:
      rlimits: one
cluster:
  network:
    cni:
      name: flannel
      flannel:
        kubeNetworkPoliciesEnabled: true
`
	raw := node(t, "1.13", machine.TypeControlPlane, machineOwn)
	for name, c := range map[string]struct{ other, same string }{
		"install.grubUseUKICmdline": {"machine:\n  install:\n    grubUseUKICmdline: false\n", "machine:\n  install:\n    grubUseUKICmdline: true\n"},
		"nodeAnnotations":           {"machine:\n  nodeAnnotations:\n    example/a: two\n", "machine:\n  nodeAnnotations:\n    example/a: one\n"},
		"network.searchDomains":     {"machine:\n  network:\n    searchDomains:\n      - b.example\n", "machine:\n  network:\n    searchDomains:\n      - a.example\n"},
		"features.imageCache":       {"machine:\n  features:\n    imageCache:\n      localEnabled: false\n", "machine:\n  features:\n    imageCache:\n      localEnabled: true\n"},
		"mirror skipFallback": {"machine:\n  registries:\n    mirrors:\n      docker.io:\n        skipFallback: false\n",
			"machine:\n  registries:\n    mirrors:\n      docker.io:\n        skipFallback: true\n"},
		"baseRuntimeSpecOverrides": {"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      rlimits: two\n",
			"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      rlimits: one\n"},
		"flannel's network policies": {"cluster:\n  network:\n    cni:\n      flannel:\n        kubeNetworkPoliciesEnabled: false\n",
			"cluster:\n  network:\n    cni:\n      flannel:\n        kubeNetworkPoliciesEnabled: true\n"},
	} {
		t.Run(name, func(t *testing.T) {
			for text, want := range map[string]linkclient.PathState{c.other: linkclient.Differs, c.same: linkclient.Matches} {
				got, err := Machine(raw, tags["1.13"], leaves(t, text))
				if err != nil || len(got) != 1 || got[0].State != want {
					t.Errorf("%s\ngot %+v, %v; want %s", text, got, err, want)
				}
			}
		})
	}
	// A new key beside the machine's own is absent, not met.
	got, err := Machine(raw, tags["1.13"], leaves(t, "machine:\n  nodeAnnotations:\n    example/b: one\n"))
	if err != nil || len(got) != 1 || got[0].State != linkclient.Absent {
		t.Errorf("an annotation the machine lacks: %+v, %v", got, err)
	}
}

// A free field's number keeps the form the machine holds: 1.0 is a float to
// the patcher, on the bytes the engine patches and in the comparison, so a
// float over it differs, and a whole number, which Talos does not merge
// over it, is invalid in both.
func TestAFreeFieldsNumberKeepsItsForm(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, "machine:\n  kubelet:\n    extraConfig:\n      pa: PLACE\n")
	raw = bytes.Replace(raw, []byte("pa: PLACE"), []byte("pa: 1.0"), 1)
	for value, want := range map[string]linkclient.PathState{"2.5": linkclient.Differs, "2": linkclient.Invalid} {
		got, err := Machine(raw, tags["1.14"], leaves(t, "machine:\n  kubelet:\n    extraConfig:\n      pa: "+value+"\n"))
		if err != nil || len(got) != 1 || got[0].State != want {
			t.Errorf("pa: %s over 1.0: %+v, %v; want %s", value, got, err, want)
		}
	}
}

// The removal of one key of a map, in settings, leaves the machine's others
// and is done: what is tried to learn whether another document governs the
// key is tried on a copy. It was tried on what is sent, whose map the copy
// shared, so the key was there again and the removal was taken for one Talos undoes.
func TestARemovalInSettingsIsNotUndoneByWhatIsTried(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for name, c := range map[string]struct{ common, layer, has, hasNot string }{
			"nodeAnnotations": {"machine:\n  nodeAnnotations:\n    example/a: one\n    example/b: two\n",
				"machine:\n  nodeAnnotations:\n    example/b: !remove\n", "example/a: one", "example/b"},
			"features.imageCache": {"machine:\n  features:\n    imageCache:\n      localEnabled: true\n",
				"machine:\n  features:\n    imageCache:\n      localEnabled: !remove\n", "features:", "localEnabled"},
			"baseRuntimeSpecOverrides": {"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      rlimits: one\n      other: two\n",
				"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      other: !remove\n", "rlimits: one", "other: "},
		} {
			t.Run(line+" "+name, func(t *testing.T) {
				r, err := renderOnLine(t, line, c.common, c.layer)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(r.Text, c.has) || strings.Contains(r.Text, c.hasNot) {
					t.Errorf("want %q and no %q in\n%s", c.has, c.hasNot, r.Text)
				}
			})
		}
	}
}

// Between two parts of settings a free field's number keeps its form too:
// 1.0 is a float, a narrower layer's 2.5 goes over it, and a whole number,
// which Talos's patcher refuses there, is not taken.
func TestAFreeFieldsNumberKeepsItsFormBetweenParts(t *testing.T) {
	text := func(x string) string {
		return "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      x: " + x + "\n"
	}
	for _, line := range []string{"1.13", "1.14"} {
		if r, err := renderOnLine(t, line, text("1.0"), text("2.5")); err != nil || !strings.Contains(r.Text, "x: 2.5") {
			t.Errorf("%s: 2.5 over 1.0: %v, want it in\n%s", line, err, r.Text)
		}
		if _, err := renderOnLine(t, line, text("1.0"), text("2")); !errors.Is(err, ErrSettingsUnmerged) {
			t.Errorf("%s: 2 over 1.0: %v, want what Talos's patcher says of it", line, err)
		}
	}
}
