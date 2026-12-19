package intent

import "testing"

// CheckSettings judges the values of a settings text: what Talos redacts,
// and a private key are a secret; a text that is
// not settings, or values the check refuses otherwise, are unreadable;
// deletions alone hold no value.
func TestCheckSettings(t *testing.T) {
	key := "-----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n"
	for name, c := range map[string]struct{ text, want string }{
		"values":               {"machine:\n  certSANs: !replace [a.example]\n  sysctls:\n    vm.x: !remove\n", ""},
		"deletions only":       {"machine:\n  sysctls:\n    vm.x: !remove\n", ""},
		"a machine token":      {"machine:\n  token: abcdef.0123456789abcdef\n", SettingsSecret},
		"a token replaced":     {"machine:\n  token: !replace abcdef.0123456789abcdef\n", SettingsSecret},
		"a private key":        {"machine:\n  files:\n    - path: /k\n      op: create\n      content: |\n        " + key, SettingsSecret},
		"the cluster's secret": {"cluster:\n  secret: c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI=\n", SettingsSecret},
		"an unknown tag":       {"machine:\n  certSANs: !mine [a]\n", SettingsUnreadable},
		"not YAML":             {"machine: [\n", SettingsUnreadable},
	} {
		if got := CheckSettings(c.text, TalosRedaction); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
