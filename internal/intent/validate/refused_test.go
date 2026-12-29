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

// A map key goes into a path as written, but the path ends before a key that
// is a private key, also when nothing before has looked for keys.
func TestSettingsHeldNamesNoPrivateKey(t *testing.T) {
	text := func(host string) string {
		return "machine:\n  registries:\n    config:\n      " + host + ":\n        auth:\n          password: abc\n"
	}
	for name, c := range map[string]struct{ host, path string }{
		"a host":              {"ghcr.io", `machine.registries.config."ghcr.io".auth.password`},
		"a private key":       {`"-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIA==\n-----END PRIVATE KEY-----"`, "machine.registries.config"},
		"the same in base64":  {"LS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0tCk1DNENBUUF3QlFZREsyVndCQ0lFSUE9PQo=", "machine.registries.config"},
		"the same in escapes": {`"\x2d----BEGIN PRIVATE KEY-----"`, "machine.registries.config"},
	} {
		parts := SettingsHeld(text(c.host), true)
		if len(parts) != 1 || parts[0].Line != 6 || parts[0].Reason != intent.ReasonRedactedPath {
			t.Errorf("%s: %+v; want one redacted path at line 6", name, parts)
			continue
		}
		got := ""
		if parts[0].Path != nil {
			got = *parts[0].Path
		}
		if got != c.path {
			t.Errorf("%s: the path is %q, want %q", name, got, c.path)
		}
	}
}

// A text the check refused for a document of a name kept for the agent is
// refused at each such document's first line, and nowhere else.
func TestAgentDocumentsAreRefusedAtTheirLines(t *testing.T) {
	text := "machine:\n  sysctls:\n    a: \"1\"\n" + // lines 1-3
		"---\napiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: !remove\n" + // 4-8, the document at 5
		"---\napiVersion: v1alpha1\nkind: UserVolumeConfig\nname: data\nvolumeType: directory\n" + // 9-13
		"---\n# a comment\napiVersion: v1alpha1\nkind: ExistingVolumeConfig\nname: Minosd-Agent-Old\n$patch: delete\n" // 14-19, at 16
	parts := AgentDocuments(text)
	if len(parts) != 2 {
		t.Fatalf("parts = %+v, want two", parts)
	}
	for i, line := range []int32{5, 16} {
		if p := parts[i]; p.Line != line || p.Reason != intent.ReasonAgentDocument || p.Path != nil {
			t.Errorf("part %d = line %d, %q, path %v; want line %d, agentDocument, no path", i, p.Line, p.Reason, p.Path, line)
		}
	}
	if parts := AgentDocuments("machine:\n  sysctls:\n    a: \"1\"\n"); parts != nil {
		t.Errorf("a text without one: %+v", parts)
	}
}
