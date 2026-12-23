package validate

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

// A settings text the check calls unreadable is refused at the part that is
// wrong, by name: "not YAML, line 1" is said of a text that is not YAML.
func TestSettingsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		text, path string
		line       int32
		reason     intent.Reason
	}{
		"a field Talos does not know":        {"machine:\n  sysctls:\n    a: \"1\"\n  nosuchfield: 1\n", "machine.nosuchfield", 4, intent.ReasonUnknownField},
		"one in the second document":         {"machine:\n  sysctls:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostnme: a\n", "hostnme", 7, intent.ReasonUnknownField},
		"one beside a value the text resets": {"machine:\n  certSANs: !replace\n    - a.example\n  kubelet:\n    imagee: a\n", "machine.kubelet.imagee", 5, intent.ReasonUnknownField},
		"a value of another type":            {"machine:\n  sysctls: 1\n", "machine.sysctls", 2, intent.ReasonInvalidValue},
		"a kind Talos does not know":         {"# a\napiVersion: v1alpha1\nkind: NoSuchConfig\nname: a\nb: 1\n", "", 2, intent.ReasonNotConfigDocument},
		"one of its header alone":            {"machine:\n  sysctls:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: VLANConfg\nname: v\n", "", 5, intent.ReasonNotConfigDocument},
		"one removed whole":                  {"apiVersion: v1alpha1\nkind: VLANConfg\nname: v\n$patch: delete\n", "", 1, intent.ReasonNotConfigDocument},
		"one that only removes":              {"apiVersion: v1alpha1\nkind: VLANConfg\nname: v\nmtu: !remove\n", "", 1, intent.ReasonNotConfigDocument},
		"a version Talos does not know":      {"apiVersion: v1alpha2\nkind: VLANConfig\nname: v\n", "", 1, intent.ReasonNotConfigDocument},
		"an image upgrades own":              {"machine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.37.2\n", "machine.kubelet.image", 3, intent.ReasonOwnedByUpgrades},
		"one inside a list":                  {"machine:\n  network:\n    interfaces:\n      - interface: eth0\n      - interface: eth1\n        mtuu: 1\n", "machine.network.interfaces[1].mtuu", 6, intent.ReasonUnknownField},
		"one with a map of its own":          {"machine:\n  kublet:\n    extraArgs:\n      a: b\n", "machine.kublet", 2, intent.ReasonUnknownField},
		"an anchor":                          {"machine:\n  sysctls: &s {a: \"1\"}\n", "", 1, intent.ReasonNotYaml},
		"lists nested past the bound":        {"machine:\n  sysctls: " + strings.Repeat("[", 9000) + strings.Repeat("]", 9000) + "\n", "", 2, intent.ReasonLimit},
		"not YAML":                           {"machine:\n  sysctls: {a: \"1\"}\n  b: [\n", "", 3, intent.ReasonNotYaml},
	} {
		t.Run(name, func(t *testing.T) {
			if _, why := intent.CheckSettings(c.text, intent.TalosRedaction); why != intent.SettingsUnreadable {
				t.Fatalf("the check says %q, want %q", why, intent.SettingsUnreadable)
			}
			p := SettingsRefused(c.text)
			path := ""
			if p.Path != nil {
				path = *p.Path
			}
			if p.Reason != c.reason || p.Line != c.line || path != c.path {
				t.Errorf("line %d, path %q, %s; want line %d, path %q, %s", p.Line, path, p.Reason, c.line, c.path, c.reason)
			}
		})
	}
}
