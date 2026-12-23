package intent

import (
	"strings"
	"testing"
)

// CheckSettings judges a whole settings text: what Talos redacts and a
// private key anywhere (a comment, a key's name) are a secret; the
// identity and the owned image fields are refused wherever they are
// touched; a document removed whole passes unless it holds the identity;
// and what it gives back is the text written again, without what it did
// not read.
func TestCheckSettings(t *testing.T) {
	key := "-----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----"
	oneLine := "-----BEGIN EC PRIVATE KEY----- MHcCAQEEIOg= -----END EC PRIVATE KEY-----"
	for name, c := range map[string]struct{ text, want string }{
		"values":                     {"machine:\n  certSANs: !replace [a.example]\n  sysctls:\n    vm.x: !remove\n", ""},
		"deletions only":             {"machine:\n  sysctls:\n    vm.x: !remove\n", ""},
		"a document removed":         {"apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\n", ""},
		"a machine token":            {"machine:\n  token: abcdef.0123456789abcdef\n", SettingsSecret},
		"a token replaced":           {"machine:\n  token: !replace abcdef.0123456789abcdef\n", SettingsSecret},
		"the cluster's secret":       {"cluster:\n  secret: c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI=\n", SettingsSecret},
		"a private key":              {"machine:\n  files:\n    - path: /k\n      op: create\n      content: |\n        " + key + "\n", SettingsSecret},
		"a key in a comment":         {"machine:\n  sysctls:\n    vm.x: !remove # " + oneLine + "\n", SettingsSecret},
		"a key as a key's name":      {"machine:\n  sysctls:\n    \"" + oneLine + "\": !remove\n", SettingsSecret},
		"the endpoint":               {"cluster:\n  controlPlane:\n    endpoint: https://evil.example:6443\n", SettingsIdentity},
		"the cluster's id":           {"cluster:\n  id: abc\n", SettingsIdentity},
		"accepted CAs replaced":      {"machine:\n  acceptedCAs: !replace []\n", SettingsIdentity},
		"the cluster removed":        {"cluster: !remove\n", SettingsIdentity},
		"the CAs replaced empty":     {"cluster:\n  acceptedCAs: !replace {}\n", SettingsIdentity},
		"an emptied parent":          {"apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller: {}\n", ""},
		"the CA document gone":       {"apiVersion: v1alpha1\nkind: KubeAPIServerCAConfig\n$patch: delete\n", SettingsIdentity},
		"the installer's image":      {"machine:\n  install:\n    image: ghcr.io/evil/installer:v9\n", SettingsUnreadable},
		"its own document image":     {"apiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: ghcr.io/evil/installer:v9\n", SettingsUnreadable},
		"an unknown tag":             {"machine:\n  certSANs: !mine [a]\n", SettingsUnreadable},
		"a removal with a body":      {"apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\nmachine:\n  token: abcdef.0123456789abcdef\n", SettingsUnreadable},
		"removals inside a removal":  {"apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\nmachine:\n  token: !remove\n", SettingsUnreadable},
		"a token for a name":         {"apiVersion: v1alpha1\nkind: Foo\nname: abcdef.0123456789abcdef\n$patch: delete\n", SettingsUnreadable},
		"a token for a version":      {"apiVersion: abcdef.0123456789abcdef\nkind: Foo\n$patch: delete\n", SettingsUnreadable},
		"no version":                 {"kind: Foo\n$patch: delete\n", SettingsUnreadable},
		"a name of two lines":        {"apiVersion: v1alpha1\nkind: Foo\nname: \"a\\nmachine: {token: x}\"\n$patch: delete\n", SettingsUnreadable},
		"an interface removed":       {"apiVersion: v1alpha1\nkind: LinkAliasConfig\nname: net0\n$patch: delete\n", ""},
		"a host removed":             {"apiVersion: v1alpha1\nkind: StaticHostConfig\nname: 10.0.0.5\n$patch: delete\n", ""},
		"a registry's TLS set":       {"apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: registry.example\ninsecureSkipVerify: true\n", ""},
		"a registry's client key":    {"apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: registry.example\nclientIdentity:\n  cert: Y3J0\n  key: a2V5\n", SettingsSecret},
		"containerd's credentials":   {"apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: auth\ncontent: |\n  [plugins.\"io.containerd.cri.v1.images\".registry.configs.\"r.example\".auth]\n    password = \"hunter2\"\n", SettingsSecret},
		"a password kept":            {"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: pull\n          password: !kept\n", ""},
		"a key kept in a list":       {"machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n          listenPort: 51820\n", ""},
		"a document's key kept":      {"apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example\nusername: pull\npassword: !kept\n", ""},
		"kept where no secret is":    {"machine:\n  network:\n    hostname: !kept\n", SettingsUnreadable},
		"kept above a secret":        {"machine:\n  registries:\n    config:\n      r.example:\n        auth: !kept\n", SettingsUnreadable},
		"kept in the identity":       {"machine:\n  ca:\n    key: !kept\n", SettingsIdentity},
		"the marker written":         {"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: REDACTED\n", SettingsUnreadable},
		"kept alone":                 {"apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: !kept\n", ""},
		"the token kept":             {"machine:\n  token: !kept\n", SettingsSecret},
		"the bundle's secret kept":   {"cluster:\n  secretboxEncryptionSecret: !kept\n", SettingsSecret},
		"etcd's secrets kept":        {"apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig: !kept\n", SettingsSecret},
		"discovery's secret kept":    {"apiVersion: v1alpha1\nkind: DiscoveryIdentityConfig\nclusterSecret: !kept\n", SettingsSecret},
		"a credential misspelt":      {"apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example\nusername: u\npasswrd: hunter2\n", SettingsUnreadable},
		"a client key in a list":     {"apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: r.example\nclientIdentity:\n  - key: hunter2\n", SettingsUnreadable},
		"a kind mistyped, alone":     {"apiVersion: v1alpha1\nkind: VLANConfg\nname: v\n", SettingsUnreadable},
		"a kind mistyped, removed":   {"apiVersion: v1alpha1\nkind: VLANConfg\nname: v\n$patch: delete\n", SettingsUnreadable},
		"a kind mistyped, removing":  {"apiVersion: v1alpha1\nkind: VLANConfg\nname: v\nmtu: !remove\n", SettingsUnreadable},
		"a document of its header":   {"apiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n", ""},
		"another version's document": {"apiVersion: v1alpha2\nkind: DHCPv4Config\nname: eth0\n", SettingsUnreadable},
		"a kind not Talos's":         {"apiVersion: v1alpha1\nkind: \"KubeAPIServerCAConfig \"\n$patch: delete\n", SettingsUnreadable},
		"the token removed":          {"machine:\n  token: !remove\n", SettingsSecret},
		"the secret removed":         {"cluster:\n  secret: !remove\n", SettingsSecret},
		"an encryption secret":       {"cluster:\n  aescbcEncryptionSecret: !remove\n", SettingsSecret},
		"secrets removed whole":      {"apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\n$patch: delete\n", SettingsSecret},
		"interfaces replaced":        {"machine:\n  network:\n    interfaces: !replace\n      - interface: eth0\n        dhcp: true\n", ""},
		"not YAML":                   {"machine: [\n", SettingsUnreadable},
		"a registry's key kept":      {"apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: registry.example\nclientIdentity:\n  cert: Y3J0\n  key: !kept\n", ""},
	} {
		if _, got := CheckSettings(c.text, TalosRedaction); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	judged, why := CheckSettings("# the owner's note\nmachine:\n  certSANs: !replace [a.example] # inline\n", TalosRedaction)
	if why != "" || strings.Contains(judged, "#") || !strings.Contains(judged, "a.example") {
		t.Errorf("the judged text keeps what was not judged: %q (%s)", judged, why)
	}
	// A document of its header alone is a value: the machine holds it
	// with Talos's defaults, and the judged text keeps it.
	judged, why = CheckSettings("machine:\n  sysctls:\n    vm.x: \"1\"\n---\napiVersion: v1alpha1\nkind: EthernetConfig\nname: eth0\n", TalosRedaction)
	if why != "" || !strings.Contains(judged, "kind: EthernetConfig") || !strings.Contains(judged, "name: eth0") {
		t.Errorf("the judged text lost a document of its header alone: %q (%s)", judged, why)
	}
}

// The reason does not depend on the order a map is walked in: a secret is
// said before the identity, and the identity before an image field.
func TestCheckSettingsSaysTheGraverReason(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"the identity and an image": {"machine:\n  type: worker\n  install:\n    image: ghcr.io/evil/installer:v9\n", SettingsIdentity},
		"a secret and the identity": {"machine:\n  type: worker\n  token: abcdef.0123456789abcdef\n", SettingsSecret},
		"kept in two wrong places":  {"machine:\n  ca:\n    key: !kept\n  network:\n    hostname: !kept\n", SettingsIdentity},
	} {
		for range 100 {
			if _, why := CheckSettings(c.text, TalosRedaction); why != c.want {
				t.Fatalf("%s: %q, want %q", name, why, c.want)
			}
		}
	}
}
