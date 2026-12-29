package linerules

import "testing"

// The words are Talos 1.15's (machinery v1.15.0), as its validation says
// them of texts 1.14 takes, with the prefix of their document.
func TestAFindingOfA115RuleIsLeftOutOnlyForAnOlderLine(t *testing.T) {
	newer := []struct {
		msg     string
		warning bool
	}{
		{`ExtensionServiceConfig/nut-client: extension mount path "etc/nut/a.conf" is invalid for extension "nut-client"`, false},
		{`ExtensionServiceConfig/Nut_Client: name "Nut_Client" is invalid`, false},
		{`KubeAuthorizerConfig/webhook: authorizer kubeconfig is required for Webhook authorizer type`, false},
		{`EtcFileConfig/foo//bar: user etc file "foo//bar" must be a local path`, false},
		{`destination 10.1.2.3/16 has host bits set, the route is installed to 10.1.0.0/16`, true},
	}
	for _, c := range newer {
		for _, line := range []string{"1.13", "1.14"} {
			if !OfANewerRule(line, c.msg, c.warning) {
				t.Errorf("%s: %q is kept", line, c.msg)
			}
		}
		for _, line := range []string{"1.15", "1.16", "2.0", "", "v1.14", "1.14.0"} {
			if OfANewerRule(line, c.msg, c.warning) {
				t.Errorf("%q: %q is left out", line, c.msg)
			}
		}
		if OfANewerRule("1.14", c.msg, !c.warning) {
			t.Errorf("%q is left out as the other severity", c.msg)
		}
	}
	// What 1.14 says too is kept.
	for _, msg := range []string{
		`EtcFileConfig/../passwd: user etc file "../passwd" must be a local path`,
		`EtcFileConfig/.x: user etc file ".x" must be a local path`,
		`ExtensionServiceConfig/nut-client: extension mount path is required for extension "nut-client"`,
		`UserVolumeConfig/data: min size cannot be negative`,
		`KubeAuthorizerConfig/webhook: authorizer webhook configuration is required for Webhook authorizer type`,
		`conflicting documents: UserVolumeConfig/data and ExternalVolumeConfig/data`,
		`ContainerConfig/web: name "web" is invalid`,
	} {
		if OfANewerRule("1.14", msg, false) {
			t.Errorf("%q is left out", msg)
		}
	}
}
